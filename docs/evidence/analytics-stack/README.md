# 分析栈 2026-12-08：Connect 从不健康到 crash matrix 通过

这份记录说明 `docker ps` 里那个 `Up 2 hours (unhealthy)` 的 `my-market-connect-1`
到底是什么、怎么修的、以及修完之后哪些东西第一次被真正验证过。

它同时记下**没有**验证的东西，因为一条只列成功项的记录会让一个单节点栈看起来
比它实际的样子更可靠。

## 症状

`my-market-connect-1` 报了 1301 次连续失败的健康检查，日志里每一行都是：

```text
Kafka Connect HTTP state:  000  (waiting for 200)
```

同时 `curl http://127.0.0.1:28083/connectors` 从宿主和容器内部都返回 **200**，
`GET /connectors` 返回 `[]`。

所以不是 Connect 没起来，是**健康检查探测的 URL 本身不成立**，而 connector
一个都没注册，两层问题叠在一起，看起来像同一个。

## 三个缺陷

### 1. 健康检查的端口是空的

`cp-kafka-connect:7.7.1` 自带 `/etc/confluent/docker/healthcheck.sh`：

```bash
curl -s -o /dev/null -w %{http_code} http://$CONNECT_REST_ADVERTISED_HOST_NAME:$CONNECT_REST_PORT/connectors
```

Confluent 的启动脚本会给自己的进程补上 `CONNECT_REST_PORT=8083` 的默认值，但
**不会把它导出给 healthcheck 那个子 shell**。compose 里只设了
`CONNECT_REST_ADVERTISED_HOST_NAME: connect`，没有 `CONNECT_REST_PORT`，于是探测
URL 变成 `http://connect:/connectors` —— 端口为空。

在容器里实测两种 URL：

```text
with-port=200
without-port=000
```

一个字母之差，200 变 000，容器永远 unhealthy，而 REST 一直是好的。

### 2. init 脚本调用了镜像里没有的工具

`analytics-connect-init` 用 `envsubst` 把 `${CLICKHOUSE_HOST}` 之类替换成真实值。
`curlimages/curl:8.10.1` 是 Alpine 极简镜像，只有 busybox 的 `sed`，**没有
`envsubst`**（那是 gettext 的东西）。真跑到那一行就是：

```text
/bin/sh: envsubst: not found
```

退出码 127。它之前没暴露，是因为 `$f` 先被 compose 吃掉了、循环一次都没进——
第 3 个缺陷把第 2 个藏了起来。

### 3. `$$` 转义（已修，但只在当前文件里）

单个 `$` 会被 compose 在交给 shell 之前替换成空串。现有测试
`TestConnectorInitKeepsShellVariablesForTheShell` 守这一条，是好的。但要注意：
**主仓库 checkout 里那个 `.env` 存在、worktree 里不存在**，所以在 worktree 里
跑 `docker compose` 会先因为 `MARKET_SERVICE_CLIENT_ID` 等必填变量报错退出。
本次验证是把脚本单独抽出来、模拟 compose 的 `$$`→`$` 展开后，在一次性容器里跑的。

## 修法

`deploy/compose/docker-compose.yml`：

1. `connect.environment` 加 `CONNECT_REST_PORT: "8083"`。
2. `analytics-connect-init` 去掉 `envsubst`，改用 `sed` 替换，并加一个 `escape()`
   把口令里的 `\ & |` 转义掉——它们是 sed 替换串的元字符，未转义时一个含 `&`
   的口令会被替换成"整个匹配"，connector 会带着一个错口令注册上。

`deploy/compose/compose_test.go` 加两个测试：

- `TestConnectHealthcheckCanResolveItsPort`：断言 `CONNECT_REST_PORT` 存在，且值
  等于发布的容器端口（从 `ports:` 里读，不硬编码）。
- `TestConnectorInitUsesOnlyToolsTheInitImageHas`：断言 init 脚本的非注释行里没有
  `envsubst`，且有 `escape()`。

两个测试都做了变异验证：删掉 `CONNECT_REST_PORT` → 第一个 FAIL；把 `envsubst`
塞回去 → 第二个 FAIL；还原 → 全绿。

## 修完之后第一次被验证的东西

在真实栈（Kafka 3.7.0 + Connect 7.7.1 + ClickHouse，都是 `my-market` 这套 compose
起的容器）上跑了 `analytics/connectors/tests/test_sink_integration.py`，七项全过：

```text
PASS normal batch lands exactly once
PASS duplicate event_id does not add a row
PASS offset replay keeps the FINAL count stable
PASS a late event is kept under its own date
PASS a bad record fails the task instead of being skipped
PASS a bad record is not written
PASS a poison record still blocks after restart
all sink integration checks passed
```

两个 connector 注册后，`analytics-facts-sink` 与 `analytics-behavior-sink` 的
connector 状态和各自的 2 个 task 全部 `RUNNING`。

这里值得单独说的一条：**坏记录不会被静默丢弃**。连接器配置是
`errors.tolerance: none`，所以一条缺必填列的记录会让 task 进 `FAILED`、offset 不
推进、重启后仍然阻塞。这是有意的——分析库里一条被悄悄跳过的记录，比一条卡住管道
的记录更危险，因为它不会有人发现。

## 没有验证的东西

- **没有验证多副本或 broker 重启下的行为。** ClickHouse 是单节点、Kafka 是单
  broker、`replication-factor 1`。上面所有"不丢失""不翻倍"的结论都只在这个
  单节点环境里成立，不能读作 HA 保证。
- **没有验证 mq_consume 的吞吐。** polyglot 基准里那条至今没有 harness，与本次
  无关，但同属"分析栈没测过的东西"。
- **没有跑 commerce 侧的端到端**。`tests/e2e/` 里的四个测试不经过分析栈，本次
  也没有运行它们——那是另一个会话正在做的部分。
- **没有验证真实凭据。** 本地用的是 `.env.example` 里的 `analytics-local` 默认
  口令；`escape()` 对 `\ & |` 的处理是用一个含这三个字符的构造口令在一次性容器
  里单独验的，不是端到端。

## 修完之后的状态

重建 `connect` 之后：

```text
$ docker inspect my-market-connect-1 --format '{{.State.Health.Status}} {{.State.Health.FailingStreak}}'
healthy 0

$ docker exec my-market-connect-1 sh -c 'echo port=[$CONNECT_REST_PORT]; curl -s -o /dev/null -w "probe=%{http_code}\n" http://$CONNECT_REST_ADVERTISED_HOST_NAME:$CONNECT_REST_PORT/connectors'
port=[8083]
probe=200
```

修复前是 `unhealthy` + `FailingStreak 1301` + `probe=000`。`FailingStreak` 归零
是这条修复的直接证据：健康检查真的跑了、真的通了，不是被跳过的。


## 复现

```bash
docker compose -f deploy/compose/docker-compose.yml --profile analytics up -d \
  kafka kafka-init clickhouse connect analytics-connect-init

KAFKA_BOOTSTRAP=127.0.0.1:39092 \
CONNECT_URL=http://127.0.0.1:28083 \
CLICKHOUSE_URL=http://127.0.0.1:28123 \
CLICKHOUSE_USER=analytics CLICKHOUSE_PASSWORD=analytics-local \
  python3 -I analytics/connectors/tests/test_sink_integration.py
```

缺任何一项环境变量，脚本打印 `SKIP:` 并退出 0，包装它的 Go 测试会把它转成
`t.Skip` —— 跳过不等于通过。

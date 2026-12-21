# 项目收尾验收证据（2026-12-20）

基线：`feat/e2e-acceptance`，基于 `main` 的 `2e431e14` 与浏览器 E2E 提交 `95d71bed`；本轮补充真实 OIDC 登录浏览器验收、经营分析隔离全栈验收、秒杀 RocketMQ 消费修复与回滚验证。全部验证限定在本地隔离端口与临时进程；`my-market-main-*` 栈与 R4 冻结数据卷保持原状，凭据仅保存在临时目录。2026-12-21 本地缺口补验结果见 [本地验收缺口补齐证据](local-acceptance-gaps-2026-12-21.md)。

## 1. 隔离全栈与经营分析

### 环境

- 一次性 Compose 项目 `mm-e2e-analytics`：MySQL 8.0.40（`13308`）、Redis 7（`16382`）、Kafka 3.7.0（`19093`）、ClickHouse 24.8（`18123` / 原生 `19000`）、Kafka Connect 7.7.1（`28084`）；MySQL 仅挂载 `deploy/compose/commerce-init.sql`，由当前代码执行全部 29 个 Commerce 迁移（含 Trade V20 收货地址）。
- 从当前分支源码构建并启动：`billing`（gRPC `29101`、admin `29103`）、`behavior-collector`（`29110`）、`query-api`（`29120`）、`subagents`（`29106`）、`gateway`（`28085`，`X-Admin-Token: e2e-admin`）、`commerce-edge`（`28091`）、`trade-service`（`28092`，gRPC `29091`）。
- Keycloak 使用现有本地 `my-market` realm（issuer `http://127.0.0.1:8080/realms/my-market`，audience `my-market-api`）；通过真实浏览器自注册创建临时买家账号，凭据保存在临时目录并排除在仓库之外。

### 已执行的断言与结果

| 链路 | 操作 | 结果 |
| --- | --- | --- |
| 行为遥测 | 未带令牌调用 Gateway `POST /api/events` | `401` |
| 行为遥测 | 买家令牌提交 `PageViewed`（含 `page_view_id`、`page_route`、`consent=true`）经 Gateway → Behavior Collector → Kafka → Connect | 受理并落 `analytics.raw_behavior FINAL`，按 `event_id` 计数 `1` |
| 交易事实 | 买家经 Edge 创建地址、Trade 加购、带 `addressId` 预览并确认结算 | 生成订单 `5`，`analytics_outbox` 事件 `CheckoutConfirmed:5:6` 置 `SENT`，落 `analytics.raw_fact FINAL` 计数 `1` |
| 指标目录 | 直接调用 Query API `GET /v1/metrics` | `200`，返回 `14` 项指标元数据 |
| 指标查询 | Query API `GET /v1/metrics/payment_conversion_rate?from=…&to=…` | `200`，`quality=provisional`，返回 `sample_count_rule` |
| 分组样本 | Query API 同一指标追加 `dimensions=subject_id` | `200`，返回按 `subject_id` 分组结果 |
| 权限边界 | 买家令牌调用 Gateway `GET /api/analytics/catalog` | `403 forbidden`（该路由面向已授予平台角色的用户） |
| 管理代理 | Gateway `GET /admin/agent-metrics`（`X-Admin-Token`） | `200`，返回 `events`／`tasks`／`since`／`until` |
| 运行时知识 | Gateway `GET/POST/DELETE /admin/knowledge` 使用 `KB-777` | `200`，创建后可列出，删除返回 `{"deleted":"KB-777"}` |
| 知识校验 | Gateway `POST /admin/knowledge` 使用非法 ID `bad-id` | `400 {"error":"invalid document metadata"}` |

## 2. 真实浏览器 OIDC 授权码 + PKCE

- 新增 `apps/browser-e2e/live/oidc-login.spec.ts` 与 `signInWithKeycloak` 辅助函数，流程为：访问 `/signin?redirect=/account` → 点击“使用 Keycloak 登录” → 在 Keycloak 登录页提交临时买家凭据 → 回调 `/auth/callback` 完成 PKCE 换取令牌 → 返回 `/account`。
- 断言登录会话包含 access token 与 subject，JWT `iss` 为 `http://127.0.0.1:8080/realms/my-market`、`aud` 包含 `my-market-api`；账户页读取 `/api/me/context` 显示 `角色：customer`；通过页面表单新增地址并删除，验证真实令牌经 Vite 代理调用 Edge 的读写链路。
- 实跑结果：

```text
pnpm --filter @my-market/browser-e2e typecheck
E2E_LIVE_OIDC_USERNAME='<临时买家>' E2E_LIVE_OIDC_PASSWORD='<临时密码>' \
E2E_LIVE_EDGE_URL=http://127.0.0.1:28091 E2E_LIVE_TRADE_URL=http://127.0.0.1:28092 \
pnpm --filter @my-market/browser-e2e exec playwright test \
  --config playwright.live.config.ts live/oidc-login.spec.ts --reporter=list

Running 1 test using 1 worker
✓ 1 live/oidc-login.spec.ts:11:3 › customer web OIDC authorization code + PKCE ›
  logs in through Keycloak, calls authenticated APIs and manages an address (1.1s)
1 passed
```

`apps/browser-e2e/tsconfig.json` 已把 `live/**/*.ts` 纳入类型检查。

## 3. 秒杀 RocketMQ 切换与回滚

### 切换配置渲染

使用必填环境占位值执行 `docker compose -f deploy/compose/docker-compose.yml -f deploy/compose/docker-compose.java-seckill.yml --profile mall --profile commerce --profile rocketmq config --format json`，断言合并结果：

```text
COMPOSE_OVERLAY_OK trade.enabled=true bff.addr=trade-service:9091 legacy.replicas=0 payment=mock
```

### 隔离 Broker 消费与修复的真实缺陷

启动独立 RocketMQ 5.5.1（namesrv/broker/proxy，gRPC 代理宿主端口 `29083`，未复用 R4 验证 Broker），创建 `mall_seckill_orders_v2` 与独立消费组 `trade_seckill_order_v1`，以 `ROCKETMQ_SECKILL_CONSUMER_ENABLED=true` 启动 Trade。

首次启动暴露两处协议参数缺陷：

1. `SimpleConsumer.receive(int, Duration)` 的第二个参数是消息不可见时间，原实现把 `awaitDuration`（默认 `5s`）作为第二参数传入，Broker 返回 `40011 invisibleTime is too small. min is 10000`，消费轮询持续失败。
2. `release()` 调用 `changeInvisibleDuration(message, Duration.ZERO)` 试图立即归还消息，同样被 Broker 拒绝（最小 `10s`）。

修复：

- `TradeSeckillConfiguration` 把 `RocketMqProperties.getInvisibleDuration()`（默认 `30s`）传给 `SimpleConsumerMessageSource`；`receive(1, invisibleDuration)` 使用不可见窗口，`awaitDuration` 继续通过 builder 配置长轮询。
- `release()` 改为 `changeInvisibleDuration(message, invisibleDuration)`，让未确认消息按配置窗口重投。
- `SeckillConsumerWiringTest` 新增源码/接线断言，固定 `receive(1, invisibleDuration)`、`changeInvisibleDuration(message, invisibleDuration)` 且不出现 `Duration.ZERO`；真实桥接测试构造参数同步更新。

修复后重启 Trade，日志 `Started TradeApplication` 且 `seckill poll failed` 计数为 `0`。通过 `mqadmin sendMessage` 向隔离 topic 投递畸形秒杀消息 `poison-e2e-1`（Broker MsgId `AC17000202A16256AC4F6291194A0000`），Trade 消费并记录到 `commerce.inbox_failure`：

```text
mall_seckill_orders_v2	AC17000202A16256AC4F6291194A0000	NULL
seckill reservation payload field set is [], want [goods_id, allocation_id, ...]
```

### 关闭消费者回滚

以 `ROCKETMQ_SECKILL_CONSUMER_ENABLED=false` 重启同一 Trade，投递第二条消息 `poison-e2e-rollback`（MsgId `AC170002032A6256AC4F62917F770000`）后等待采样：

```text
started=1
poll_errors=0
inbox_rows=1
topic_max_offset=2
```

第二条消息保留在 topic 中未被消费，`inbox_failure` 保持 1 行，证明关闭开关即可回滚消费权威。

## 4. 支付、物流、退款渠道契约

本轮重新执行 Trade 渠道适配器与配置测试：

```bash
./gradlew :services:commerce:trade-service:test \
  --tests 'com.frostloom.market.trade.payment.HttpPaymentChannelTest' \
  --tests 'com.frostloom.market.trade.PaymentChannelConfigurationTest' \
  --tests 'com.frostloom.market.trade.fulfillment.HttpPhysicalShipPortTest' \
  --tests 'com.frostloom.market.trade.PhysicalShippingConfigurationTest' \
  --tests 'com.frostloom.market.trade.aftersale.HttpRefundChannelTest' \
  --tests 'com.frostloom.market.trade.aftersale.RefundChannelConfigurationTest' \
  --tests 'com.frostloom.market.trade.payment.CallbackSignatureTest' \
  --offline
```

结果 `BUILD SUCCESSFUL`。适配器行为与配置说明见 [支付渠道选择](payment-channel-selection-2026-12-15.md)、[签名 HTTP 承运渠道](http-carrier-channel-2026-12-14.md)、[退款渠道选择](refund-channel-selection-2026-12-14.md)。

## 5. K8s 高可用、清单补齐与 Kind 实跑

### 5.1 Kind 集群实跑结果

- 运行中的三节点 Kind 集群 `my-market-ha`（1 control-plane + 2 worker，Kubernetes v1.37.0）：三个节点 `Ready`；命名空间 `my-market-smoke` 共 28 个 Deployment（18 个应用工作负载 + 10 个冒烟依赖）、46 个 Running Pod，Deployment 就绪副本与期望副本全部一致；`18` 个 PDB、`18` 个 HPA、`28` 个 NetworkPolicy；`commerce-core`、`commerce-edge`、`trade-service`、`mall-bff`、`mall-goods`、`mall-seckill` 6 张 cert-manager Certificate 全部 `Ready=True`；`analytics-connect-init`、`commerce-migrate`、`kafka-init`、`market-schema`、`rocketmq-init`、`smoke-databases` 6 个 Job 全部 `Complete`。
- 18 个应用工作负载均为 `2/2 Ready`；每个双副本工作负载的 Pod 分布在两个不同节点（如 `agent`：control-plane + worker，`mall-seckill`：worker + worker2，`reconciler`：worker + worker2，`trade-service`：worker + worker2）。多节点调度、节点 drain、HPA 2→4→6→2、10 分钟持续负载、滚动更新、mTLS 证书轮换等既有实验记录保留在 [多节点调度与性能门槛](multinode-perf-2026-12-15.md)、[完整 Kind 冒烟](kind-full-smoke-2026-12-15.md)、[mTLS 握手与轮换](mtls-kind-2026-12-15.md)。
- 所有 18 个应用镜像（含新增 `reconciler`）与 `analytics-connect` 镜像均从当前分支源码重新构建并 `kind load` 到集群；`commerce-migrate` 在 MySQL 上应用了 V8、V9、V19、V20 4 个新增 Commerce 迁移后完成。

| 运行时链路 | 实跑操作 | 结果 |
| --- | --- | --- |
| 查询服务 | `query-api` `/healthz`、`/v1/metrics/`、单指标查询 | `200`；返回 `14` 项指标目录，`add_to_cart_rate` 查询 `200` 且响应含 `sample_count_rule` |
| 子代理注册 | `subagents` `/healthz` | `200 {"ok":true,"svc":"subagents"}` |
| A2A Agent Card | 使用控制令牌读取 `/a2a/{knowledge,commerce,billing}/.well-known/agent-card.json` | 三个 Agent 均为 `200`；技能数分别为 1、7、11，共 19 |
| Agent 装配 | `agent` 启动日志 | `subagents enabled enabled=true agents=3 skills=19` |
| 网关管理代理 | `GET /admin/knowledge`（`X-Admin-Token`）、`GET /admin/health` | `200 {"items":[]}`；`agent`／`billing`／`router`／`reconciler` 全部 `ok:true` |
| 计费对账 | `reconciler` `/healthz`、`/status` | `200`；`last_sweep_attempted=true`、`last_rebuild_attempted=true`、错误计数 0，`auto_reverse_disabled=true` |
| 秒杀 API | `mall-seckill` `/healthz` | `200 ok`；启动依赖检查通过，含经 mTLS 访问 `mall-goods` |
| 秒杀消费者 | `mall-seckill-consumer` `/healthz`、`/status` | `200 ok`；`{"ready":true,...}`，持久化/冲突/毒消息计数为 0 |
| 客户前端 | `customer-web` `/healthz`、`/`、静态 JS、`/api/catalog/products`、`POST /api/events` | 静态资源 `200`（HTML + JS）；经 nginx 代理到 Trade 的商品接口与到 Gateway 的事件接口返回 `401` |
| 运营前端 | `operations-web` `/healthz`、`/`、静态 JS、`/api/products`、`/api/analytics/catalog` | 静态资源 `200`；经 nginx 代理到 Edge 的商品接口与到 Gateway 的分析目录接口返回 `401` |
| 分析数据链路 | 向 `commerce.trade.facts.v1` 与 `commerce.behavior.v1` 投递测试事件，查询 ClickHouse | Connect 两个 connector 均为 `RUNNING`（各 2 task）；`analytics.raw_fact FINAL` 与 `analytics.raw_behavior FINAL` 各 `1` 行，`type`、`producer`、`payload` 字段一致 |
| 浏览器实跑 | 真实 PKCE 买家令牌运行 `live/customer.spec.ts` 与 `live/operations.spec.ts` | 两条均 `1 passed`：买家完成地址快照、加购、预览与确认下单；临时店铺与 OWNER 成员完成库存与概览页面流程 |
| 行为主体列 | 买家令牌经 Gateway 提交带 `context.session_id=sess-ctx-fix` 的 `PageViewed` | `accepted=1`；`analytics.raw_behavior FINAL` 的 `subject_id` 等于令牌 `sub`，`session_id=sess-ctx-fix`，`context` 保存原对象 |
| 事实主体列 | 买家经 Edge 创建地址、Trade 加购、预览并确认结算（订单 `135086`） | `analytics.raw_fact FINAL` 的 `CheckoutConfirmed` 行 `subject_id` 等于令牌 `sub` |
| 运维分析鉴权 | 临时人类账号授予 `platform-operator`，完成 Keycloak 首次 TOTP 注册与 PKCE 登录后调用 Gateway | `GET /api/analytics/catalog`、`add_to_cart_rate`、`ai_request_success_rate` 均 `200`；服务账号令牌继续按网关规则返回 `403` |

### 5.1.1 Kind 实跑暴露并修复的问题

1. **Kafka topic 未创建导致秒杀消费者与 API 就绪失败。** `overlays/kind` 增加 `kafka-init` Job，幂等创建 `billing.events`、`billing.events.dlq`、`seckill.orders`、`commerce.behavior.v1`、`commerce.messaging.behavior.v1`、`commerce.messaging.facts.v1`、`commerce.trade.facts.v1`、`commerce.marketing.facts.v1`、`commerce.review.facts.v1`、`analytics.facts.dlq`、`analytics.behavior.dlq`，并在 Kafka 入站 NetworkPolicy 放行该 Job。
2. **应用 Secret 覆盖 Keycloak 服务客户端密钥。** Kind overlay 的 `gateway-tokens` Secret 使用占位值，整套 apply 会把已对齐的 `market-service-client-secret` 覆盖为占位值，导致 `mall-bff`／`mall-seckill`／`mall-seckill-consumer` 换取服务令牌返回 401。通过 Keycloak Admin API 读取 `commerce-edge-service` 的真实 secret 并 patch `gateway-tokens`，随后以过滤掉 `kind: Secret` 的方式应用其余资源；新集群首次部署需在 apply 后执行同一步密钥同步。
3. **`mall-seckill` 访问 `mall-goods` 需要 mTLS 客户端身份。** 真实集群中 `mall-goods` 启用 mTLS 且默认仅允许 `mall-bff`，秒杀 API 以明文 gRPC 调用报 `error reading server preface: EOF`。新增 `services/mall-seckill/internal/app/goods_tls.go`：从 `GOODS_TLS_{CERT_FILE,KEY_FILE,CA_FILE,SERVER_NAME}` 读取客户端证书配置，未配置时沿用明文，任一 TLS 环境变量部分缺失时启动失败；`goods.go` 按配置启用 `credentials.NewTLS`。mtls 组件新增 `mall-seckill` Certificate（`mall-seckill-tls`），`GOODS_TLS_ALLOWED_CLIENTS` 扩为 `mall-bff,mall-seckill`，`mall-seckill` Deployment 挂载证书并注入 TLS 环境变量；新增 `goods_tls_test.go` 覆盖未配置与部分配置失败场景，`mtls_overlay_test.go` 断言允许列表与挂载。
4. **Kafka Connect 与 ClickHouse 内存不足。** Connect 原 1Gi limit 被 OOMKilled，调整 limit 为 2Gi 并设置 `KAFKA_HEAP_OPTS=-Xms256m -Xmx512m`；ClickHouse limit 提升到 2Gi 后完成全部初始化脚本并稳定运行。
5. **`analytics-connect-init` 镜像不可拉取。** 改用已加载的 `my-market/analytics-connect:local`（含 `bash`、`curl`、`sed`），Job 完成并成功注册 `analytics-facts-sink` 与 `analytics-behavior-sink`。
6. **Gateway 缺少 `RECONCILER_ADDR` 且 reconciler 未部署。** `commerce-config` 增加 `RECONCILER_ADDR=http://reconciler:9106`；Compose `ai` profile 与 Kustomize base 增加 `reconciler` Deployment／Service／SA／PDB／HPA／NetworkPolicy，Billing 入口与 MySQL 依赖策略放行该工作负载，Gateway `/admin/health` 聚合四项全部 `ok:true`。
7. **Gateway、Agent 与 Subagents 出站策略缺少 Keycloak JWKS 访问。** 浏览器 OIDC 登录后结算页调用 `/api/ai/workspaces` 时，Gateway 因无法连接 Keycloak JWKS 返回 `401`，前端全局登出跳回首页。Gateway 出口策略增加 8080 端口，Kind Keycloak 入站策略放行 `gateway`、`agent`、`subagents`；新增 `TestOIDCVerifiersCanReachKeycloakJWKS` 固定两处规则。修复后 `/api/ai/workspaces` 返回 `200`，两条浏览器活链路用例通过。
8. **共享信封 `context` 嵌套字段未展开到 ClickHouse 主体列。** Kafka Connect 将嵌套 `context` 对象原样发送，`raw_behavior`／`raw_fact` 的 `subject_id`、`workspace_id`、`session_id` 等顶层列全部为 `NULL`，Query API 的主体维度与跨事件 join 会失去归因。新增 `analytics/clickhouse/migrations/0004_context_columns.sql`：两张表增加 `context String` 列，并以 `nullIf(JSONExtractString(context, ...), '')` 作为五个主体/关联列的 `DEFAULT`；两个 connector 的 `clickhouseSettings` 增加 `input_format_json_read_objects_as_strings=1`；Compose 挂载新迁移，Kind `clickhouse-schema` ConfigMap 增加 `28-context-columns.sql`；连接器 Go 测试与 Sink 集成脚本增加断言。Kind 已执行迁移并重注册连接器，真实行为事件与 `CheckoutConfirmed` 事实的主体列均等于令牌 `sub`。

### 5.2 本轮补齐并实跑的 K8s 清单

- **应用工作负载补齐为 18 个。** 新增 `subagents`（A2A 知识/商城/计费子 Agent）、`reconciler`（滞留计费账单对账 worker 与 `/healthz`／`/status` 观测）、`mall-seckill`（秒杀 gRPC/HTTP API）、`mall-seckill-consumer`（legacy Kafka 消费者）、`customer-web`、`operations-web`（同源 nginx 静态托管与 `/api` 代理）；每个工作负载都有独立 ServiceAccount、Service、PDB、HPA、NetworkPolicy 与 preferred node anti-affinity。`commerce-config` 增加 `SECKILL_ADDR`、`SECKILL_ORDER_ADDR`、`AGENT_A2A_ENABLED=1`、`AGENT_SUBAGENTS` 三个子 Agent 地址与 `RECONCILER_ADDR`；Trade、Edge、Billing、MySQL、Redis、Kafka、Keycloak 的入站/出站策略同步放行新调用方。
- **前端静态托管落地。** 新增 `deploy/docker/web.Dockerfile`（pnpm frozen lockfile 多阶段构建 + nginx-unprivileged 运行层）、`deploy/docker/nginx/{api-proxy.conf,customer-web.conf,operations-web.conf}`，两站路由与 Vite 开发代理逐项对应；Compose 新增 `web` profile 的 `customer-web`（`127.0.0.1:18093:8080`）与 `operations-web`（`127.0.0.1:18094:8080`），与 Keycloak redirect URI 对齐。
- **Trade HTTP 渠道接线。** `commerce-config` 增加支付/物流/退款 HTTP endpoint 与 timeout 键；Trade Deployment 从 `commerce-channels` Secret 读取三个 HMAC 密钥（`optional: true`，默认 `none` 渠道不阻塞启动）；dev/canary/kind overlay 提供占位 Secret；Trade 出口策略放行 443 以访问 HTTPS 供应商。
- **秒杀切流组件。** `components/java-seckill` 除启用 Trade RocketMQ 消费与 `SECKILL_ORDER_ADDR=trade-service:9091` 外，还删除 legacy `mall-seckill-consumer` Deployment 与 HPA，避免双订单权威；渲染验证切流后仅保留 16 个 Deployment 与 16 个 HPA，`mall-seckill-consumer` 仅剩无 Pod 的 Service/SA/PDB/NetworkPolicy 占位对象。
- **Kind 冒烟分析链路。** `overlays/kind` 增加 `kafka-connect` Deployment/Service/NetworkPolicy（固定插件镜像 `my-market/analytics-connect:local`）、`kafka-init` 建 topic Job、幂等注册两个 connector 的 `analytics-connect-init` Job，以及 ClickHouse 的 `/docker-entrypoint-initdb.d` schema 挂载（含 `10-raw-facts.sql`、`20-projections.sql`、`25-raw-seckill.sql`、`28-context-columns.sql`、`30-query-api.sql`）；应用前需从仓库文件创建 `clickhouse-schema` 与 `analytics-connectors` ConfigMap。
- **验证命令与结果：**

```text
go test ./deploy/compose ./deploy/kustomize/... -count=1
ok github.com/frostloom/my-market/deploy/compose
ok github.com/frostloom/my-market/deploy/kustomize/base
ok github.com/frostloom/my-market/deploy/kustomize/components/java-seckill
ok github.com/frostloom/my-market/deploy/kustomize/components/mtls

kubectl kustomize deploy/kustomize/overlays/dev   -> 124 个对象：18 Deployment / 18 PDB / 18 HPA / 18 Service / 18 SA / 18 NetworkPolicy / 6 Certificate
kubectl kustomize deploy/kustomize/overlays/canary -> 130 个对象：19 Deployment（含 trade-service-canary）/ 18 PDB / 18 HPA / 19 NetworkPolicy / 6 Certificate
kubectl kustomize deploy/kustomize/overlays/kind  -> 159 个对象：28 Deployment（18 应用 + 10 依赖，含 kafka-connect）/ 18 PDB / 18 HPA / 28 NetworkPolicy / 28 Service / 6 Certificate / 6 Job
kubectl kustomize deploy/kustomize/overlays/kind | kubectl --context kind-my-market-ha -n my-market-smoke apply --dry-run=server -f -
exit=0, 159 个对象：20 configured（含 2 个占位 Secret 将被覆盖，实际 apply 需过滤 Secret）, 139 unchanged
```

### 5.3 尚未完成与边界

- **生产环境接入仍按目标部署环境验收：** dev/canary/kind 使用可变 tag（`dev`/`local`）；生产 overlay 的不可变 digest、数据组件多副本与持久卷、Prometheus/Grafana/Langfuse 集群内部署与 SLO 告警需在目标集群配置。仓库已补 `deploy/kustomize/PRODUCTION.md`、`scripts/verify-image-digests.sh`、`components/mysql-backup`、`components/order-worker` 与 `ops/runbooks/clickhouse-upgrade.md`；当前 Kind 的依赖仍为单副本 smoke 拓扑与 emptyDir。
- **Kind 全量重建需按顺序准备外部文件与密钥：** 从仓库 `analytics/clickhouse` 与 `analytics/connectors` 文件创建 `clickhouse-schema`、`analytics-connectors` ConfigMap；首次 apply 后通过 Keycloak Admin API 把 `commerce-edge-service` 的真实 secret 写入 `gateway-tokens`，后续 apply 过滤 `kind: Secret`，避免占位 Secret 覆盖真实密钥。
- base `commerce-config` 的支付、物流、退款渠道默认是 `none`；Kind overlay 将支付与退款设为 `mock`、物流保持 `none` 以验证手工发货，生产与其他 overlay 保持默认值。选择 `http` 渠道前需提供真实供应商端点、替换 `commerce-channels` 占位密钥并确认 443 出口可达。
- `mall-order-worker`（`order-mq-worker` profile，RocketMQ 订单任务消费者）在 Compose 仍是可选 profile；K8s 已提供独立可选组件 `deploy/kustomize/components/order-worker`，默认 base 保持 `mall-order` 的 legacy 传输，部署环境提供 `mallmq-credentials` Secret（endpoint/plaintext/access-key/secret-key）后在 overlay 启用组件即可切换为 rocketmq 并启动 2 副本 Worker。
- **已有 ClickHouse 升级顺序：** 先应用 `analytics/clickhouse/migrations/0004_context_columns.sql`，再更新两个 connector 配置并重启/重注册使 `input_format_json_read_objects_as_strings=1` 生效；迁移前已写入的历史行没有保存原始 `context`，其主体列为 `NULL`，迁移后的新行自动展开。当前 Kind 为 emptyDir 烟测数据。

## 6. 前端与 Java 回归

- 全工作区前端验证通过：`pnpm -r test`（Vitest 23 项 + Playwright 确定性浏览器 E2E 6 项）、`pnpm -r typecheck`、`pnpm -r build`。
- Go 回归通过：`go test ./services/analytics/... ./services/gateway/... ./services/agent/... ./services/billing/admin ./services/billing/store -count=1`；`go test ./deploy/compose ./deploy/kustomize/... -count=1`；`go test ./tests/chaos -count=1`。
- 全量 `go test ./... -count=1 -timeout=10m` 已在隔离 MySQL（高段端口、billing schema + R4 验证 ownership marker）与隔离 Redis 上全部通过，包含需要 `MARKET_MYSQL_DSN` 的 `services/mall-goods` 与 `services/mall-order` 以及私有存储校验的 `services/mall-seckill`。`go vet ./...` 通过；`make verify-platform-plans`（151 项测试、26 份文档）通过。
- 秒杀修复相关 Trade 测试与 Trade 全量测试通过：
  - 定向测试：`SeckillConsumerWiringTest`、`RocketMqPropertiesTest`、`RocketMqSeckillWorkerTest`、渠道契约测试均通过。
  - Trade 全量：`./gradlew :services:commerce:trade-service:test --offline` → `BUILD SUCCESSFUL`；强制复跑（23 个 task executed）`BUILD SUCCESSFUL in 3m 37s`，测试日志中的连接拒绝仅来自流程负向用例。

## 7. 部署环境需要执行的动作

- **真实渠道：** 在部署环境为支付、物流、退款配置具体服务商端点、HMAC 密钥、超时与出口策略后选择 `http` 渠道；本地与隔离验证使用 `none`／`mock`／`http` 契约测试。
- **秒杀切流：** 按 `docs/runbooks/commerce-cutover.md` 先把 `SECKILL_MANAGED_INGRESS=off` 并执行 `seckillctl managed-drain` 确认计数归零，再应用 `docker-compose.java-seckill.yml` 或 Kustomize `components/java-seckill`；回滚通过恢复旧 consumer 副本与 `SECKILL_ORDER_ADDR` 完成。本轮已验证孤立 Broker 上的消费、毒消息落库与关闭开关回滚，真实活动 cohort 的 drain 计数需在目标环境记录。
- **运营登录：** 部署环境的正式运营账号通过 `scripts/dev/provision-operator.sh` 开通并完成首次改密与 TOTP 注册；Kind 已用临时人类账号完成 `platform-operator` 授权、首次 TOTP 注册、PKCE 登录及 `/api/analytics/*` 访问 `200`，客户站真实 Keycloak OIDC 登录已由浏览器测试覆盖。`scripts/dev/oidc/temporary_human_operator_token.py` 可在本地自动创建临时运营账号、完成 TOTP 注册、输出访问令牌并清理用户。
- **K8s 生产化：** Kind 已在 18 个应用工作负载、前端静态托管、Connect→ClickHouse 落数与 mTLS 上完成实跑；仓库已补生产接入清单（不可变 digest 校验、托管数据边界、备份组件、订单 Worker 组件、可观测性与 SLO 接入步骤、ClickHouse 升级 Runbook）。目标生产集群仍需提供真实 digest、托管数据组件、持久卷、监控栈部署与 SLO 告警；当前 Kind 的依赖组件为单副本 smoke 拓扑，备份演练为手工执行记录（见 `ops/observability/backup/restore-drill.md`）。
- **Agent 多步补偿：** 首个真正多步写工具接入时补充补偿钩子；当前单步写工具与无补偿拒绝路径已有测试覆盖。

## 8. 2026-12-21 本地缺口补验

- **运营令牌与 API 活测试：** 新增临时 TOTP 运营账号脚本与 `tests/e2e/commerce_local_gaps_test.go`；11 个子测试在 Kind 覆盖商家、商品、优惠券、购物车、结算、支付负向回调、履约、评价、举报、会话、售后与秒杀运营，全部通过。
- **运营浏览器与经营分析：** 新增 `apps/browser-e2e/live/operations-admin.spec.ts`，真实运营令牌完成商家审批、商品审核与经营分析查询，3/3 通过；完整 live 套件 5 通过、1 跳过（未提供真实 OIDC 登录凭据）。
- **Kustomize 与缺陷修复：** base 从 `commerce-db` Secret 为 Trade 注入优惠券台账连接与凭据，Kind overlay 选择 `mock` 支付/退款渠道；新增清单覆盖测试与 MySQL 持久化回归测试；修复新品无库存台账时 `JdbcShopInventoryReader` 入库 404 的 LEFT JOIN 缺陷。
- 命令、断言与剩余边界见 [本地验收缺口补齐证据](local-acceptance-gaps-2026-12-21.md)。后续退款补券 Trade 接线、Kind 活测试 CI 入口、商品详情图片/属性、可选订单 Worker、MySQL 备份组件与生产清单见 [剩余生产就绪项补齐证据](remaining-production-readiness-2026-12-21.md)。

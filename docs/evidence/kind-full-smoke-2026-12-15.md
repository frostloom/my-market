# 完整 Kind 冒烟：12 个普通链路工作负载与依赖：2026-12-15

本次在全新的单节点 Kind 集群中应用 `deploy/kustomize/overlays/kind`，验证
Java commerce、Go AI / mall / analytics 共 12 个普通链路工作负载及其依赖、
迁移任务、探针、NetworkPolicy、PDB 与 HPA 能在真实集群中启动并连通。

## 环境与构建

- Kind 集群：`my-market-smoke`，Kubernetes v1.37.0，单控制平面节点。
- 镜像从当前 `main` 源码重新构建并导入节点：
  - Java：`commerce-core`、`commerce-edge`、`trade-service`
  - Go / 分析：`billing`、`router`、`agent`、`gateway`、`query-api`、
    `behavior-collector`、`mall-goods`、`mall-order`、`mall-bff`
- 依赖镜像：MySQL 8.0.40、Redis 7、Kafka 3.7.0、ClickHouse 24.8、Keycloak
  26.4.2、Mailpit、RocketMQ 5.5.1。
- 先用 `kubectl create configmap` 从仓库文件创建 `keycloak-realm`、
  `rocketmq-local-init`、`market-schema`，再执行：

```bash
kubectl kustomize deploy/kustomize/overlays/kind \
  | kubectl --context kind-my-market-smoke -n my-market-smoke apply -f -
```

## 结果

### 工作负载与依赖全部就绪

| 对象 | 结果 |
|---|---|
| 应用 Deployment | 12/12，全部 2/2 Ready |
| 依赖 Deployment | 9/9（MySQL、Redis、Kafka、ClickHouse、Keycloak、Mailpit、RocketMQ 3 个组件）Ready |
| Service | 21 个（12 应用 + 9 依赖）均有 Endpoints |
| ServiceAccount | 12 个应用各自独立账号，`automountServiceAccountToken: false` |
| Secret | 6 个（`commerce-db`、`commerce-callback`、`gateway-tokens`、`go-service-db`、`commerce-analytics`、`clickhouse-credentials`） |
| PDB | 12 个，`minAvailable: 1`，允许中断数均为 1 |
| HPA | 12 个；安装 metrics-server v0.7.2 后全部显示真实 CPU 指标（1%–5% / 70%），副本保持 2 |
| NetworkPolicy | 21 个（12 应用 + 9 依赖），默认拒绝入站 |

### 初始化 Job

| Job | 结果 |
|---|---|
| `smoke-databases` | Complete；创建 `ai_gateway` 与 `market` 库 |
| `market-schema` | Complete；应用 `docs/spec/db-schema.sql` |
| `rocketmq-init` | Complete；创建 Trade topic / consumer group |
| `commerce-migrate` | Complete；`25 migration(s) applied` |

`commerce-migrate` 在首次整体 apply 时与 MySQL 启动并发，MySQL 尚未接受连接
即退出（`the migration database is unreachable; nothing was applied`），这是
`backoffLimit: 0` 的既定运维步骤；MySQL Ready 后删除该 Job 并重新 apply 同名
Job，迁移一次完成。迁移完成后的 `trade-service` 日志不再出现缺表错误。

### 运行态探针与连通性

端口转发和集群内探测结果：

```text
commerce-edge /health/readiness   -> 200 {"status":"UP","datasource":"reachable"}
trade-service /health/readiness   -> 200 {"status":"UP","datasource":"reachable"}
gateway /healthz                  -> 200 {"status":"ok"}
mall-bff /healthz                 -> 200 ok
query-api /healthz                -> 200 ok
commerce-edge /api/catalog/products -> 401（OIDC 入口可路由）
trade-service /api/catalog/products -> 401（OIDC 入口可路由）
```

集群内服务链路：

```text
agent -> trade-service:8080/health/readiness -> UP
agent -> commerce-edge:8080/health/readiness -> UP
mall-bff -> mall-goods:9111                   -> reachable
mall-bff -> mall-order:9112                   -> reachable
mall-bff -> keycloak realm / token            -> 200，token_type=Bearer
billing -> mysql:3306 / kafka:9092 / redis:6379 -> reachable
query-api -> clickhouse:8123/ping             -> Ok
```

Keycloak 导入 realm 后会为 `commerce-edge-service` 生成客户端密钥；本次在
Kind 内通过 Admin API 读取该值并同步到 `gateway-tokens/market-service-client-secret`
后重启 `mall-bff`，服务账号换取 Bearer token 成功。密钥只存在集群内，未写入
仓库。

### NetworkPolicy 实测

无标签探针 Pod 访问 `commerce-edge:8080/health/readiness` 超时，证明默认拒绝
生效；带 `agent` 标签的请求侧访问 `trade-service:8080/health/readiness` 成功，
证明 agent 的商城调用已按策略放行。`mall-bff` 访问 `mall-goods:9110`（健康
口）被策略拦截，访问业务口 `9111` 可达；健康检查由 kubelet 完成，符合最小
暴露面设计。

### 清单测试

```text
go test ./deploy/kustomize/... ./deploy/compose/... -count=1
ok deploy/kustomize/base
ok deploy/kustomize/components/mtls
ok deploy/compose
```

## 边界

- 单节点 Kind 集群；多节点调度、节点 drain 与跨节点 HPA 容量在后续任务验证。
- metrics-server 为本次冒烟额外安装；PDB 拒绝驱逐、canary 灰度比例等原有
  Java-only 结论仍以 `docs/evidence/plan4/kind-smoke.md` 为准。
- 依赖使用 `emptyDir`、单副本，属于冒烟拓扑；生产高可用拓扑由对应平台提供。
- 秒杀工作负载未包含在本次普通链路清单中。

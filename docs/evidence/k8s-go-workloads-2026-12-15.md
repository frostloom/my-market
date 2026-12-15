# 普通链路 Go / AI / 分析工作负载 K8s 清单：2026-12-15

此前 `deploy/kustomize/base` 只声明 Java commerce 与 gateway/query-api，billing、
router、agent、behavior-collector、mall-goods、mall-order、mall-bff 只在 Compose
运行。本次为这些普通链路工作负载补齐可渲染、可隔离、可扩缩的 K8s 清单。

## 新增清单

- `deployment-platform.yaml`：7 个 Deployment，每个 2 副本、独立 ServiceAccount、
  非 root / 只读根文件系统 / `/tmp` emptyDir、startup/liveness/readiness 探针和
  资源 requests/limits。
  - billing：gRPC 9101、admin HTTP 9103，探针走 admin `/healthz`；`LISTEN_HOST=0.0.0.0`。
  - router：HTTP 9102，`LISTEN_HOST=0.0.0.0`。
  - agent：HTTP 9105，`LISTEN_HOST=0.0.0.0`，通过 `COMMERCE_TRADE_URL` 启用买家商城工具。
  - behavior-collector：HTTP 18110，读取 `commerce-analytics/actor-salt`。
  - mall-goods：gRPC 9111、健康 HTTP 9110，读取 `go-service-db/market-dsn`。
  - mall-order：gRPC 9112、健康 HTTP 9120，`ORDER_TASK_TRANSPORT=legacy`，读取
    `go-service-db/market-dsn` 与控制面 token。
  - mall-bff：HTTP 18090，`COMMERCE_ENTRY=java`，读取 OIDC 服务客户端密钥、
    `commerce-callback/pay-callback-secret` 与控制面 token。
- `service-platform.yaml`：7 个 ServiceAccount（`automountServiceAccountToken: false`）
  与对应 ClusterIP Service。
- `networkpolicy-platform.yaml`：7 个默认拒绝双方向策略，仅放行实际调用方、DNS、
  MySQL/Redis/Kafka/Keycloak、Billing/Trade 以及 agent 的外部 HTTPS 出口。
- `ha.yaml`：为 7 个工作负载追加 `PodDisruptionBudget`（`minAvailable: 1`）与
  `HorizontalPodAutoscaler`（2 副本起、CPU 70%）。
- `configmap.yaml`：补充 Go/AI 服务共享地址（`BILLING_ADDR`、`BILLING_ADMIN_ADDR`、
  `BILLING_TARGET`、`ROUTER_ADDR`、`AGENT_ADDR`、`GATEWAY_ADDR`、`GOODS_ADDR`、
  `ORDER_ADDR`、`COMMERCE_TRADE_URL`、`KAFKA_BROKERS`、
  `MARKET_SERVICE_CLIENT_ID`），让 gateway 与各服务使用同一集群内地址。
- `networkpolicy.yaml`：trade-service 与 commerce-edge 入站放行 agent，供 AI
  客服的商城工具调用。
- `deployment-trade.yaml`：补充 `BILLING_CONTROL_TOKEN` 从 `gateway-tokens` 读取，
  配合 `BILLING_TARGET` 让 Java 履约 worker 能调用 Billing。
- dev/canary overlay：补充 7 个镜像 tag、`go-service-db`（market/billing DSN）、
  `commerce-analytics/actor-salt`，以及 `gateway-tokens` 的
  `market-service-client-secret`、`agent-llm-api-key` 占位值；kind overlay 同步
  镜像 tag。
- kind overlay 补充 Redis、Kafka（KRaft）、ClickHouse 依赖与对应默认拒绝入站
  策略，增加 `smoke-databases` 与 `market-schema` 初始化 Job，并为已有 MySQL /
  Keycloak 策略放行新增 Go 工作负载。

## 测试

- `platform_workloads_test.go`：
  - 每个普通链路工作负载都有 Deployment / Service / ServiceAccount / PDB / HPA /
    NetworkPolicy；
  - billing/router/agent 设置 `LISTEN_HOST=0.0.0.0`；
  - Go 工作负载读取正确的 Secret 键并挂载共享 ConfigMap；
  - agent 可进入 commerce-edge 与 trade-service 的商城接口；
  - 共享地址与 `mall-bff` 默认 Java 入口存在。
- `deployability_test.go` 将 Spring datasource 检查限定到 Java 镜像，Go 工作负载
  的 DSN 由平台测试单独检查。

验证结果：

```text
go test ./deploy/kustomize/base -count=1
go test ./deploy/... -count=1
go build ./...
kubectl kustomize deploy/kustomize/overlays/dev    # 12 Deployments, 12 NetworkPolicies
kubectl kustomize deploy/kustomize/overlays/canary
kubectl kustomize deploy/kustomize/overlays/kind
```

全部通过。

## 边界

- 本次只验证清单渲染与静态契约，没有在真实 Kind 集群重新部署；现有
  `kind-smoke.md` 记录的仍是 Java-only 冒烟。运行完整冒烟前仍需按脚本从
  `deploy/keycloak/realm/my-market-realm.json`、`scripts/rocketmq-local-init.sh`
  与 `docs/spec/db-schema.sql` 创建 `keycloak-realm`、`rocketmq-local-init`、
  `market-schema` ConfigMap，并注入与 Keycloak `commerce-edge-service` 客户端
  一致的 `gateway-tokens/market-service-client-secret`。
- 秒杀工作负载（mall-seckill / mall-seckill-consumer / mall-order-worker）按用户
  安排暂缓，未纳入本次清单。
- gateway 的外部 LLM 与 billing/router/agent 的真实连通性需要集群依赖就绪后验证；
  agent 的 LLM API key 在 overlay 中是占位值。

gateway：AI 域推理数据面（代码位于根模块 `github.com/frostloom/my-market`）。

对外提供 OpenAI 兼容 API，对内串起「鉴权 → 计费预扣 → 选路 → 上游 → 结算」这条链。它是 AI 域唯一暴露给业务方的推理入口，也是 mall-bff 会话链路（`/auth/*`）的上游。

## 端口与路由

| 路径 | 说明 |
|---|---|
| `:18080/v1/chat/completions` | OpenAI 兼容，非流式 + SSE 流式 |
| `:18080/v1/responses` | Responses API 兼容 |
| `:18080/auth/*` | 会话鉴权代理，mall-bff 依赖它 |
| `:18080/portal/*` | 租户自助面板（余额、流水、充值） |
| `:18080/admin/*` | 管理端 |
| `:18080/` | 管理面板首页（健康检查探这个，无 `/healthz`） |

默认端口是 `8080`，compose 显式设为 `18080`（避开宿主占用）。

## 请求链

中间件按固定顺序执行（`cmd/gateway/main.go`）：

```
APIKey（先拒绝坏 key）→ Idempotency（生成 request_id）→ RateLimit（按租户）
```

- **APIKey**：校验 Bearer key，解析租户身份。请求体里的 `tenant_id` 一律不信。
- **Idempotency**：`Idempotency-Key` 混入 tenant 派生确定性 `request_id`；同 key 换 body 重用会被 billing 的 Reserve 指纹拒绝。
- **RateLimit**：Redis Lua 令牌桶，`RATE_LIMIT_PER_MIN`（默认 600）、burst 默认 `min(rate, 100)`。

## 流式与超时

SSE 流式中继逐行转发并计 usage。两处上限：非流式响应体 8MB、SSE 单行 1MB。流总超时维持「拍板设计 + 可选加固」的降级判定（REVIEW-2026-11-21 §十-A）。

## 配置

| 变量 | 默认 | 说明 |
|---|---|---|
| `GATEWAY_PORT` | `8080`（compose: `18080`） | |
| `CONTROL_PLANE_TOKEN` | 必填 | |
| `ADMIN_TOKEN` | — | 管理端；恒时比较 |
| `RATE_LIMIT_PER_MIN` / `RATE_LIMIT_BURST` | `600` / `min(rate,100)` | |
| `BILLING_ADDR` | — | gRPC `billing:9101` |
| `BILLING_ADMIN_ADDR` | — | `http://billing:9103` |
| `ROUTER_ADDR` | — | `http://router:9102` |
| `AGENT_ADDR` | — | `http://agent:9105` |
| `RECONCILER_ADDR` | — | `http://reconciler:9106`（compose 未起，面板该项显示不可达） |
| `REDIS_ADDR` / `REDIS_PASSWORD` | — | 限流与会话 |

## 前端

`services/gateway/web/` 是本服务自带的 Vue 前端（dashboard / portal / shared），由本服务托管。商城双前端（R6）尚未建立，`mall-bff` 目前不托管静态资源。

## 测试

```bash
CGO_ENABLED=0 go test ./services/gateway/... -count=1
```

AI 域走失败名基线棘轮（`tools/verify/ci-baseline-ai-gateway.txt`），只拒绝基线之外的新增失败。

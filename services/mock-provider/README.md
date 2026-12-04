mock-provider：AI 域测试替身（代码位于根模块 `github.com/frostloom/my-market`）。

一个假的 OpenAI 兼容上游，返回**可控 token 数**的响应，用于在不花钱、不依赖真实模型的情况下验证 gateway → router → billing 这条链路。仅用于开发/测试/故障演练，不参与生产流量。

## 端口与路由

`:9201` HTTP。

| 路径 | 说明 |
|---|---|
| `/healthz` | 探活 |
| OpenAI 兼容 chat 接口 | 非流式 + SSE 流式（含 usage 帧） |

## 故障注入

这是它的主要价值——可以人为制造下游故障来验证熔断与容灾：

| 变量 | 默认 | 说明 |
|---|---|---|
| `MOCK_PROVIDER_PORT` | `9201` | |
| `MOCK_PROVIDER_NAME` | `mock-provider` | |
| `MOCK_COMPLETION_TOKENS` | `5000` | 每次返回的 token 数（计费断言用） |
| `MOCK_FAIL_RATE` | `0` | 失败率百分比 0–100，超出范围启动即退出 |
| `MOCK_LATENCY_MS` | `0` | 人为延迟，用于超时/熔断演练 |

## 一个已知的 compose 陷阱

`services/billing/scripts/schema.sql` 的种子把 provider 地址写成宿主回环 `http://127.0.0.1:9201/9202`。容器内的 router 够不到 `127.0.0.1`，所以 **gateway → router → mock 这条完整链路在 compose 下默认不通**（本服务自身启动和健康不受影响）。

要走通，需用 admin API 或 SQL 把 provider 重指到服务名 `http://mock-provider:9201`。

## 测试

无单元测试文件——它本身就是测试工具，被 gateway/router/billing 的集成测试和 `scripts/smoke-*.sh` 使用。

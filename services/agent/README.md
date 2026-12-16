agent：AI 域客服（代码位于根模块 `github.com/frostloom/my-market`）。

按意图路由到不同处理路径，能调工具查余额、查账单、办退款，但**执行层不信任 LLM**。

## 端口

`:9105` HTTP。`/healthz` 供 compose 探活。

## 安全模型

这是本服务最重要的一条设计约束：

- **tenant 只来自** `billing.ValidateAPIKey`，绝不取 LLM 输出或请求体。
- **工具操作走 billing admin 接口**，且严格限定在该租户作用域内。
- **写操作二次确认**：LLM 提议的写动作（退款等）不直接执行，先进入确认状态机，由用户明确确认后才落地。
- **全量审计**：每次工具调用都留审计记录。

换句话说，LLM 只负责"理解与提议"，真正的授权与执行由确定性代码完成。

## 处理路径

| 路径 | 说明 |
|---|---|
| 快路径（fast_path） | 无需 LLM 的确定性意图（如查余额），直接走 billing 读 |
| LLM 路由 | function calling 选择工具，带上下文预过滤（context_prefilter） |
| 澄清（clarification） | 意图不明确时反问，而不是猜 |

## LLM 配置

| 变量 | 默认 | 说明 |
|---|---|---|
| `AGENT_LLM_BASE_URL` | `https://api.deepseek.com` | |
| `AGENT_LLM_API_KEY` | 空 | **留空可正常启动**；每次会话返回明确错误提示，不影响服务健康 |
| `AGENT_LLM_MODEL` | `deepseek-flash` | |
| `AGENT_LLM_PROTOCOL` | 自动 | `openai` / `anthropic` |
| `AGENT_LLM_MAX_TOKENS` | 上游默认 | |
| `AGENT_LLM_DEBUG` | — | `1` 时把发往上游的请求体落盘（排查卡住用） |

## 其它配置

| 变量 | 说明 |
|---|---|
| `AGENT_PORT` | 默认 `9105` |
| `CONTROL_PLANE_TOKEN` | 必填，缺失则启动即退出 |
| `BILLING_ADDR` / `BILLING_ADMIN_ADDR` | 余额与工具操作 |
| `AGENT_INTERNAL_TOKEN` | 内部调用凭据 |
| `ADMIN_DEFAULT_TENANT` | 默认租户 |

## 测试

```bash
CGO_ENABLED=0 go test ./services/agent/... -count=1
```

CI 直接执行 AI 域 Go 测试。当前客服回归数据保留在 `eval/ai-gateway/`（`cases`、`intent-suite`、`contracts`），由 `services/agent/tools/eval` 和契约测试读取。

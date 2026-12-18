agent：AI 域客服（代码位于根模块 `github.com/frostloom/my-market`）。

按意图路由到不同处理路径，能调工具查余额、查账单、办退款，但**执行层不信任 LLM**。

## 端口

`:9105` HTTP。`/chat` 对话与 SSE、`POST /actions` 结构化卡片决策（`confirm`/`cancel`/`pause`/`resume`）、`GET /tasks?session_id=...` 会话任务快照、`/healthz` 供 compose 探活。

子 Agent 进程（`cmd/subagents`）监听 `:9106` HTTP：`/healthz`、`/a2a/knowledge`（知识子 Agent）、`/a2a/commerce`（商城子 Agent，提供商品/订单/售后/优惠券读取与购物车/售后写 skill，挂载前提是配置 `COMMERCE_TRADE_URL`）与 `/a2a/billing`（计费子 Agent，提供余额/账单/套餐/订阅/模型目录读取与退款/退订等写 skill，挂载前提是配置 `BILLING_ADMIN_ADDR`），镜像 `my-market/agent-subagents:local`。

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
| 确认与动作生命周期 | 待确认操作保存在会话 `pending_actions`，保留旧版 `pending_action` 镜像；写操作通过卡片 `action_id` 决策，不可逆动作执行二次确认，状态迁移写入 `agent_tasks`/`agent_action_events` 并在 SSE 推送 `task` 事件 |
| LLM 路由 | function calling 选择工具，带上下文预过滤（context_prefilter） |
| 澄清（clarification） | 意图不明确时反问，而不是猜 |
| A2A 子 Agent（`AGENT_A2A_ENABLED=1`） | 启动时拉取 `AGENT_SUBAGENTS` 的 Agent Card，把远程 skill 以 `subagent__<agent>__<skill>` 工具暴露给 LLM；主 Agent 构造签名 `CallerContext` 调用子 Agent，知识子 Agent 替换 `search_platform_knowledge`，商城子 Agent 替换五个商城读工具以及 `add_to_cart`、`request_after_sale` 写工具，计费子 Agent 替换六个计费读工具与 `recharge`、`refund_recharge`、`subscribe_plan`、`change_plan`、`cancel_subscription` 写工具；计费远程工具按 `CanUseAI`/`CanViewBilling` 角色门禁过滤，无工作区买家不暴露；写 skill 的 `action_id` 原样进入主 Agent 卡片并经 `actions/decide` 路由回子 Agent；买家 bearer 仅经内部请求头透传；浏览器端继续剥离引用、`trace` 与 `telemetry` |

### A2A 与子 Agent 配置

| 变量 | 默认 | 说明 |
|---|---|---|
| `AGENT_A2A_ENABLED` | `0` | 主 Agent 开关：`0` 保持单 Agent 路径，`1` 注册子 Agent 并将远程 skill 暴露给 LLM；其他值启动失败 |
| `AGENT_SUBAGENTS` | `http://subagents:9106/a2a/knowledge,http://subagents:9106/a2a/commerce,http://subagents:9106/a2a/billing`（compose） | 子 Agent 基础 URL 白名单，逗号分隔；关闭商城或计费子 Agent 时移除对应 URL |
| `AGENT_SUBAGENTS_REFRESH_INTERVAL` | `5m` | 定时刷新子 Agent Card；刷新失败保留上一份有效 Card |
| `AGENT_A2A_SECRET` | 空 | `CallerContext` HMAC 密钥；留空时由 `CONTROL_PLANE_TOKEN` 派生，主 Agent 与 subagents 必须同值 |
| `SUBAGENTS_PORT` | `9106` | subagents 监听端口 |
| `SUBAGENTS_PUBLIC_URL` | `http://127.0.0.1:9106/a2a/knowledge` | 知识子 Agent Card 公开地址；compose 置 `http://subagents:9106/a2a/knowledge` |
| `SUBAGENTS_COMMERCE_PUBLIC_URL` | `http://127.0.0.1:9106/a2a/commerce` | 商城子 Agent Card 公开地址；compose 置 `http://subagents:9106/a2a/commerce` |
| `COMMERCE_TRADE_URL`（subagents） | 空（本地）/ `http://trade-service:8080`（compose） | 商城子 Agent 调用的 Trade 地址；为空时不挂载 `/a2a/commerce`，同时从 `AGENT_SUBAGENTS` 移除商城 URL |
| `SUBAGENTS_BILLING_PUBLIC_URL` | `http://127.0.0.1:9106/a2a/billing` | 计费子 Agent Card 公开地址；compose 置 `http://subagents:9106/a2a/billing` |
| `BILLING_ADMIN_ADDR`（subagents） | 空（本地）/ `http://billing:9103`（compose） | 计费子 Agent 调用的 Billing Admin 地址；为空时不挂载 `/a2a/billing`，同时从 `AGENT_SUBAGENTS` 移除计费 URL |
| `AGENT_CONFIRMATION_SECRET`（subagents） | 空 | 商城写操作确认令牌 HMAC 密钥；留空时由 `CONTROL_PLANE_TOKEN` 派生，与主 Agent 本地确认路径同口径；多副本必须同值 |

subagents 进程读取 `CONTROL_PLANE_TOKEN`、`MYSQL_DSN`、`REDIS_ADDR`/`REDIS_PASSWORD`、`AGENT_LLM_*`、`AGENT_KNOWLEDGE_ENABLED`/`AGENT_KNOWLEDGE_DIR`、`AGENT_A2A_SECRET`、`AGENT_CONFIRMATION_SECRET`、`SUBAGENTS_COMMERCE_PUBLIC_URL`、`COMMERCE_TRADE_URL`、`SUBAGENTS_BILLING_PUBLIC_URL` 与 `BILLING_ADMIN_ADDR`。知识子进程要求 `AGENT_KNOWLEDGE_ENABLED=1` 且语料可加载，否则启动失败；配置 `COMMERCE_TRADE_URL` 时挂载 `/a2a/commerce`，提供商品检索/比较、订单、售后、优惠券读取与 `commerce.add_to_cart`、`commerce.request_after_sale` 写 skill；配置 `BILLING_ADMIN_ADDR` 时挂载 `/a2a/billing`，提供六个计费读 skill 与 `billing.refund_recharge`、`billing.cancel_subscription` 等写 skill。写 skill 的确认令牌/幂等键、主体/会话/工作区绑定、动作状态与 `actions/decide` 路由由对应子 Agent 负责，动作记录存放在共享 Redis（`agent:commerce:action:`、`agent:billing:action:` 前缀），动作事件经任务存储写入 `agent_action_events`。启动时自动迁移 `agent_tasks` 与 `agent_action_events` 表。

子 Agent 任务与审计写入 Billing 管理的 `agent_tasks` 与 `agent_action_events` 表，管理端通过 Gateway `GET /admin/agent-events`（`X-Admin-Token`，支持 `session_id`、`agent_id`、`event_type` 等过滤）读取时间线。

### 本地启动

```bash
# 主 Agent（:9105）
CONTROL_PLANE_TOKEN=<token> AGENT_LLM_API_KEY=<key> go run ./services/agent/cmd/agent

# 知识子 Agent（:9106）；AGENT_KNOWLEDGE_ENABLED=1 必填
CONTROL_PLANE_TOKEN=<token> AGENT_KNOWLEDGE_ENABLED=1 AGENT_LLM_API_KEY=<key> \
  COMMERCE_TRADE_URL=http://127.0.0.1:18092 \
  BILLING_ADMIN_ADDR=http://127.0.0.1:9103 \
  go run ./services/agent/cmd/subagents
```

Compose 默认 `AGENT_A2A_ENABLED=0`，不改变既有部署行为；需要走子 Agent 时在 `.env` 置 `AGENT_A2A_ENABLED=1` 并重建 agent（compose 同时起 `subagents` 服务）。

### 数据库升级说明

A2A 任务的远程工具名最长超过旧字段宽度，`agent_audit_log.tool` 已扩为 `VARCHAR(64)`（GORM 模型与 `services/billing/scripts/schema.sql` 同步）。新库与 dev 库由 billing 启动时的全量 AutoMigrate 或 subagents 启动时的任务表 AutoMigrate 更新；既有旧库在升级前手工执行：

```sql
ALTER TABLE agent_audit_log MODIFY tool VARCHAR(64) NOT NULL;
```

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
go vet -tags 'e2e_agent_commerce,e2e_commerce,e2e_analytics' ./tests/e2e/
```

CI 直接执行 AI 域 Go 测试。当前客服回归数据保留在 `eval/ai-gateway/`（`cases`、`intent-suite`、`contracts`），由 `services/agent/tools/eval` 和契约测试读取。

真实链路契约测试（需要已重建的本地栈与买家 JWT）：

```bash
MARKET_E2E_GATEWAY_URL=http://127.0.0.1:18080 \
MARKET_E2E_BUYER_TOKEN="$TOKEN" \
MARKET_E2E_ADMIN_TOKEN="$ADMIN_TOKEN" \
go test -tags e2e_agent_commerce ./tests/e2e -run '^(TestAgentKnowledgeSubagentContract|TestAgentCommerceReadSubagentContract|TestAgentCommerceWriteSubagentContract)$' -count=1 -v
```

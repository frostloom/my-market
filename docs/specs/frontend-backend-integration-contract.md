# 前端接入契约：AI 客服、商品目录与 AI 路由

> 适用范围：桌面端 `customer-web` / `operations-web` 接入聊天（`assistant`、`confirmAI`、`expired`）、商品目录与编辑、AI 工作空间与账单、媒体上传、消息 WebSocket、物流轨迹、秒杀运营与评价/售后扩展接口。
>
> 证据与背景：[桌面前端接入后端评估](../evidence/design-v2-desktop-integration-2026-12-16.md)、[AI 客服商城工具接入](../evidence/agent-commerce-chat-2026-12-15.md)、[全链路联调矩阵](../evidence/full-chain-integration-matrix-2026-12-16.md)、[AI 客服服务规格](ai-customer-service.md)、[前端剩余缺口补齐证据](../evidence/frontend-remaining-gaps-2026-12-21.md)。

## 1. 鉴权与路由矩阵

### 1.1 入口与凭据

| 场景 | 方法与路径 | 凭据 | 网关到上游的转发 | 失败状态 |
|---|---|---|---|---|
| 浏览器 AI 客服（无工作空间） | `POST /api/ai/assistant/chat` | Keycloak JWT `Authorization: Bearer <token>` | Gateway 验签后向 Agent `/chat` 转发 `Authorization`、`Content-Type`；不设置 `X-Agent-Workspace-ID` | 缺失/非法 JWT：401；服务账号：403；Agent 不可达：502；请求体 >64 KiB：413 |
| 浏览器 AI 客服（工作空间） | `POST /api/ai/workspaces/:id/chat` | Keycloak JWT + 路径 workspace ID | 同上，并设置 `X-Agent-Workspace-ID: <id>` | 401；workspace ID 非法：400；无成员资格或角色 `CanUseAI=false`：403；授权依赖不可用：503；Agent 不可达：502 |
| 旧门户聊天 | `POST /portal/chat` | 租户 API Key `Authorization: Bearer <agw/sk key>` + 可选 `X-Buyer-Authorization: Bearer <买家 JWT>` | Gateway 转发 `Authorization` 与 `X-Buyer-Authorization` 到 Agent `/chat` | 未授权：401；请求体 >64 KiB：400 `{"error":"read body failed"}`；Agent 不可达：502 |
| 管理端聊天 | `POST /admin/chat`、`POST /api/ai/admin/chat` | 旧管理会话或平台角色 JWT（`platform-operator`/`admin`） | 网关注入 `X-Agent-Internal`、`X-Agent-Tenant` | 401/403 |
| 浏览器卡片决策 | `POST /api/ai/assistant/actions`、`POST /api/ai/workspaces/:id/actions` | Keycloak JWT + 可选工作空间路径 ID | Gateway 转发到 Agent `/actions`，保留 `Authorization`、`X-Buyer-Authorization`；工作空间路由设置 `X-Agent-Workspace-ID` | 400 参数/二次确认缺失；403 会话归属；404 动作不存在；409 状态冲突/已过期 |
| 浏览器任务快照 | `GET /api/ai/assistant/tasks?session_id=...`、`GET /api/ai/workspaces/:id/tasks?session_id=...` | Keycloak JWT + 可选工作空间路径 ID | Gateway 转发到 Agent `/tasks`，保留查询串与上述请求头 | 400 缺少 `session_id`；403 会话归属；503 会话服务不可用 |
| 管理端卡片决策与任务快照 | `POST /admin/actions`、`POST /api/ai/admin/actions`；`GET /admin/tasks`、`GET /api/ai/admin/tasks` | 管理会话或平台角色 JWT | 网关注入 `X-Agent-Internal`、`X-Agent-Tenant`、`X-Agent-Subject`，租户来自请求体/查询 `tenant_id` 或默认租户 | 401/403；Agent 不可达 502 |
| AI 工作空间自助 | `/api/ai/workspaces*` | Keycloak JWT | Gateway 转发到 Billing `/ai/...`，设置 `X-Market-Subject` 为已验证 `sub`，覆盖客户端同名头；携带 `X-Control-Token`（配置时） | 401/403/400/404/409；Billing 不可达：502 |
| AI 执行历史 | `GET /api/ai/workspaces/:id/history`、`GET /api/ai/assistant/history` | Keycloak JWT | 同 AI 工作空间自助，设置 `X-Market-Subject` 为已验证 `sub`；查询参数原样透传到 Billing | 401/403/400/404/500；Billing 不可达：502 |
| AI 模型/套餐目录 | `GET /api/ai/models`、`GET /api/ai/plans` | Keycloak JWT | 分别代理到 Billing `/portal/models`、`/admin/plans`，只携带控制面令牌 | 401/403/503/502 |
| 商品目录 | `GET /api/catalog/products`、`GET /api/catalog/products/{productId}` | Trade 校验的 Keycloak JWT `Authorization: Bearer` | 浏览器直连 Trade 或同源代理 | 401；参数错误 400；详情缺失 404；错误体为 Java `{error:{code,message}}` |

`/api/ai/*` 统一由网关 `JWTAuth`（本地 JWKS 验签 RS256、校验 issuer/audience/exp/`sub`）与 `RequireUserPrincipal` 保护：无有效 JWT 返回 401，服务账号返回 403，响应带 `Cache-Control: no-store`。Legacy `/portal/*` 继续使用门户会话/API Key 中间件。所有 `/api/ai/*` 与 `/portal/chat` 响应带 `Cache-Control: no-store`。

### 1.2 工作空间角色能力

Billing `store.workspaceAccess` 按成员角色返回能力；`/api/ai/workspaces/:id/access` 原样返回以下字段：

| 角色 | `can_use_ai` | `can_view_billing` | `can_manage_billing` | `can_manage_members` | `can_manage_keys` | `can_view_usage` |
|---|---|---|---|---|---|---|
| `OWNER` | true | true | true | true | true | true |
| `DEVELOPER` | true | false | false | false | true | true |
| `BILLING_VIEWER` | false | true | false | false | false | true |

- 工作空间聊天：`CanUseAI=true` 的角色可进入对话；`DEVELOPER` 只获得计费只读工具；`OWNER` 获得计费读写工具；`BILLING_VIEWER` 在身份解析阶段返回 403。
- 工作空间账单：`can_view_billing=true` 的角色可读取余额、订阅与流水；`can_manage_billing=true`（仅 `OWNER`）可兑换余额券与取消自动续费。
- 普通买家无需工作空间即可使用 `/api/ai/assistant/chat`，该入口启用商城工具；安装平台知识库时同时开放公开只读 `search_platform_knowledge`，其余账户与计费工具保持关闭。
- 工作空间成员关系由 Billing 实时查询；撤销成员或禁用工作空间后，下一次聊天返回 403。

### 1.3 网关与 Agent 错误状态

| 状态 | 场景 | 响应体示例 |
|---|---|---|
| 401 | 网关无/坏 JWT、Agent JWT 验签失败、服务账号被 Agent 拒绝 | 网关中间件：`{"error":{"message":"unauthorized","type":"authentication_error"}}`；Agent：`{"error":"invalid token"}` |
| 403 | 服务账号访问 `/api/ai/*`；工作空间无权限；角色不能使用 AI；跨身份复用会话 | `{"error":{"message":"service account cannot access this route","type":"authentication_error"}}`；`{"error":"工作空间不可用或无权访问"}`；`{"error":"当前工作空间角色不能使用 AI"}`；`{"error":"无权访问该客服会话"}` |
| 400 | 聊天 JSON 非法、消息为空、workspace ID 非法；目录参数错误 | Agent：`{"error":"message 不能为空"}`；Trade：`{"error":{"code":"BAD_REQUEST","message":"limit must be between 1 and 100"}}` |
| 404 | 商品详情不存在；Billing 工作空间不存在 | `{"error":{"code":"NOT_FOUND","message":"product 5003 is not available"}}`；`{"error":"工作空间不存在"}` |
| 409 | 工作空间重名、成员冲突/最后所有者移除 | `{"error":"工作空间记录冲突"}` |
| 413 | 聊天或工作空间代理请求体超过 64 KiB | `{"error":"request body too large"}` |
| 502 | Agent/Billing 不可达 | `{"error":"agent unreachable"}` 或 `{"error":"upstream unreachable"}` |
| 503 | 工作空间授权客户端缺失（`workspace authorization unavailable`）；Billing 鉴权不可用；客服配置不可用；Trade 工作空间权威服务不可用 | Agent：`{"error":"workspace authorization unavailable"}`；`{"error":"客服配置暂不可用，请联系管理员或稍后重试"}`；Trade：`{"error":{"code":"WORKSPACE_AUTHORITY_UNAVAILABLE",...}}` |
| 500 | Agent 处理失败；Billing 内部错误 | Agent 进程错误见 2.5；Billing/网关 `{"error":"..."}` |

## 2. 聊天契约

### 2.1 请求

`POST /api/ai/assistant/chat`、`POST /api/ai/workspaces/:id/chat`、`POST /portal/chat`（旧门户）与 `/admin/chat` 共用以下 JSON 请求体（最大 64 KiB）：

```json
{
  "session_id": "可选，字符串；省略或空串时服务端生成",
  "message": "必填，字符串；服务端 TrimSpace 后拒绝空串"
}
```

| 字段 | 类型 | 说明 |
|---|---|---|
| `session_id` | string（可选） | 服务端生成格式 `sid_` + 16 位十六进制；同一对话的后续请求（包括确认/取消）复用同一值 |
| `message` | string（必填） | 用户文本；服务端去除首尾空白后判空，空串返回 `400 {"error":"message 不能为空"}` |
| `tenant_id` | number（仅管理内部路径） | 管理员切换目标租户；普通浏览器请求忽略该字段 |
| `stream` | boolean（可选） | 为 `true` 时返回 SSE 流；也可通过请求头 `Accept: text/event-stream` 触发。默认 `false` 返回完整 JSON |

请求头：

- `/api/ai/*`：`Authorization: Bearer <Keycloak access token>`；`Content-Type: application/json`。
- `/portal/chat`：`Authorization: Bearer <租户 API Key>`；可选 `X-Buyer-Authorization: Bearer <Keycloak 买家 token>`。
- 浏览器不需要发送 `X-Market-Subject`、`X-Agent-Workspace-ID`（workspace 路由由路径生成）、`X-Agent-Internal` 或 `X-Control-Token`；网关会覆盖或忽略客户端伪造头。

### 2.2 成功响应（HTTP 200）

| 字段 | 类型 | 说明 |
|---|---|---|
| `telemetry` | object | 本轮遥测：`total_latency_ms`、`turn_stage`、`llm_calls`、`jev_enabled`、`jev_calls`、`jev_errors`、`jev_blocked`、`jev_short_circuit`、`reply_repairs`、`knowledge_*`、`runtime`（`model`、`prompt_sha256`、`contract_sha256`、`customer_service_revision` 等）及 token 用量字段；仅管理员/旧门户响应返回，浏览器 JWT 路由（`/api/ai/assistant/chat`、`/api/ai/workspaces/:id/chat`）省略该字段 |
| `session_id` | string | 会话 ID；后续轮次原样回传 |
| `reply` | string | 面向用户的回答；浏览器 JWT 路由返回前已清理 `[KB-xxx]` 引用标记，普通用户页面直接展示该结果；确认/取消/过期/无待确认确认均通过该字段返回 |
| `trace` | array \| null | 工具审计摘要数组；普通浏览器 JWT 路由省略该字段，管理员/旧门户保留；无工具或短路路径可能为 `null`，前端按空数组处理 |
| `pending_confirm` | boolean | 是否存在待确认写操作 |
| `pending_preview` | string | 待确认预览文本；无待确认时为 `""` |
| `pending_tool` | string | 待确认工具名；无待确认时为 `""` |
| `pending_action` | object \| null | 旧客户端兼容镜像：当前激活卡片；无待确认时为 `null` |
| `pending_actions` | array | 全部待确认卡片，每项包含 `pending_id`、`action_id`、`task_id`、`subagent`、`tool`、`args`、`preview`、`status`、`cancel_policy`、`confirmation_level`、`irreversible`、`display_name`、`running_label`、可选 `expires_at` |
| `tasks` | array | 状态栏任务快照（最近 20 条），每项包含 `task_id`、`action_id`、`subagent`、`tool`、`display_name`、`running_label`、`state`、`visible_state`、`preview`、`checkpoint`、`compensation_status`、`attempts`、`cancel_policy`、`confirmation_level`、`irreversible`、`retryable`、`result`、`error`、`expires_at`、`created_at`、`updated_at` |

`trace` 数组元素：

| 字段 | 类型 | 说明 |
|---|---|---|
| `tool` | string | 工具名，如 `search_products`、`add_to_cart`、`get_balance` |
| `args` | string | 模型原始工具参数 JSON 字符串 |
| `confirmed` | boolean | 是否由用户确认后执行 |
| `preview` | string | 写操作预览文本（读操作为空串） |
| `result` | string | 工具返回或执行结果摘要 |
| `resolved_args` | string（可选） | 服务端解析后的参数 JSON 字符串 |
| `phase` | string（可选） | `read`、`preview`、`execute`、`subagent` |
| `outcome` | string（可选） | `success`、`failure`、`pending`、`clarification` |
| `duration_ms` | number | 执行耗时（毫秒） |

`pending_action` 对象：

| 字段 | 类型 | 说明 |
|---|---|---|
| `tool` | string | 待确认工具名 |
| `args` | object | 商城写操作使用执行层解析后的参数：加购为 `{product_id, quantity, cart_version}`，售后为 `{line_id, quantity, reason, operation_id}`；计费写操作使用模型提交并经预览校验的参数 |
| `preview` | string | 与 `pending_preview` 一致的预览文案 |
| `expires_at` | string（可选，RFC3339 UTC） | 商城写预览到期时间，例如 `2026-12-16T02:05:00Z`（预览时刻 + 5 分钟）；计费写操作无该字段 |

服务端在会话中保存 `ConfirmationToken`、`IdemKey` 与 `TenantID`；`pending_action` 只包含上表公开字段。

普通用户页面只展示 `reply` 与确认卡片（`pending_action`）：浏览器 JWT 路由（`/api/ai/assistant/chat`、`/api/ai/workspaces/:id/chat`）的响应省略 `trace` 与 `telemetry`，服务端同时移除回复中的 `[KB-xxx]` 引用标记。管理员页面（`/admin/chat`、`/api/ai/admin/chat`）及旧门户继续保留 `trace`、`telemetry` 与资料编号，供管理员查看调用过程和引用。

### 2.2.1 流式响应（SSE）

请求设置 `"stream": true` 或 `Accept: text/event-stream` 时，Agent 以 `Content-Type: text/event-stream; charset=utf-8` 返回 SSE，网关逐块透传并转发 `Accept` 请求头。认证失败、非法 JSON、空消息、工作空间 403 与会话读取失败仍在开始流之前返回普通 JSON 与对应 HTTP 状态。

SSE 事件按顺序为 `meta`、可选 `task`、零或多个 `delta`、`done`：

| 事件 | `data` 结构 | 说明 |
|---|---|---|
| `meta` | `{"session_id":"sid_..."}` | 首个事件，返回会话 ID；后续请求复用该值 |
| `task` | `{"session_id":"sid_...","task_id":"task_...","action_id":"act_...","state":"pending_confirmation","visible_state":"awaiting_confirmation","display_name":"...","running_label":"...", ...}` | 可选事件：当前流式 `/chat` 请求内发生待确认卡片创建、过期或 `/chat` 兼容确认等状态变化时推送任务快照；旧客户端可忽略。通过 `POST /actions` 决策时，状态变化从该响应顶层的 `task`/`tasks` 与 `pending_actions` 同步，刷新/重连调用 `/tasks` |
| `delta` | `{"delta":"..."}` | 回答文本增量片段；浏览器 JWT 路由在转发前已移除 `[KB-xxx]`/`【KB-xxx】` 引用标记（支持跨分片切分）。中间工具轮次若产生说明文本也可能出现在 `delta` 中 |
| `done` | 与 2.2 非流式成功响应相同的 JSON 对象 | 终止事件，始终发送；`reply` 为最终权威回复，`pending_*`、`pending_actions`、`tasks` 与确认卡片状态以该事件为准。处理失败时 `done` 携带 `error`、`session_id` 与 `pending_*`，管理员/旧门户额外携带 `trace`、`telemetry`；浏览器路由省略诊断字段 |

前端接入规则：

- 使用 `fetch` + `ReadableStream` 解析 SSE（`POST` 请求不能直接用 `EventSource`），按空行分隔事件，忽略未知事件与注释行。
- 收到 `task` 时按 `task_id` 更新状态栏任务；收到 `delta` 时追加到当前助手气泡；收到 `done` 后用 `done.reply` 校正最终文本，并用 `done.pending_confirm`/`done.pending_action`/`done.pending_actions`/`done.tasks` 更新确认卡片与状态机；随后关闭读取流，不自动重试确认请求。
- 流中断或 `done` 携带 `error` 时按 6 节归一错误，保留 `session_id` 与已有挂起卡片；浏览器路由仍不展示 `trace`/`telemetry`/引用。
- 非流式客户端保持原 JSON 行为，无需传 `stream` 字段。

### 2.3 响应示例

> 以下示例展示字段结构与关键取值；`telemetry`/`trace` 字段用于说明管理员与旧门户响应，浏览器 JWT 用户路由不返回这两个字段。实际 `telemetry` 包含完整 `TurnTelemetry` 字段（零值字段也会输出），示例为简洁省略了部分零值字段。

**预览响应（加购，`pending_action` 带 `expires_at`）**

```json
{
  "telemetry": {"total_latency_ms": 1842.6, "llm_calls": 2, "turn_stage": "process", "jev_enabled": true, "runtime": {"model": "deepseek-flash", "customer_service_revision": 3}},
  "session_id": "sid_5b1d4a7c9e0f2a63",
  "reply": "将把商品 5003 的数量增加 1（购物车版本 7）。\n\n请回复「确认」执行，或「取消」放弃。",
  "trace": [
    {
      "tool": "add_to_cart",
      "args": "{\"product_id\":5003,\"quantity\":1}",
      "confirmed": false,
      "preview": "将把商品 5003 的数量增加 1（购物车版本 7）。",
      "result": "等待确认",
      "resolved_args": "{\"product_id\":5003,\"quantity\":1}",
      "phase": "preview",
      "outcome": "pending",
      "duration_ms": 18.2
    }
  ],
  "pending_confirm": true,
  "pending_preview": "将把商品 5003 的数量增加 1（购物车版本 7）。",
  "pending_tool": "add_to_cart",
  "pending_action": {
    "tool": "add_to_cart",
    "args": {"product_id": 5003, "quantity": 1, "cart_version": 7},
    "preview": "将把商品 5003 的数量增加 1（购物车版本 7）。",
    "expires_at": "2026-12-16T02:05:00Z"
  }
}
```

**确认成功响应（同一 `session_id` 发送 `"确认"`）**

```json
{
  "telemetry": {"total_latency_ms": 420.3, "llm_calls": 0, "turn_stage": "process", "jev_enabled": true},
  "session_id": "sid_5b1d4a7c9e0f2a63",
  "reply": "已加入购物车：商品 5003 数量 1（购物车版本 8）。",
  "trace": [
    {
      "tool": "add_to_cart",
      "args": "{\"product_id\":5003,\"quantity\":1,\"cart_version\":7}",
      "confirmed": true,
      "preview": "将把商品 5003 的数量增加 1（购物车版本 7）。",
      "result": "已加入购物车：商品 5003 数量 1（购物车版本 8）。",
      "resolved_args": "{\"product_id\":5003,\"quantity\":1,\"cart_version\":7}",
      "phase": "execute",
      "outcome": "success",
      "duration_ms": 120.5
    }
  ],
  "pending_confirm": false,
  "pending_preview": "",
  "pending_tool": "",
  "pending_action": null
}
```

售后确认成功时 `reply` 形如 `已提交售后申请，申请编号 <id>（状态 REQUESTED）；这只创建申请，不会直接退款。`，`pending_action` 同样为 `null`。

**取消响应（同一 `session_id` 发送 `"取消"`）**

```json
{
  "telemetry": {"total_latency_ms": 12.1, "llm_calls": 0, "turn_stage": "process", "jev_enabled": true},
  "session_id": "sid_5b1d4a7c9e0f2a63",
  "reply": "好的，已取消本次操作，没有做任何改动。",
  "trace": null,
  "pending_confirm": false,
  "pending_preview": "",
  "pending_tool": "",
  "pending_action": null
}
```

**预览过期后的确认/取消响应（`now > expires_at`）**

```json
{
  "telemetry": {"total_latency_ms": 11.4, "llm_calls": 0, "turn_stage": "process", "jev_enabled": true},
  "session_id": "sid_5b1d4a7c9e0f2a63",
  "reply": "这次预览已过期，没有做任何改动。如需办理，请重新提交申请以生成新的预览。",
  "trace": null,
  "pending_confirm": false,
  "pending_preview": "",
  "pending_tool": "",
  "pending_action": null
}
```

服务端同时写 `expire_confirmation` 审计并清除挂起状态；未触发新预览时不下发旧的预览提醒。过期后用户普通消息会清除过期挂起并按正常对话继续。

**无待确认操作时发送 `"确认"`**

```json
{
  "telemetry": {"total_latency_ms": 9.8, "llm_calls": 0, "turn_stage": "process", "jev_enabled": true},
  "session_id": "sid_5b1d4a7c9e0f2a63",
  "reply": "当前没有待确认操作，没有执行任何改动。若需办理，请重新提出申请。",
  "trace": null,
  "pending_confirm": false,
  "pending_preview": "",
  "pending_tool": "",
  "pending_action": null
}
```

**计费写预览响应差异**：`pending_action` 存在并含 `tool`、`args`、`preview`，省略 `expires_at`；确认后执行结果与 `IdemKey` 幂等绑定，失败时可能保留挂起并返回 `pending_confirm=true`。

### 2.4 非 2xx 与处理中 500 错误体

- **Java Trade 错误**：`{"error":{"code":"BAD_REQUEST","message":"limit must be between 1 and 100"}}`；常见 code：`BAD_REQUEST`(400)、`NOT_FOUND`(404)、`FORBIDDEN`(403)、`CONFLICT`(409)、`PREVIEW_STALE`(409)、`COUPON_REJECTED`(409)、`ILLEGAL_STATE`(409)、`WORKSPACE_AUTHORITY_UNAVAILABLE`(503)、`EXTERNAL_OUTCOME_UNKNOWN`(502)。
- **Go 网关/Billing/Agent 平面错误**：`{"error":"..."}`，例如 `{"error":"message 不能为空"}`、`{"error":"工作空间不可用或无权访问"}`、`{"error":"agent unreachable"}`。
- **网关认证中间件错误**：`{"error":{"message":"unauthorized","type":"authentication_error"}}`（401/403）。
- **旧 BFF 兼容错误**：`{"code": "SOME_CODE", "message": "..."}`。
- **Agent 处理中 500**（例如模型调用失败、会话保存失败）：

```json
{
  "error": "session 读取失败",
  "telemetry": {"total_latency_ms": 32.5, "turn_stage": "process", "jev_enabled": true},
  "session_id": "sid_5b1d4a7c9e0f2a63",
  "trace": null,
  "pending_confirm": false,
  "pending_preview": "",
  "pending_tool": "",
  "pending_action": null
}
```

响应可能仍携带 `pending_confirm=true` 与 `pending_action`；前端保留 `session_id` 与挂起卡片，按 6 节规则归一错误并允许重试。

### 2.5 `session_id` 生命周期

1. 首次请求省略 `session_id`，服务端生成并返回；前端按会话持久保存。
2. 后续消息、确认 `"确认"`、取消 `"取消"` 都复用同一 `session_id`；工作空间对话同时复用同一 `/api/ai/workspaces/:id/chat` 路径。
3. 会话保存在 Redis `agent:session:<session_id>`，TTL 30 分钟；每次成功读写刷新 TTL。超过 TTL 后旧 `session_id` 的挂起操作消失，新消息按空会话处理。已完成的每轮用户/助手消息同步归档到 MySQL `agent_messages`，超过 Redis TTL 后仍可通过消息归档接口按 `session_id` 读取。
4. 同一 `session_id` 被不同身份/tenant 复用时返回 `403 {"error":"无权访问该客服会话"}`；前端应丢弃该 ID 并新建会话。
5. 退出登录、切换账号或开始新对话时清空本地 `session_id` 与挂起状态。

## 3. 前端状态机：`assistant` / `confirmAI` / `expired`

### 3.1 状态与转换

| 状态 | 触发 | 行为 |
|---|---|---|
| `idle` | 进入页面 / 新会话 | 展示输入框与欢迎语；无 `session_id` |
| `sending` | 发送普通消息 | 锁定重复提交（保留取消按钮可 AbortController）；显示加载态；等待响应 |
| `answered` | 返回 200 且 `pending_action=null` | 追加 `reply` 气泡；可选展示 `trace` 折叠面板；保持 `session_id` |
| `pendingConfirm`（`confirmAI` 页面状态） | 返回 200 且 `pending_confirm=true` / `pending_actions` 非空 | 新版页面按 `pending_actions` 渲染每张卡片（`preview`/`tool`/`args`/`status`/`irreversible` 等）；旧版页面读取 `pending_action` 镜像渲染单卡。有 `expires_at` 时启动倒计时；保留触发该预览的用户消息原文用于重新预览 |
| `confirming` | 点击「确认」 | 新版发送 `POST /actions`：`{"session_id": 同值, "action_id": 卡片 action_id, "decision": "confirm"}`；不可逆卡片先展示二次确认弹窗，最终确认再带 `"acknowledged_irreversible": true, "confirmation_level": 2`。旧版页面在单卡片非不可逆场景兼容发送 `{"session_id": 同值, "message": "确认"}`。禁用按钮；不做本地购物车/订单乐观更新 |
| `cancelling` | 点击「取消」 | 新版发送 `POST /actions`：`{"session_id": 同值, "action_id": 卡片 action_id, "decision": "cancel"}`；旧版页面兼容发送 `{"session_id": 同值, "message": "取消"}`；禁用按钮 |
| `expired`（`expired` 页面状态） | 前端计时器到达 `expires_at`，或服务端返回过期/失效回复且 `pending_confirm=false` | 清除本地 `pending_action` 与计时器；展示“本次确认已过期”与「重新预览」引导；保留 `session_id` 与原始请求消息 |
| `error` | 请求失败、非 2xx、网络超时 | 按 6 节归一错误；显示可重试提示；聊天 500 保留 `session_id` 与挂起卡片 |

转换规则：

- **预览卡片**：旧版页面可继续读取 `pending_action` 展示单卡；新版页面使用 `pending_actions` 逐卡展示，并通过 `POST /actions` 发送 `{session_id, action_id, decision}`。`action_id` 是不透明标识，前端按卡片原值回传，不解析也不推断其格式。存在多个卡片时先选择卡片再提交决策；不可逆卡片（`irreversible=true` / `confirmation_level=2`）点击确认先展示二次确认弹窗，最终确认携带 `acknowledged_irreversible:true` 与 `confirmation_level:2`。刷新或重连调用 `/tasks` 恢复 `tasks` 与 `pending_actions`。
- **状态栏**：根据 `tasks[].display_name`、`running_label` 与 `visible_state` 展示当前任务（`awaiting_confirmation`/`running`/`paused`/`succeeded`/`failed`/`cancelled`）；流式 `/chat` 期间监听 SSE `task` 事件增量更新并在 `done` 后以 `done.tasks` 校对；`POST /actions` 决策后用响应中的 `task`/`tasks` 更新，刷新/重连调用 `/tasks` 恢复。
- **确认/取消后状态**：以响应为准更新 `pending_confirm`/`pending_action`/`pending_actions`/`tasks`。无待确认项时清除卡片、计时器与本地挂起；`reply` 展示执行结果或失败指引。
- **确认失败保留挂起**：执行失败且响应仍返回 `pending_confirm=true` 时保留/更新确认卡片并展示 `reply`；若返回 `pending_confirm=false`，清除挂起。
- **商城确认失效**：服务端清除挂起并返回 `这次确认已失效或不匹配当前操作，请重新预览后再确认。` 或 `购物车已变化，请重新预览后再确认。`；前端进入 `expired`/重新预览引导，不自动再次确认。
- **过期计时器**：解析 `pending_action.expires_at`（RFC3339 UTC）计算 `remaining = Date.parse(expires_at) - Date.now()`；`remaining <= 0` 立即进入 `expired`；否则设置定时器（到期同时清理组件卸载时的 timer）。计费写操作没有 `expires_at`，不显示倒计时。
- **重新预览**：在 `expired` 状态点击「重新预览」时，用同一 `session_id` 重新发送触发预览的原始用户消息（例如“把商品 5003 加一件到购物车”）；服务端按当前购物车版本与库存生成新的 `pending_action` 与新的 `expires_at`。也可以由用户修改条件后重新发送。
- **无待确认时确认**：响应 `pending_confirm=false`、`pending_action=null`；前端直接展示服务端无操作回复，不展示确认卡片。
- **工作空间对话**：发送前调用 `/api/ai/workspaces/:id/access` 检查 `can_use_ai`；为假展示无权访问；403 展示无权状态；503 展示服务暂不可用并可重试；确认/取消沿用同一工作空间路径。
- **加载与超时**：网关聊天客户端超时 10 分钟（`chatHTTP`），Agent 单次 LLM 调用超时 180 秒且单轮最多 5 次工具迭代。前端请求超时设置不低于 10 分钟（建议 600–660 秒）；加载期间提供取消按钮并阻止重复发送。对确认请求不做自动重试：若响应丢失，重新读取购物车/售后状态核对结果，再决定是否重新预览。
- **禁止乐观写**：加购成功以具体购物车接口刷新为准；售后申请成功后刷新订单/售后列表；聊天响应只作为结果提示，不用本地猜测替换后端状态。
- **`trace` 与引用展示**：普通用户页面只展示 `reply` 与确认卡片，不展示 `trace`、`telemetry`、`[KB-xxx]` 引用、工具名或调用过程；浏览器 JWT 响应也不返回这些诊断字段。管理员页面使用管理员聊天接口时，可按 `phase`/`outcome`/`tool`/`preview`/`result`/`duration_ms` 折叠展示 `trace` 与 `telemetry` 诊断，并保留资料编号；不展示 `telemetry.runtime` 中的内部路径或哈希。

## 4. 商品目录契约

### 4.1 接口与鉴权

Trade-service 提供已发布商品的只读目录，任何已登录买家（有效 Keycloak JWT，audience 含 `my-market-api`）访问同一份已发布报价；列表与详情使用与结算预览相同的可售规则。

### 4.2 列表：`GET /api/catalog/products`

查询参数（均可选）：

| 参数 | 类型/取值 | 默认 | 校验与行为 |
|---|---|---|---|
| `q` | string | 空 | 去除首尾空白、忽略大小写匹配 `name`、`spec`、`category`、`shopName` |
| `shopId` | 正整数 | 无过滤 | `<=0` 返回 400 `shopId must be positive` |
| `category` | string（最多 32 字符） | 无过滤 | 去除首尾空白后按品类过滤；超过 32 字符返回 400 |
| `kind` | `NONE` / `CREDIT` / `SUBSCRIPTION`（忽略大小写） | 无过滤 | 非法值返回 400 `unknown entitlement kind: <value>` |
| `sort` | `default`（或 `id`）/ `newest` / `price_asc` / `price_desc` | `default`（`productId` 升序） | 非法值返回 400 `unknown sort: <value>`；`newest` 按 `productId` 降序；价格排序以 `productId` 升序打破并列 |
| `limit` | 1–100 整数 | 返回全部匹配项 | 超出范围返回 400 `limit must be between 1 and 100` |
| `offset` | ≥0 整数 | 0 | 负数返回 400 `offset must not be negative` |

响应：

- `200 OK`，`Content-Type: application/json`，响应体为 `ProductView` JSON 数组（无结果时为 `[]`）。
- 响应头 `X-Total-Count`：切片前的匹配总数（字符串整数），用于分页器总页数/总数展示。

`ProductView` 字段：

| 字段 | 类型 | 说明 |
|---|---|---|
| `productId` | number | 商品 ID |
| `skuId` | number | SKU ID |
| `shopId` | number | 店铺 ID |
| `shopName` | string | 店铺名 |
| `name` | string | 商品名 |
| `spec` | string | 规格描述 |
| `category` | string | 商品品类，默认 `精选`，最多 32 字符 |
| `aiProduct` | boolean | 是否 AI 商品 |
| `entitlementKind` | string | 权益类型 `NONE` / `CREDIT` / `SUBSCRIPTION` |
| `entitlementPlanRef` | string | 关联套餐引用（普通商品可为空串） |
| `priceCents` | number | 价格，整数分，CNY |
| `priceVersion` | number | 价格版本 |
| `availableStock` | number | 可售库存 |
| `productVersion` | number | 商品版本 |
| `images` | string[] | 商品图片 URL 列表，最多 8 张；支持 `http://`、`https://` 和站内相对路径 `/...` |
| `attributes` | object<string,string> | 商品属性键值映射，最多 32 项；键 1–64 字符，值最多 255 字符 |

错误响应采用 Java 统一格式：

```json
{"error":{"code":"BAD_REQUEST","message":"limit must be between 1 and 100"}}
```

### 4.3 详情：`GET /api/catalog/products/{productId}`

- `productId` 必须为正整数；非正数返回 `400 {"error":{"code":"BAD_REQUEST","message":"productId must be positive"}}`。
- 找到已发布商品返回 `200` + 单个 `ProductView`。
- 未找到返回 `404 {"error":{"code":"NOT_FOUND","message":"product <id> is not available"}}`。

### 4.4 前端商品卡片与详情映射

| 页面区域 | 字段 |
|---|---|
| 商品卡片标题/副标题 | `name`、`category`、`spec` |
| 店铺信息 | `shopName`（点击可跳店铺/筛选 `shopId`） |
| 价格 | `priceCents` 按整数分格式化为 CNY 元（见 6.2） |
| 库存标签 | `availableStock > 0` 显示可售/库存数；`availableStock == 0` 显示售罄并禁用加购 |
| 权益/AI 标识 | `aiProduct` 显示 AI 商品标识；`entitlementKind` 映射 `NONE`/`CREDIT`/`SUBSCRIPTION` 文案；`entitlementPlanRef` 在详情/权益说明中展示 |
| 详情页 | 复用列表字段；展示 `images` 画廊（无图片时回退占位图）与 `attributes` 属性列表；保存 `productId`、`skuId`、`shopId`、`priceVersion`、`productVersion` 供后续购物车/结算请求与版本校验 |
| 分页与筛选 | 用 `q`、`shopId`、`category`、`kind`、`sort`、`limit`、`offset` 组合请求；用 `X-Total-Count` 与 `offset/limit` 计算页码与是否还有下一页 |
| 图片与属性 | 商品草稿创建请求可传 `images`、`attributes` 与 `category`，列表与详情响应原样返回；分类与评价聚合沿用既有接口，扩展字段清单见[桌面前端接入评估](../evidence/design-v2-desktop-integration-2026-12-16.md) |

## 5. AI 路由汇总

以下路由均由网关 `/api/ai/*` 挂载，要求已验证人类 Keycloak JWT；工作空间路由由网关把路径与查询原样转发到 Billing `/ai/...`，并把 `X-Market-Subject` 设置为已验证主体。

| 方法与路径 | 请求 | 响应 | 角色/权限 | 常见错误 |
|---|---|---|---|---|
| `GET /api/ai/me` | 无 | `{"subject_id": string, "platform_roles": string[], "service_account": bool}` | 任意人类 JWT | 401 |
| `GET /api/ai/workspaces` | 无 | 确保 PERSONAL 工作空间存在后返回 `{"items":[WorkspaceSummary]}`；项字段 `workspace_id,name,kind,role,status,created_at` | 任意人类 JWT | 401 |
| `POST /api/ai/workspaces` | `{"name": string}`（去空白 1–64 字符，唯一） | 新建 ORGANIZATION 工作空间，调用者成为 `OWNER`；返回 `WorkspaceSummary` | 任意人类 JWT | 400 参数无效；409 重名 |
| `GET /api/ai/workspaces/:id/access` | 路径 ID | `WorkspaceAccess`：`workspace_id,kind,role,can_manage_members,can_manage_keys,can_use_ai,can_view_billing,can_manage_billing,can_view_usage` | 该工作空间 active 成员 | 400 ID 非法；403 非成员/禁用；404 工作空间不存在 |
| `GET /api/ai/workspaces/:id/overview` | 路径 ID | `{"access": WorkspaceAccess, "overview": MeView}`；`overview` 含 `balance`、`balance_cent`（分）、`ledger_balance`、`consistent`、`subscription`、`allowance`、`refresh_hours`、`plans`、`consumption`、`consumption_by_model`、`topups`、`money_allowance` | active 成员；页面按 `access.can_view_billing` 等能力控制财务分区展示 | 400/403/404/500 |
| `POST /api/ai/workspaces/:id/redeem` | `{"code": string}` | 兑换余额券并返回 `{"amount_cent": number, "balance_cent": number, "already_redeemed": bool}` | `can_manage_billing`（OWNER） | 400 兑换码无效/过期；403 非 OWNER；404 工作空间不存在 |
| `POST /api/ai/workspaces/:id/subscription/cancel` | `{}` | 取消自动续费并保留当期权益，返回 `{"plan_name": string, "refund": 0, "current_cycle_end": RFC3339}` | `can_manage_billing`（OWNER） | 400 无生效定期订阅/仅一次性套餐；403 非 OWNER；404 工作空间不存在 |
| `GET /api/ai/workspaces/:id/members` | 路径 ID | `{"items":[WorkspaceMemberView]}`；字段 `subject_id,role,status,invited_by_subject_id,created_at,updated_at` | active 成员可读 | 400/403/404 |
| `POST /api/ai/workspaces/:id/members` | `{"subject_id": string, "role": "OWNER"\|"DEVELOPER"\|"BILLING_VIEWER"}` | `{"ok": true}`；已存在 active 成员返回 409 | `can_manage_members`（OWNER） | 400/403/404/409 |
| `PATCH /api/ai/workspaces/:id/members/:subject` | `{"role": ...}` | `{"ok": true}`；降级最后一位 OWNER 返回 409 | `can_manage_members`（OWNER） | 400/403/404/409 |
| `DELETE /api/ai/workspaces/:id/members/:subject` | 路径 subject | `{"ok": true}`；停用成员（status=1）；移除最后 OWNER 返回 409 | `can_manage_members`（OWNER） | 400/403/404/409 |
| `GET /api/ai/workspaces/:id/keys` | 路径 ID | `{"items":[DownstreamKey]}`（`id,name,key_prefix,status,created_by_subject_id,created_at`） | `can_manage_keys`（OWNER/DEVELOPER） | 400/403/404 |
| `POST /api/ai/workspaces/:id/keys` | `{"name": string}`（1–64 字符，唯一约束由 Billing 管理） | `{"key": "sk-...", "item": DownstreamKey}`；明文 `key` 仅本次返回 | `can_manage_keys` | 400/403/404 |
| `DELETE /api/ai/workspaces/:id/keys/:keyID` | 路径 ID/keyID | `{"ok": true}` | `can_manage_keys` | 400/403/404 |
| `POST /api/ai/workspaces/:id/keys/:keyID/status` | `{"status": number}`（0 启用/1 停用等 Billing 状态值） | `{"ok": true}` | `can_manage_keys` | 400/403/404 |
| `GET /api/ai/workspaces/:id/usage?days=<n>` | 查询 `days` | `{"by_actor":[ActorUsageStat],"by_key":[KeyUsageStat]}`；字段含 token 数、`cost_cent`（分）、`calls` 等 | `can_view_usage`（OWNER/DEVELOPER/BILLING_VIEWER） | 400/403/404 |
| `GET /api/ai/workspaces/:id/history` | 可选查询 `session_id`、`tool`、`before_id`、`limit`（1–100，默认 20） | 执行历史分页：`{"items":[AuditHistoryItem],"has_more":bool,"next_before_id":number}`；见 5.1 | `can_use_ai`（OWNER/DEVELOPER）；`BILLING_VIEWER` 返回 403 | 400/401/403/404/500 |
| `GET /api/ai/assistant/history` | 可选查询 `session_id`、`tool`、`before_id`、`limit`（1–100，默认 20） | 同上；仅返回当前已验证主体在非工作空间入口（`tenant_id=0`）的执行记录，`result` 已移除资料编号 | 任意人类 JWT；只能读取本人记录 | 400/401/500 |
| `GET /api/ai/workspaces/:id/messages` | 可选查询 `session_id`、`role`（`user`/`assistant`）、`before_id`、`limit`（1–100，默认 20） | 长期消息归档分页：`{"items":[MessageHistoryItem],"has_more":bool,"next_before_id":number}`；见 5.2 | `can_use_ai`（OWNER/DEVELOPER）；`BILLING_VIEWER` 返回 403 | 400/401/403/404/500 |
| `GET /api/ai/assistant/messages` | 可选查询 `session_id`、`role`（`user`/`assistant`）、`before_id`、`limit`（1–100，默认 20） | 同上；仅返回当前已验证主体在非工作空间入口（`tenant_id=0`）的消息归档，已移除资料编号 | 任意人类 JWT；只能读取本人记录 | 400/401/500 |
| `GET /api/ai/models` | 可选查询 `vendor` | `{"items":[Model]}`；模型字段 `id,vendor,model_id,name,input_price_cent,output_price_cent,context_len,tags,status,created_at,updated_at`；仅上架且配置可用上游的模型 | 任意人类 JWT | 401/403/500/502 |
| `GET /api/ai/plans` | 查询原样透传 | `{"items":[Plan]}`；`Plan` 为 Billing store 结构，字段名按 Go JSON 输出：`ID,Name,PlanType,PriceMoney,ValidityDays,RefreshHours,WindowQuotaCent,WeekQuotaCent,CycleQuotaCent,AllowedModels,TierQuota,Status,CreatedAt,UpdatedAt` | 任意人类 JWT | 401/403/500/502 |

工作空间写操作返回 400 `工作空间参数无效` / 403 `无权访问该工作空间` / 404 `工作空间不存在` / 409 `工作空间记录冲突`。请求体最大 64 KiB，超限返回 413。**密钥明文只在创建响应出现一次**，前端展示后不落日志。

### 5.1 执行历史响应契约

`GET /api/ai/workspaces/:id/history` 读取该工作空间的全部工具执行记录；`GET /api/ai/assistant/history` 读取当前主体在无工作空间入口产生的记录。两个接口均按 `id` 倒序，使用 `before_id` 游标翻页：

- 查询参数：`session_id`（≤64 字符）、`tool`（≤64 字符，支持 `subagent__<agent>__<skill>` 远程工具名）为精确匹配；`limit` 1–100，默认 20；`before_id` 为上一页返回的 `next_before_id`。
- 响应：`items` 为 `AuditHistoryItem` 数组，`has_more` 表示还有下一页，`next_before_id` 仅在 `has_more=true` 时返回。
- `AuditHistoryItem` 字段：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | number | 审计记录 ID，按倒序排列 |
| `session_id` | string | 客服会话 ID |
| `workspace_id` | number | 工作空间 ID；普通买家入口记录为 `0` |
| `actor_subject_id` | string | 触发该执行的已验证主体；API Key 会话可能为空字符串 |
| `tool` | string | 执行工具或系统动作名，如 `subagent__knowledge__knowledge_answer`、`add_to_cart`、`search_platform_knowledge`、`expire_confirmation` |
| `args` | object \| null | 解析后的参数 JSON；空参数返回 `{}`，无法解析时返回 `null` |
| `confirmed` | boolean | 写操作是否经过用户确认 |
| `preview` | string | 写操作预览文案；无预览时为 `""` |
| `result` | string | 执行结果或错误文案；普通买家入口已移除 `[KB-xxx]` 等资料编号 |
| `outcome` | string | 执行状态：`success`、`failure`、`pending`、`expired`、`cancelled`、`blocked`、`clarification` |
| `created_at` | string | RFC3339 时间 |

`outcome` 在 Agent 写入审计时持久化；历史数据缺失该字段时由旧结果文案归类。工作空间接口按 `can_use_ai` 鉴权：`OWNER` / `DEVELOPER` 可读，`BILLING_VIEWER` 与非成员返回 403；普通买家接口只返回 `tenant_id=0 AND actor_subject_id=<当前主体>` 的记录。

### 5.2 长期消息归档响应契约

Agent 在每轮对话成功后把用户消息与助手最终回复成对写入 MySQL `agent_messages`；浏览器 JWT 路由写入的是清理引用后的回复。`GET /api/ai/workspaces/:id/messages` 与 `GET /api/ai/assistant/messages` 按 `id` 倒序分页读取归档消息，参数与历史接口一致：

- 查询参数：`session_id`（≤64 字符）精确匹配；`role` 可选 `user` 或 `assistant`；`limit` 1–100，默认 20；`before_id` 为上一页返回的 `next_before_id`。
- 响应：`items` 为 `MessageHistoryItem` 数组，`has_more` 表示还有下一页，`next_before_id` 仅在 `has_more=true` 时返回。
- `MessageHistoryItem` 字段：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | number | 归档消息 ID，按倒序排列 |
| `session_id` | string | 客服会话 ID |
| `workspace_id` | number | 工作空间 ID；普通买家入口记录为 `0` |
| `actor_subject_id` | string | 对话所属已验证主体；API Key 会话可能为空字符串 |
| `role` | string | `user` 或 `assistant` |
| `content` | string | 消息正文；普通买家入口已移除 `[KB-xxx]` 等资料编号 |
| `created_at` | string | RFC3339 时间 |

工作空间接口按 `can_use_ai` 鉴权（`OWNER`/`DEVELOPER` 可读，`BILLING_VIEWER` 与非成员返回 403）；普通买家接口只返回 `tenant_id=0 AND actor_subject_id=<当前主体>` 的记录。归档保存成功轮次的完整消息对，Redis 会话过期后仍可读取；处理失败或流式中断的轮次只在会话恢复需要时保留诊断字段，不写入消息归档。

## 6. 错误归一、金额与时间格式

### 6.1 错误归一为 `{status, code, message, retriable}`

前端 API 客户端统一解析以下响应体，并归一为 `{status, code, message, retriable}`：

| 来源 | 响应体形态 | 提取规则 |
|---|---|---|
| Java Trade/Edge | `{"error":{"code":"BAD_REQUEST","message":"..."}}` | `message = error.message`；`code = error.code` |
| 网关认证中间件 | `{"error":{"message":"unauthorized","type":"authentication_error"}}` | `message = error.message`；`code` 用状态映射（`UNAUTHORIZED`/`FORBIDDEN`），可附带 `type` 信息 |
| Go Gateway/Billing/Agent | `{"error":"..."}` | `message = error`；`code` 由 HTTP 状态映射或响应上下文补充（如 `errors.Is` 无法获取时用状态码） |
| Agent 处理中 500 | `error` 为字符串，同时含 `session_id`、`pending_*`；管理员/旧门户含 `telemetry`、`trace`，浏览器 JWT 路由省略这两个诊断字段；流式请求中该对象作为 `done` 事件发送 | `message = error`；保留响应供会话/卡片恢复 |
| 旧 BFF | `{"code":"...","message":"..."}` | 直接使用 `code`、`message` |

无 body 错误、网络错误与非 JSON 响应：

- 网络断开/超时：`status=0`，`code="NETWORK_ERROR"`，`message` 显示可重试提示，`retriable=true`。
- HTTP 401 → `code` 缺省 `UNAUTHORIZED`，前端清理会话并跳转登录页（保留返回路径）。
- HTTP 403 → `FORBIDDEN`，展示无权访问或行内工作空间角色提示。
- HTTP 400 → `BAD_REQUEST`，展示服务端 message。
- HTTP 404 → `NOT_FOUND`，详情页展示空态/返回列表。
- HTTP 409 → `CONFLICT`（或服务端 code 如 `PREVIEW_STALE`）；按页面动作重新读取对象或重新预览；`retriable=false`，由流程触发恢复。
- HTTP 413 → `PAYLOAD_TOO_LARGE`，聊天提示消息或请求体过大（64 KiB 限制）。
- HTTP 422/405：按服务端 message 展示，`retriable=false`。
- HTTP 429 → `RATE_LIMITED`，`retriable=true`（遵循退避）。
- HTTP 500/502/503/504 → `INTERNAL_ERROR`/`BAD_GATEWAY`/`UNAVAILABLE`/`GATEWAY_TIMEOUT`，`retriable=true`（展示重试按钮；聊天保留 `session_id` 与挂起卡片）。
- 规则：`retriable = status === 408 || status === 429 || status === 500 || status === 502 || status === 503 || status === 504 || status === 0`；其余为 `false`。

### 6.2 金额

- 商品目录/购物车/结算/订单等 Java 金额字段以整数分（CNY）传输：`priceCents`、`priceVersion` 配套字段以及 Billing 中带 `_cent`/`Cents` 后缀的字段（如 `balance_cent`、`input_price_cent`、`output_price_cent`、`cost_cent`、`WindowQuotaCent` 等）按整数分处理；Billing `MeView.balance` / `ledger_balance` 字段注释同样为分。
- Billing `Plan.PriceMoney` 字段在 store 注释中定义为月费（元，模拟价）；前端读取套餐价格时按字段语义换算，并在接入时以 `services/billing/store/plan.go` 注释为准。
- 展示统一使用 CNY：`new Intl.NumberFormat('zh-CN', {style: 'currency', currency: 'CNY'}).format(cents / 100)`；业务比较与请求参数保留整数分/版本整数，不经过浮点运算。
- 响应未携带币种字段，前端按 CNY 展示。

### 6.3 时间

- `pending_action.expires_at`：RFC3339 UTC 字符串（例如 `2026-12-16T02:05:00Z`），由服务端 `ExpiresAt.UTC().Format(time.RFC3339)` 生成；前端用 `Date.parse` 得到毫秒时间戳，计算剩余时间并驱动倒计时和过期状态。
- 展示时间使用 `Intl.DateTimeFormat('zh-CN', {dateStyle:'medium', timeStyle:'short'})` 转为本地时区；倒计时显示“剩余 mm:ss”。
- Java 接口时间为 ISO-8601/RFC3339；Go 接口 `created_at`/`updated_at` 为 RFC3339（可能含小数秒）；统一解析为 `Date` 处理。
- 会话 Redis TTL 30 分钟由服务端维护，响应不返回会话过期时间；前端在长时间闲置后通过 403/新会话恢复正常流程。

## 7. 联调检查清单与 curl 示例

### 7.1 检查清单

> 清单用途（2026-12-21）：以下复选框是接入方手工联调核对项；对应的自动化覆盖与实跑结果记录在 [浏览器 E2E 与隔离真实栈验收](../evidence/e2e-acceptance-2026-12-18.md)、[项目收尾验收证据](../evidence/project-closeout-2026-12-20.md) 与 [本地验收缺口补齐证据](../evidence/local-acceptance-gaps-2026-12-21.md)。未勾选表示尚未由接入方逐项手工签收，不作为后端接口缺失的判据。

**鉴权与路由**

- [ ] 无 JWT 访问 `/api/ai/me`、`/api/ai/assistant/chat`、`/api/ai/workspaces` 返回 401；服务账号访问返回 403；响应 `Cache-Control: no-store`。
- [ ] `/api/ai/workspaces/:id/chat`：非成员或 `BILLING_VIEWER` 返回 403；不存在的 workspace 返回 403；Billing 授权不可用时返回 503；`DEVELOPER` 仅获得计费只读工具，`OWNER` 获得读写工具。
- [ ] 客户端伪造 `X-Market-Subject: attacker` 访问 `/api/ai/workspaces*` 时，Billing 收到的 actor 仍为 JWT `sub`。
- [ ] 遗漏或超过 64 KiB 的聊天/工作空间请求体返回预期 400/413。

**聊天与确认**

- [ ] 首次聊天返回新 `session_id`；空 `message`（含纯空白）返回 400。
- [ ] 商城只读问题在浏览器 JWT 响应中返回基于实时目录的回答，`reply` 不含 `[KB-xxx]`，响应不含 `trace`/`telemetry`；管理员聊天响应保留 `trace`、`telemetry` 与资料编号。
- [ ] 加购/售后请求返回 `pending_confirm=true`、`pending_action` 含 `tool/args/preview/expires_at`（UTC RFC3339），响应不含 `ConfirmationToken`/`IdemKey`/`TenantID`。
- [ ] 单卡片非不可逆场景同一 `session_id` 发送 `"确认"` 或 `POST /actions` `decision=confirm` 执行一次成功；再次操作返回无待确认提示且不重复执行。
- [ ] 同一 `session_id` 发送 `"取消"` 清除挂起且无写入；响应 `pending_confirm=false`。
- [ ] 等待超过 `expires_at` 后确认/取消：服务端返回含“过期/没有做任何改动/重新提交”的回复、清除挂起、`pending_action=null`；前端计时器在到期时主动进入 `expired` 页。
- [ ] 预览后修改购物车（另一标签页加购）再确认：返回重新预览指引并清除挂起。
- [ ] 挂起期间请求新的写操作：服务端保留原卡片并追加新卡片（`pending_actions` 长度为 2，旧 `pending_action` 仍指向第一张卡片）；多卡片会话发送自然语言“确认/取消”返回卡片引导且不执行写操作。
- [ ] 计费写预览 `pending_action` 省略 `expires_at`；商城预览包含 `expires_at`。
- [ ] 模拟 Agent 处理 500：浏览器 JWT 响应包含 `error`、`session_id` 与 `pending_*`，不含 `trace`/`telemetry`；管理员/旧门户保留 `telemetry`/`trace`；前端可继续会话。

**目录与 AI 路由**

- [ ] `GET /api/catalog/products` 支持 `q/shopId/category/kind/sort/limit/offset`；返回 `X-Total-Count` 为切片前总数；非法 `limit=101`、负 `offset`、非法 `kind/sort/shopId` 或超长 `category` 返回 400 Java 错误体。
- [ ] 详情返回完整 13 个字段；不存在 ID 返回 404；`productId<=0` 返回 400。
- [ ] `/api/ai/workspaces` 首次 GET 自动创建 PERSONAL 工作空间；POST 创建 ORGANIZATION；成员/密钥/用量操作按角色返回结果或 403/409。
- [ ] `/api/ai/models` 与 `/api/ai/plans` 返回 `{items:[...]}`，前端按字段名映射价格（分）与模型标签。

### 7.2 curl 示例

```bash
export GATEWAY=http://127.0.0.1:18080
export TRADE=http://127.0.0.1:18092
export TOKEN='<Keycloak access token, aud=my-market-api>'

# 当前主体与平台角色
curl -sS -H "Authorization: Bearer $TOKEN" "$GATEWAY/api/ai/me"

# 启动一段无工作空间聊天（记录返回的 session_id）
curl -sS -X POST "$GATEWAY/api/ai/assistant/chat" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"message":"帮我找一盏 300 元以内的桌灯"}'

# 确认上一步预览（复用 session_id）
curl -sS -X POST "$GATEWAY/api/ai/assistant/chat" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"session_id":"sid_5b1d4a7c9e0f2a63","message":"确认"}'

# 取消预览
curl -sS -X POST "$GATEWAY/api/ai/assistant/chat" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"session_id":"sid_5b1d4a7c9e0f2a63","message":"取消"}'

# 工作空间上下文聊天
curl -sS -X POST "$GATEWAY/api/ai/workspaces/7/chat" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"message":"查一下当前余额"}'

# 旧门户入口：租户 API Key + 买家 JWT
curl -sS -X POST "$GATEWAY/portal/chat" \
  -H "Authorization: Bearer sk-<tenant-key>" \
  -H "X-Buyer-Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"message":"查一下我的订单"}'

# 工作空间自助
curl -sS -H "Authorization: Bearer $TOKEN" "$GATEWAY/api/ai/workspaces"
curl -sS -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name":"研发空间"}' "$GATEWAY/api/ai/workspaces"
curl -sS -H "Authorization: Bearer $TOKEN" "$GATEWAY/api/ai/workspaces/7/access"

# 模型与套餐目录
curl -sS -H "Authorization: Bearer $TOKEN" "$GATEWAY/api/ai/models?vendor=deepseek"
curl -sS -H "Authorization: Bearer $TOKEN" "$GATEWAY/api/ai/plans"

# 商品目录列表（-i 查看 X-Total-Count）与详情
curl -sSi -H "Authorization: Bearer $TOKEN" \
  "$TRADE/api/catalog/products?q=%E6%A1%8C%E7%81%AF&kind=NONE&sort=price_asc&limit=20&offset=0"
curl -sS -H "Authorization: Bearer $TOKEN" "$TRADE/api/catalog/products/5003"

# 参数错误示例：返回 Java 400 错误体
curl -sS -H "Authorization: Bearer $TOKEN" "$TRADE/api/catalog/products?limit=101"
```

真实联调需启动 Compose 栈（Keycloak、MySQL、Redis、Billing、Trade、Agent）并配置 LLM；Compose 默认启用平台知识库与商城工具（`AGENT_KNOWLEDGE_ENABLED=1`、`COMMERCE_TRADE_URL=http://trade-service:8080`）。本地 E2E 命令与环境变量模板见[全链路联调矩阵](../evidence/full-chain-integration-matrix-2026-12-16.md)。

## 8. 其余前端闭环接口

### 8.1 媒体上传与读取

| 方法与路径 | 请求 | 响应 | 权限与规则 |
|---|---|---|---|
| `POST /api/media` | `multipart/form-data`，字段 `file` | `201 {"id": uuid, "url": "/api/media/<uuid>", "contentType": string, "sizeBytes": number}` | 需已登录 JWT；仅接受 PNG／JPEG／WebP／GIF，单文件不超过 2 MiB，校验图片魔数；超限返回 413 `PAYLOAD_TOO_LARGE` |
| `GET /api/media/{id}` | 路径 ID | 图片二进制与 `Content-Type`、`Cache-Control: public, max-age=31536000` | 公开读取；ID 为随机 UUID |

客户站头像、商品图片、评价图片、售后凭证与运营站商品编辑均通过 `uploadMedia` 上传后保存返回的站内 URL；同源 Vite 与 nginx 将 `/api/media` 与 `/api/media/{id}` 代理到 Commerce Edge，nginx 媒体请求体上限设为 4 MiB，由 Edge 返回 2 MiB 以上的 413 `PAYLOAD_TOO_LARGE`。

媒体元数据保存在 `media_object` 表；字节默认存 MySQL（`MARKET_MEDIA_STORAGE=jdbc`），配置 `MARKET_MEDIA_STORAGE=s3` 后由 `S3MediaBlobStore` 以 path-style + AWS SigV4 写入 MinIO/S3，元数据仍通过 `media_object` 与历史内联 `MEDIUMBLOB` 行兼容读取。S3 配置项为 `MARKET_MEDIA_S3_ENDPOINT`、`MARKET_MEDIA_S3_BUCKET`、`MARKET_MEDIA_S3_REGION`、`MARKET_MEDIA_S3_PREFIX`、`MARKET_MEDIA_S3_TIMEOUT_SECONDS`，凭据由 `MARKET_MEDIA_S3_ACCESS_KEY`／`MARKET_MEDIA_S3_SECRET_KEY`（K8s `media-s3-credentials` Secret）注入；对外 `/api/media/<id>` 契约保持不变，CDN 可部署在该同源路径前。

### 8.2 消息 WebSocket 票据

| 方法与路径 | 请求 | 响应 | 规则 |
|---|---|---|---|
| `POST /api/messaging/socket-ticket` | `{}` | `{"ticket": string, "expiresAt": RFC3339}` | 需 JWT；票据 60 秒内有效、仅可使用一次 |
| `GET /api/messaging/socket?ticket=<票据>`（WebSocket Upgrade） | 查询参数 `ticket` | 服务端推送 `{"conversationId": number, "sequence": number, "sender": string, "body": string}` | 握手消费票据并把连接绑定到已验证主体；原始 `subjectId` 查询参数被拒绝 |

前端 `openMessagingSocket` 先调用票据接口，再用 `ws://` 或 `wss://` 连接同源 `/api/messaging/socket`；消息持久化历史仍是权威数据源，断线重连后重新读取会话消息。票据以 SHA-256 摘要存于共享 MySQL 表 `messaging_socket_ticket`，任一 Edge 副本在同一行锁事务内原子消费一次。消息提交后 Edge 将每个参与主体的实时事件写入共享表 `messaging_realtime_event`，各副本以 `market.messaging.realtime-poll-ms`（默认 250ms）轮询并推送给本副本在线连接；客户站与运营站消息页同时每 5 秒轮询会话列表与当前会话消息作为兜底，仅在序列推进时更新已读游标。

### 8.3 订单物流轨迹

| 方法与路径 | 响应 | 权限与规则 |
|---|---|---|
| `GET /api/orders/{orderId}/tracking` | `{"orderId", "orderStatus", "orderCreatedAt", "lines": [LineTracking]}`；每行含 `lineId, productId, shopId, productName, quantity, fulfilmentState, trackingRef, events`，事件含 `stage, occurredAt, detail` | 仅订单所属买家可读；未知订单 404，非本人订单 403；事件阶段包含 `ORDER_CREATED`、`PAYMENT_PENDING/SUCCEEDED/FAILED`、`FULFILLMENT_READY/EXECUTING/UNKNOWN/FAILED/CANCELLED`、`SHIPMENT_DISPATCHED`、`DELIVERY_CONFIRMED` |

客户站路由 `/orders/:orderId/track` 展示每条订单行的履约状态、运单号与时间线；订单详情页提供入口。

### 8.4 评价图片与售后凭证

| 接口 | 请求/响应字段 | 规则 |
|---|---|---|
| `POST /api/orders/{orderId}/lines/{lineId}/reviews` | 请求增加可选 `images: string[]`；`ReviewView` 返回 `images` | 每条评价最多 8 个 `http(s)` 或 `/...` 站内 URL，单个不超过 512 字符；列表、店铺公开评价、商家队列与平台审核队列同步返回 `images` |
| `POST /api/orders/lines/{lineId}/after-sales` | 请求增加可选 `evidenceRefs: string[]`；买家历史 `GET /api/me/after-sales*`、商家历史 `GET /api/shops/{shopId}/after-sales*` 与平台队列 `GET /api/after-sales/queue` 条目返回 `evidenceRefs` | 每个申请最多 8 个 URL，规则与评价图片一致；SQL 迁移为 `review.images_json` 与 `after_sale_request.evidence_refs_json` |

### 8.5 商家草稿商品更新

`PUT /api/products/{productId}` 由商家成员提交，请求体包含 `expectedVersion`、`name`、`spec`、`category`、`aiProduct`、`entitlementPlanRef`、`entitlementKind`、`images`、`attributes`；仅允许更新 `DRAFT` 状态的商品，成功后版本号加 1 并返回最新 `ProductView`。非店铺成员返回 403，版本过期或非草稿状态返回 409。运营站商品管理页提供编辑表单、买家侧预览、图片上传、品类维护与属性键值维护；价格变更通过 `POST /api/products/prices` 发布。

### 8.5.1 商品品类与多品类运营视图

- Commerce Core 迁移 `V16__product_category.sql` 为 `product` 增加 `category VARCHAR(32) NOT NULL DEFAULT '精选'` 与 `(category, status)` 索引。
- `POST /api/products` 与 `PUT /api/products/{productId}` 接收可选 `category`（去除首尾空白，空值默认 `精选`，最多 32 字符）；商品响应返回 `category`。
- `GET /api/products/operations?category=&status=&q=` 仅允许 `platform-operator`／`admin`：返回 `categories`（每品类 `total`、`published`、`pendingReview`、`draft`、`delisted`）、按品类／状态／关键词过滤后的 `products` 与 `total`。
- 客户站首页支持 `category` 查询过滤与商品品类展示；运营站商品页展示品类汇总切换、状态／关键词筛选和商品列表，商家商品页支持创建、编辑与预览品类。

### 8.6 秒杀运营活动创建代理

运营站以同源路径 `/api/seckill/admin/**` 调用秒杀运营接口，Vite 与 nginx 将其重写为 mall-bff 的 `/api/v1/admin/seckill/**`。`POST /api/seckill/admin/activities` 请求体字段为 `goods_id`、`expected_sale_mode_version`、`seckill_price_cent`、`quantity`、`start_at_ms`、`end_at_ms`；mall-bff 要求 Keycloak JWT 具备 `platform-operator` 或 `admin` 角色并拒绝服务身份。运营站秒杀页支持活动创建、活动列表与毒消息查询。同源 nginx 代理保留浏览器 Host，mall-bff 的 JWT 管理路径校验浏览器 `Origin` 主机与访问 `Host` 一致，脚本请求可省略 `Origin`，跨源 `Origin` 返回 403。

### 8.7 工作空间购买结算联动

工作空间账单区按 `can_view_billing` 展示余额与订阅状态，按 `can_manage_billing` 展示兑换码输入与取消续费按钮，并加载 `CREDIT`／`SUBSCRIPTION` 类型商品。点击“购买并结算”会把商品加入购物车并跳转 `/checkout?workspaceId=<id>`；结算页读取该查询参数并预选对应受益工作空间。

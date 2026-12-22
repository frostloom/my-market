# AI 客服 A2A 主从 Agent 架构规格

> 状态：方案讨论已确认，知识子 Agent、商城读写子 Agent、计费读写子 Agent 与主 Agent 通用确认/动作生命周期已落地，灰度验收按第 9 节推进。
> 相关文档：[AI 客服服务规格](ai-customer-service.md)、[前端接入契约](frontend-backend-integration-contract.md)、[身份与工作空间模型](identity-workspace-model.md)。

## 1. 目标与边界

本架构把 AI 客服拆成**主 Agent 编排层**与**领域子 Agent 执行层**，通过 A2A 风格协议解耦。目标是新增领域能力时只新增或更新子 Agent 与其 Agent Card，主 Agent 不改领域代码、领域提示词和确认逻辑。

- **主 Agent**：统一处理用户会话、身份、JEV 安全前置、任务拆解、子 Agent 选择、结果校验、确认卡片与状态栏、降级、最终回复和归档。
- **子 Agent**：负责领域提示词、领域 LLM 与工具循环、任务执行、确认令牌与动作状态、补偿和 checkpoint，返回结构化结果。
- **调用方向**：只允许主 Agent 调用子 Agent，子 Agent 之间不互相调用，调用深度固定为 1。
- **对外契约**：保持 `/api/ai/*/chat`、SSE `meta/delta/done`、执行历史、消息归档和既有确认字段兼容；通过 feature flag 灰度切换。
- **非目标（v1）**：不提供公开动态 Agent 发现，不接入外部第三方 A2A Agent，不做子 Agent 之间的自由对话。

## 2. 组件与部署

```
Gateway
  └─ 现有 /api/ai/*、/portal/*、/admin/*
       │
       ▼
主 Agent（services/agent，独立部署）
  ├─ 会话、身份、JEV、SSE、长期消息归档
  ├─ Agent Card 注册表与 A2A Client
  ├─ 任务拆解、子 Agent 调度、结果校验、降级
  └─ 确认卡片、状态栏、管理审计
       │ internal A2A (HTTP JSON-RPC + signed caller context)
       ▼
子 Agent 进程（初期一个进程挂多个 Agent Card）
  ├─ /a2a/knowledge     知识子 Agent
  ├─ /a2a/commerce      商城子 Agent（只读 + 写操作）
  └─ /a2a/billing       计费子 Agent（只读 + 写操作）
```

初期在一个 `subagents` 进程中按路径挂载多个 Agent Card，每个领域保持独立包、Card 和任务生命周期。后续需要独立扩容或发布时，将对应模块拆为独立进程，保持 Card 地址与调用契约不变。

### 2.1 发现与注册

- 主 Agent 通过受信任环境配置 `AGENT_SUBAGENTS` 获取子 Agent 基础 URL 白名单（逗号分隔，如 `http://subagents:9106/a2a/knowledge,http://subagents:9106/a2a/commerce,http://subagents:9106/a2a/billing`）。
- 主 Agent 启动时拉取每个子 Agent 的 `GET <base>/.well-known/agent-card.json`，校验协议版本、ID、skills、输入/输出 Schema 后缓存；定时刷新，刷新失败保留上一次有效 Card 并记录错误。
- 子 Agent 不接受公网访问；A2A 入口必须携带共享服务凭据 `X-Control-Token` 与签名的调用者上下文。

## 3. 职责边界

### 3.1 主 Agent

1. 执行 JEV 前置安全判定；拦截高风险请求，非必要交互不进入子 Agent。
2. 判断本轮动作：直接回答、向用户澄清、拆解并调用一个或多个子 Agent。
3. 直接回答仅限问候、能力介绍、礼貌回应、简单澄清、对子 Agent 结果的复述或引导；平台规则、流程、价格、库存、订单、售后、余额、套餐、账单等事实由对应领域子 Agent 提供。主 Agent 不确定时优先澄清或调用知识子 Agent。
4. 把用户请求拆解为结构化任务：只向子 Agent 传任务目标、任务所需字段和约束，不传原始用户消息、不传全量对话历史。子 Agent 看不到主 Agent 的会话上下文。
5. 汇总子 Agent 结果：先做确定性 Schema/状态/权限校验；单结果且通过时可直接使用或轻度整理 `answer_text`，多结果、开放问答摘要或冲突时由主 Agent LLM 综合。
6. 持有 `session_id`、Redis 热会话、SSE、`pending_actions`、长期消息归档 `agent_messages` 和最终浏览器可见性过滤；浏览器端移除引用、trace、telemetry 和内部标识。
7. 处理失败、超时、重试、降级与用户提示；记录主 Agent 审计和子任务关联。

### 3.2 子 Agent

1. 在 Agent Card 中声明技能、输入/输出 JSON Schema、展示名、运行标签、推理需求和动作确认/取消策略。
2. 自带领域提示词、LLM 配置和领域工具循环；确定性 skill 可直接执行。
3. 返回统一任务信封：`status/state`、结构化 `artifact`、可选 `answer_text`、`usage`、内部 `trace` 摘要。
4. 写操作先返回 `requires_confirmation` 产物，不直接执行；确认令牌、动作状态、一次性消费、过期、主体/命令/版本绑定由子 Agent 负责，可通过共享 Redis/MySQL 支持多副本与重启恢复。
5. 可暂停/可取消动作由子 Agent 保存执行台账、幂等键、步骤 checkpoint、补偿状态；不可逆动作明确声明 `irreversible`，由主 Agent 执行二次确认流程。
6. 记录自身任务与动作生命周期事件供管理端审计。

## 4. A2A 协议（v1 内部核心子集）

字段与 A2A 的 Agent Card、Task、Message、Artifact、任务状态概念对齐，v1 实现内部需要的核心子集。

### 4.1 Agent Card

路径：`GET /a2a/<agent_id>/.well-known/agent-card.json`

核心字段：

- `protocol_version`、`id`、`name`、`description`、`version`、`url`
- `capabilities`：`streaming` 等
- `skills[]`：`id`、`name`、`description`、`display_name`、`running_label`、`input_schema`、`output_schema`、`needs_reasoning`、`cancel_policy`、`confirmation_level`、`replaces_local_tool`（声明替代的本地工具名，主 Agent 按名称通用替换）

`display_name` / `running_label` 用于用户端状态栏粗粒度展示；内部 `agent_id`、工具名、参数和 trace 仅进入管理端审计。

### 4.2 RPC 方法

入口：`POST /a2a/<agent_id>`，JSON-RPC 2.0：

- `message/send`：参数包含 `skill` 与结构化输入 `message.parts`，创建任务返回 Task；简单只读任务可同步返回 `completed`，复杂任务返回可寻址 `submitted`/`working`。
- `tasks/get`：按 `task_id` 查询任务状态、artifact 与错误；按调用者会话/工作空间校验归属。
- `tasks/cancel`：按 `task_id` 请求取消，返回取消后任务状态。

任务状态：`submitted`、`working`、`input-required`、`completed`、`canceled`、`failed`、`rejected`。

### 4.3 身份与内部认证

- 主 Agent 完成用户 JWT/API Key 验证后生成短期签名 `CallerContext`：`session_id`、`subject_id`、`workspace_id`、`source`、`roles`、`trace_id`、签发/过期时间。签名密钥来自 `AGENT_A2A_SECRET`，未配置时由 `CONTROL_PLANE_TOKEN` 派生；请求头携带上下文与签名。
- 内部请求同时携带 `X-Control-Token`；子 Agent 校验两项并拒绝缺失/过期/篡改请求。
- 子 Agent 不信任任务 body 中的身份字段。商城子 Agent 调 Trade 所需的买家 bearer 只通过内部请求头 `X-Buyer-Authorization` 透传，不进入任务正文、任务元数据、产物或日志；主 Agent 仅在已解析出买家身份且调用替代商城读工具的 skill 时附加该请求头，无买家身份时隐藏商城远程工具。计费子 Agent 使用控制面凭证与已验证 tenant/subject。

## 5. 编排与结果契约

- 主 Agent 为每个子 Agent skill 生成远程调度工具（名称由 `subagent__<agent>__<skill>` 派生），LLM 根据技能描述和输入 Schema 调用；没有远程工具调用时主 Agent 直接回答或追问。
- 主 Agent 从请求身份构造 `CallerContext`，把 LLM 生成的结构化参数作为任务输入，经 A2A 调用并等待/轮询任务状态。
- 统一结果信封：`state`、`artifacts`（名称为 skill 输出类型，`data` 为符合输出 Schema 的 JSON）、可选 `status_message`、`error`。主 Agent 校验状态、Schema 和敏感输出后组装最终回复。
- 子 Agent 返回 `input-required` 时主 Agent 向用户澄清，用户补充后主 Agent 提取结构化字段再次调用，不传原始对话。

## 6. 确认、暂停、取消与恢复

- **卡片点击授权**：写操作只接受前端结构化决策请求（`action_id` + `decision`：`confirm`/`cancel`/`pause`/`resume`），新路径不接受自然语言“确认”作为授权；旧单 Agent 路径仅在灰度兼容期保留。
- **多待确认卡片**：响应新增 `pending_actions` 数组，每项包含 `pending_id`、`subagent`、`action_id`、`preview`、`expires_at`、`status`、`cancel_policy`、`confirmation_level` 等；旧 `pending_action` 镜像当前激活卡片。主 Agent 只保存不透明引用与展示信息，按 `action_id` 原样路由回原子 Agent，不解析领域参数。
- **一次确认一个动作**：确认请求绑定单个明确 `action_id`；批量确认由前端顺序发送。存在多个待确认项时自然语言“确认”不执行写操作。
- **不可逆动作**：卡片保持「确认」「取消」两个按钮；点击确认先显示二次警告弹窗，最终确认携带 `acknowledged_irreversible`/`confirmation_level`，子 Agent 执行层强制校验缺失拒绝。
- **可暂停/可取消动作**：确认后进入执行态；按状态机 `pending_confirmation` → `executing` → `succeeded`/`failed`，支持 `paused` → `executing`、`cancelling` → `cancelled`、`compensating` → `compensated`/`compensation_failed`。子 Agent 在步骤边界检查取消点并保存 checkpoint；已过不可逆步骤返回 `cancel_rejected/too_late`，不伪装取消成功。
- **补偿与断点续跑**：子 Agent 保存动作台账（`action_id`、`task_id`、状态、步骤 checkpoint、幂等键、外部结果摘要、补偿状态、尝试次数）；重跑跳过已完成步骤，写操作由用户点击「继续/重试」触发，读操作可自动重试；服务重启后主 Agent 按 `action_id` 查询恢复状态，不自动重复执行写操作。
- **用户端状态栏**：输入框上方展示当前运行任务与粗粒度状态（排队/执行中/等待确认/已暂停/完成/失败），只显示 `display_name`/`running_label` 与用户可见状态；可暂停/可取消任务提供对应入口，不可逆任务提交后只展示进度。SSE 增加可选 `task` 事件，并提供会话任务快照接口供刷新/重连；旧客户端忽略未知事件。

## 7. 失败处理与降级

- 子 Agent 不可达/超时：只读任务可重试一次，写操作不重试；主 Agent 返回明确暂不可用提示，不编造结果。
- 输出 Schema 校验失败：不展示原始内容；可重试一次，仍失败转错误/回退。
- 只读 skill 在传输失败、任务失败或输出 Schema 校验失败时自动重试一次；写 skill 保持单次调用，不自动重试。
- `input-required`：主 Agent 向用户澄清后重调。
- `rejected`：说明拒绝原因，不自动绕路执行。
- 并行只读任务允许部分成功：保留成功结果并说明未完成部分；全部失败统一报错。
- 灰度期通过 feature flag 可回退旧单 Agent 路径；正式多 Agent 路径不静默切换工具或伪造成功。

## 8. 管理端审计

所有主/子 Agent 生命周期事件写入统一审计，至少包括：

- 任务创建、子 Agent 调度、任务状态迁移、任务完成/失败/拒绝/取消
- 卡片创建、确认点击、二次确认提交、取消/暂停/恢复请求
- checkpoint 保存、重试/续跑、补偿开始/成功/失败
- 操作者主体、`session_id`、`action_id`、`task_id`、`agent_id`、`skill`、工作空间、时间、错误原因

管理端提供只读审计时间线接口 `/admin/agent-events`（支持 `session_id`、`task_id`、`action_id`、`agent_id`、`event_type`、`before_id`、`limit` 过滤与游标翻页），并与现有执行历史、消息归档按会话/任务关联。管理员通过受内部令牌保护的 `/admin/actions`（或 `/api/ai/admin/actions`）对动作执行人工干预：`terminate` 终止待确认/已暂停/可重试失败动作，`retry` 对可重试失败动作重新发起一次执行，`compensate` 对当前单步无副作用动作返回 409 并记录 `action.admin_compensate_rejected`。子 Agent 对签名 `CallerContext` 中 `source=agent_admin` 且含 `admin` 角色的调用放行管理员动作归属校验，同时继续校验工作区与会话一致。

## 9. 迁移与灰度

1. **知识子 Agent 垂直切片**：共享 A2A 协议、任务/审计持久化、知识子 Agent、主 Agent 直答/知识路由、feature flag。
2. **商城只读子 Agent**：商品检索/比较、订单/优惠券/售后读取。
3. **通用确认与动作生命周期**：`pending_actions`、卡片决策接口、二次确认、暂停/取消、补偿、checkpoint、状态栏 `task` 事件与快照接口、商城写操作迁移。
4. **计费子 Agent**：余额、账单、套餐、订阅、退款与计费写操作迁移（已落地，见第 14 节）。
5. **灰度验收**：对比新旧路径的任务成功率、领域/工具调用正确率、澄清率、P95 延迟、token 成本、确认安全回归、补偿/断点续跑成功率、引用/诊断泄漏率；通过 feature flag 控制流量与回滚。

## 10. 首个切片落地状态（知识子 Agent）

已交付范围：

- `pkg/a2a`：Agent Card、签名 `CallerContext`、JSON-RPC 2.0 客户端/服务端、Task 生命周期与 JSON Schema 校验。
- Billing `agent_tasks`、`agent_action_events` 持久化（GORM 模型 + AutoMigrate + `services/billing/scripts/schema.sql`；subagents 启动时也会迁移这两张任务表），管理端 `GET /admin/agent-events`（Gateway 代理，`X-Admin-Token` 保护）。
- `services/agent/cmd/subagents`：`:9106` 承载 `/a2a/knowledge` 与 `/healthz`，使用内置 `/knowledge/platform` 语料与现有 `agent.NewLLMClient` 生成回答；`services/agent/subagents/knowledge` 提供 Agent Card 与 `knowledge.answer` skill。
- 主 Agent：`AGENT_A2A_ENABLED=1` 时注册子 Agent Card，生成 `subagent__knowledge__knowledge_answer` 远程工具并替换本地 `search_platform_knowledge`；浏览器端继续剥离引用/`trace`/`telemetry`，管理员端保留；子 Agent 不可达或输出不合法时返回固定暂不可用提示。
- Compose：`subagents` 服务（profile `ai`，镜像 `my-market/agent-subagents:local`，端口 `127.0.0.1:9106:9106` 仅本机访问）；agent 注入 `AGENT_A2A_ENABLED`、`AGENT_SUBAGENTS`、`AGENT_SUBAGENTS_REFRESH_INTERVAL`、`AGENT_A2A_SECRET`，默认 `AGENT_A2A_ENABLED=0`。
- 部署升级：`agent_audit_log.tool` 扩为 `VARCHAR(64)`，`agent_tasks` 新增 `context_id`、`source`；新库由 billing 全量 AutoMigrate 或 subagents 启动时任务表 AutoMigrate 更新，旧库执行 `ALTER TABLE agent_audit_log MODIFY tool VARCHAR(64) NOT NULL;` 和 `ALTER TABLE agent_tasks ADD COLUMN context_id VARCHAR(64) NOT NULL DEFAULT '', ADD COLUMN source VARCHAR(32) NOT NULL DEFAULT '';`。

验证命令：

```bash
# 单测与静态检查
go test ./pkg/a2a ./services/agent/... ./services/billing/store ./services/billing/admin ./services/gateway/internal/handler -count=1
go vet ./pkg/a2a ./services/agent/... ./services/billing/... ./services/gateway/...
go vet -tags 'e2e_agent_commerce,e2e_commerce,e2e_analytics' ./tests/e2e/
git diff --check

# 真实链路契约（需重建本地栈、AGENT_A2A_ENABLED=1 与买家/管理员凭据；缺 env 时测试跳过）
MARKET_E2E_GATEWAY_URL=http://127.0.0.1:18080 \
MARKET_E2E_BUYER_TOKEN="$TOKEN" \
MARKET_E2E_ADMIN_TOKEN="$ADMIN_TOKEN" \
go test -tags e2e_agent_commerce ./tests/e2e -run '^TestAgentKnowledgeSubagentContract$' -count=1 -v
```

后续阶段按第 9 节推进灰度验收；商城写 skill 已在第 12、13 节迁移到 `/a2a/commerce`，计费读写 skill 已在第 14 节迁移到 `/a2a/billing`。

## 11. 第二阶段落地状态（商城只读子 Agent）

已交付范围：

- `services/agent/subagents/commerce`：Agent Card `commerce` 与五个只读 skill：
  - `commerce.search_products`（替代 `search_products`）
  - `commerce.compare_products`（替代 `compare_products`）
  - `commerce.get_order`（替代 `get_order`）
  - `commerce.get_after_sale`（替代 `get_after_sale`）
  - `commerce.get_coupons`（替代 `get_coupons`）
- 子 Agent 为确定性直连 Trade HTTP 读接口（复用 `HTTPCommerceReader`/`CommerceTools`），不额外调用 LLM；每个 skill 输入严格拒绝未知字段、原始对话字段与尾随 JSON，输出为带 `summary` 与结构化字段的 JSON Artifact，并由 A2A 服务的 OutputSchema 校验。`commerce.search_products` 与主 Agent `search_products` 支持 `query`、`shop_id`、`category`、`kind`、`sort`、`limit`、`offset` 筛选，返回商品品类字段。
- 主 Agent 按 `replaces_local_tool` 通用替换五个本地商城读工具；`add_to_cart`、`request_after_sale` 写操作与确认令牌在第三阶段收尾时迁移到 `/a2a/commerce`（见第 13 节）。没有买家身份时商城远程工具不暴露，直接调用会被拒绝并记失败审计。
- 买家 bearer 通过内部请求头 `X-Buyer-Authorization` 从主 Agent 传入商城子 Agent，再用于 Trade 请求；不写入任务输入、任务库事件或 Agent 产物。
- `pkg/a2a` 增加请求级 `WithBuyerToken`/`BuyerTokenFromContext` 与 `HeaderBuyerAuthorization`；客户端只在该上下文存在时附加请求头并拒绝跟随重定向，服务端校验 `Bearer ` 格式后注入 handler context。商城子 Agent 把可安全展示的领域/校验错误标记为 `user_facing` 失败状态，由主 Agent 作为工具错误结果回传给模型。
- `subagents` 进程挂载 `/a2a/commerce`；Compose 默认 `AGENT_SUBAGENTS` 同时包含知识子 Agent 与商城只读子 Agent，`subagents` 注入 `COMMERCE_TRADE_URL` 与 `SUBAGENTS_COMMERCE_PUBLIC_URL`（`COMMERCE_TRADE_URL` 显式置空时不挂载商城子 Agent，同时从 `AGENT_SUBAGENTS` 去掉商城 URL）。
- `AGENT_A2A_ENABLED=0` 仍保持原单 Agent 与本地商城读工具路径。

验证命令：

```bash
go test ./pkg/a2a ./services/agent/subagents/commerce ./services/agent/cmd/subagents ./services/agent/agent ./deploy/compose -count=1
go vet ./pkg/a2a ./services/agent/... ./deploy/compose
```

已知边界：商城写操作已由 `/a2a/commerce` 托管（见第 13 节）；计费读写 skill 已由 `/a2a/billing` 托管（见第 14 节）；灰度对比按第 9 节后续阶段推进。

## 12. 第三阶段落地状态（通用确认与动作生命周期）

已交付范围：

- **多待确认卡片**：会话保存 `pending_actions`；响应新增 `pending_actions`（`pending_id`、`action_id`、`task_id`、`subagent`、`tool`、`args`、`preview`、`status`、`cancel_policy`、`confirmation_level`、`irreversible`、`display_name`、`running_label`、`expires_at`）与旧版 `pending_action` 镜像；内部 `IdemKey`、`CommerceToken`、`TenantID` 保留在服务端。新写预览追加卡片，不替换已有卡片。
- **结构化卡片决策接口**：Agent `POST /actions`（网关 `/api/ai/assistant/actions`、`/api/ai/workspaces/:id/actions`、`/admin/actions`、`/api/ai/admin/actions`），请求包含 `session_id`、`action_id`、`decision`（`confirm`/`cancel`/`pause`/`resume`）、`acknowledged_irreversible`、`confirmation_level`。接口按会话租户归属与 `action_id` 校验，单次只执行一个动作，重复确认返回 404 且不重复执行。
- **二次确认**：`refund_recharge` 声明为不可逆动作（`confirmation_level=2`、`irreversible=true`）；结构化确认缺少 `acknowledged_irreversible=true` 或 `confirmation_level < 2` 返回 400 并记录拒绝事件；`/chat` 自然语言“确认”对该动作返回卡片二次确认指引，不执行退款。
- **暂停/恢复/取消与状态机**：卡片状态覆盖 `pending_confirmation`、`paused`、`executing`、`succeeded`、`failed`、`cancelled`、`expired`；`pause` 将待确认卡片置为暂停，`resume` 恢复待确认或重试可重试的失败动作；取消在确认前生效，不触发领域写入。执行中断的 `executing` 动作在下次加载时转为可重试失败状态，等待用户显式恢复，不自动重复写操作。
- **checkpoint 与动作台账**：每次状态迁移记录 `checkpoint`、`attempts`、`compensation_status` 并写入 `agent_tasks`；单步写工具由上游原子失败恢复，标记 `not_applicable`，多步写工具 `batch_add_to_cart` 逐项保存步骤检查点并记录实际补偿状态。`agent_action_events` 记录 `card.created`、`card.confirmed`、`card.secondary_confirmed`、`action.secondary_confirmation_rejected`、`card.paused`、`card.resumed`、`card.cancelled`、`card.expired`、`action.executing`、`action.step_checkpoint`、`action.compensating`、`action.compensated`、`action.compensation_failed`、`action.succeeded`、`action.failed`、`action.retry_requested`、`action.recovered`。管理端继续通过 `GET /admin/agent-events` 按 `session_id`/`task_id`/`action_id`/`event_type` 查询。
- **状态栏 `task` SSE 事件与快照接口**：流式 `/chat` 在卡片创建与状态变化时发送 `event: task`，数据包含 `session_id` 与任务快照（`display_name`、`running_label`、`state`、`visible_state` 等）；Agent `GET /tasks?session_id=...`（网关 `/api/ai/assistant/tasks`、`/api/ai/workspaces/:id/tasks`、`/admin/tasks`、`/api/ai/admin/tasks`）返回 `tasks`、`pending_actions` 与旧版 pending 字段，供刷新/重连恢复。
- **商城写操作**：`add_to_cart`、`batch_add_to_cart`、`request_after_sale` 通过通用待确认卡片、`/actions` 决策、暂停/取消、任务快照与审计事件运行。`AGENT_A2A_ENABLED=1` 时写 skill 由 `/a2a/commerce` 托管，确认令牌与动作状态留在子 Agent；`0` 时保持主 Agent 本地直连 Trade 路径。

边界：单步写工具在确认执行时同步完成；多步工具 `batch_add_to_cart` 按步骤执行并保存检查点，失败时逆序补偿已变更步骤，主 Agent 与子 Agent 共享 `compensation_status` 结果。暂停在确认前卡片上生效；管理员 `terminate`/`retry` 已接入；计费子 Agent 已接入，见第 14 节。


## 13. 商城写 skill 子 Agent 迁移（第三阶段收尾）

已交付范围：

- **写 skill 与卡片协议**：`/a2a/commerce` 新增 `commerce.add_to_cart`（替代 `add_to_cart`）与 `commerce.request_after_sale`（替代 `request_after_sale`），声明 `cancel_policy=cancel_before_execute`、`confirmation_level=1`。两个 skill 输入按严格 Schema 校验未知字段与原始对话字段；预览写入 Trade 前校验商品/库存/购物车版本或订单行参数，返回 `input-required` 任务和 `commerce_confirmation` 产物（`summary`、`action_id`、`status`、`expires_at`、`cancel_policy`、`confirmation_level`、`irreversible`、`args`）。确认令牌不进入产物、任务输入或事件。
- **A2A 动作决策**：`pkg/a2a` 增加 `actions/decide` JSON-RPC 方法、`ActionDecisionRequest`/`ActionDecisionResult` 与客户端 `Client.DecideAction`；服务端通过 `SetActionHandler` 挂载动作处理器。主 Agent 按 `action_id` 原样把 `confirm`/`cancel`/`pause`/`resume` 路由到动作所属子 Agent，请求携带签名 `CallerContext` 与买家 `X-Buyer-Authorization`，不向子 Agent 重放领域参数或确认令牌。
- **子 Agent 动作所有权**：子 Agent 用 `ActionStore`（生产 Redis、测试内存）保存按主体/会话/工作空间绑定的 `ActionRecord`、一次性确认令牌、预览参数、到期时间、状态与重试结果；用共享 `AGENT_CONFIRMATION_SECRET`（缺省由 `CONTROL_PLANE_TOKEN` 派生）签名确认令牌，用共享 Redis 消费 nonce，并对同一 `action_id` 加决策锁。状态覆盖 `pending_confirmation`、`paused`、`executing`、`succeeded`、`failed`、`cancelled`、`expired`；确认成功后重复确认返回已记录结果且不重复写 Trade；可重试失败通过 `resume` 显式重试；过期动作拒绝执行。动作决策与状态迁移同时写入子 Agent 审计事件（`subagents` 进程适配到 `agent_action_events`）。
- **主 Agent 接入**：`AGENT_A2A_ENABLED=1` 且配置 `/a2a/commerce` 时，主 Agent 用远程写 skill 替换本地 `add_to_cart`、`request_after_sale`；收到确认产物后在 `pending_actions` 保存不透明 `action_id`、`remote_agent`/`remote_skill`、预览与展示参数，`CommerceToken` 为空。`POST /actions` 与自然语言兼容取消/确认、JEV 写守门、任务快照、SSE `task` 事件、历史归档与错误码映射继续由主 Agent 统一处理；缺失买家身份或子 Agent 不可达时返回明确错误，不伪造执行结果。
- **回退路径**：`AGENT_A2A_ENABLED=0` 保持主 Agent 本地写预览、确认令牌与 Trade 直连；两条路径共用 `PreviewCommerceWrite`/`ConfirmCommerceWrite` 的领域校验与 Trade 调用，避免预览文案和校验口径分叉。
- **多步写与首个补偿钩子**：新增 `batch_add_to_cart`（`/a2a/commerce` 的 `commerce.batch_add_to_cart`），一次预览 1–5 件不同商品；预览读取当前购物车版本与原有数量并绑定确认令牌，每项生成唯一 `operationId`。确认执行时逐项写入购物车并在每次状态迁移调用 checkpoint，子 Agent 将步骤状态（`pending`、`applied`、`compensating`、`compensated`、`compensation_failed`、`failed`）与 `compensation_status` 持久化到 `ActionRecord.Steps` 和 `CompensationStatus`，同时记录 `action.step_checkpoint`、`action.compensating`、`action.compensated`/`action.compensation_failed` 事件。任一加入失败或 checkpoint 失败时，按逆序对已变更项调用 `PATCH /api/cart/lines/{skuId}` 恢复原数量（原数量为 0 时删除商品行），返回 `ErrBatchCompensated`（已恢复）或 `ErrCompensationFailed`（恢复未确认），两者均视为终态失败而非可自动重试。`ActionDecisionResult.CompensationStatus` 回传主 Agent，任务快照展示 `compensation_status`；主 Agent 本地路径与子 Agent 路径共用同一预览、确认与补偿实现。

真实链路契约：`tests/e2e/agent_commerce_tools_test.go` 的 `TestAgentCommerceWriteSubagentContract` 覆盖聊天预览、`POST /api/ai/assistant/actions` 结构化确认、子 Agent 执行 Trade 写入及管理端 `task.completed`/`action.succeeded` 时间线断言；`services/agent/agent/commerce_batch_test.go` 与 `services/agent/subagents/commerce/batch_actions_test.go` 覆盖多步检查点、失败逆序补偿、补偿失败与动作台账持久化。

验证命令：

```bash
go test ./pkg/a2a ./services/agent/... ./deploy/compose -count=1
go vet ./pkg/a2a ./services/agent/... ./deploy/compose
go vet -tags 'e2e_agent_commerce,e2e_commerce,e2e_analytics' ./tests/e2e/
```

边界：单步写工具以原子单步执行，`batch_add_to_cart` 已接入步骤检查点与逆序补偿；管理员可终止待确认/可重试失败动作并重试失败动作；灰度验收在后续阶段接入。计费子 Agent 已接入，见第 14 节。


## 14. 计费子 Agent 迁移（第四阶段）

已交付范围：

- **只读与写 skill**：`/a2a/billing` 提供 11 个 skill。六个只读 skill 为 `billing.get_balance`、`billing.get_consumption`、`billing.get_recent_bills`、`billing.list_models`、`billing.list_plans`、`billing.get_my_subscription`，返回 `billing_result` 产物（`summary`）并复用主 Agent `Toolbox` 的计费查询、参数校验与展示逻辑。五个写 skill 为 `billing.recharge`、`billing.refund_recharge`、`billing.subscribe_plan`、`billing.change_plan`、`billing.cancel_subscription`，声明 `replaces_local_tool` 对应本地工具；`refund_recharge` 声明 `confirmation_level=2` 与 `irreversible=true`，`cancel_subscription` 为 `confirmation_level=1`；当前关闭的充值/开通/变更入口保留原校验文案并返回 `user_facing` 失败。
- **租户与角色边界**：计费子 Agent 只从签名 `CallerContext.workspace_id` 取租户 ID 调用 Billing Admin，拒绝缺少工作区的请求；动作记录按主体、会话与工作区绑定，决策时逐项比对。主 Agent 在 `availableTools` 与远程工具直调分发前复用 `billingRemoteToolAllowed` 角色门禁：旧 API Key/管理员路径保留全部计费工具；JWT 工作区成员要求 `CanUseAI`，写 skill 额外要求 `CanViewBilling`；无工作区买家不暴露任何计费远程 skill。JEV 写守门、快速路径、会话锁、卡片与任务快照仍由主 Agent 负责。
- **确认产物与动作状态**：写 skill 先生成 `billing_confirmation` 产物（`summary`、`action_id`、`status`、`expires_at`、`cancel_policy`、`confirmation_level`、`irreversible`、`args`），`expires_at` 为空表示与本地计费写路径一致不设预览过期；主 Agent 确认解析兼容该产物并保留不透明 `action_id`、`remote_agent=billing` 与展示参数。`refund_recharge` 的 `IdemKey` 由子 Agent 在动作记录内生成并保管，失败重试复用同一键；动作状态支持 `pending_confirmation`、`paused`、`executing`、`succeeded`、`failed`（带 `retryable`）、`cancelled`、`expired`，重复确认返回已记录结果且不重复调用 Billing Admin，可重试失败由用户显式确认/恢复后重试。
- **共享动作存储**：抽取 `services/agent/subagents/actionstate` 承载 `Record`、`Store`、`Recorder`、内存实现与带命名空间的 Redis 实现；商城继续使用 `agent:commerce:action:` 前缀，计费使用 `agent:billing:action:` 前缀，两者共用动作锁与 24 小时台账 TTL。`subagents` 进程按 Agent ID 写入 `agent_action_events`，管理端可分别按 `agent_id=commerce`、`agent_id=billing` 查询。
- **主 Agent 接线**：`AGENT_A2A_ENABLED=1` 且注册 `/a2a/billing` 后，主 Agent 用远程 skill 通用替换 11 个本地计费工具；`POST /actions` 的确认/暂停/恢复/取消与自然语言兼容流程按 `action_id` 经 `actions/decide` 路由回计费子 Agent。`executeRemotePendingAction` 失败文案按子 Agent 类型区分商城/计费服务，远程失败结果透传 `retryable` 以保留可重试卡片。`AGENT_A2A_ENABLED=0` 或未注册 `/a2a/billing` 时保持本地计费工具路径。
- **部署配置**：`subagents` 读取 `BILLING_ADMIN_ADDR`（为空时不挂载 `/a2a/billing`）与 `SUBAGENTS_BILLING_PUBLIC_URL`（默认 `http://127.0.0.1:9106/a2a/billing`）；Compose 的 `subagents` 注入可覆盖且可显式置空的 `BILLING_ADMIN_ADDR: ${BILLING_ADMIN_ADDR-http://billing:9103}` 与 `SUBAGENTS_BILLING_PUBLIC_URL`，主 Agent 默认 `AGENT_SUBAGENTS` 同时包含 `/a2a/knowledge`、`/a2a/commerce`、`/a2a/billing`。灰度阶段通过 `AGENT_A2A_ENABLED` 与 `AGENT_SUBAGENTS` 列表控制计费子 Agent 是否参与；对比新旧路径的任务成功率、工具调用正确率、P95 延迟、token 成本与确认安全回归后逐租户放量。

验证命令：

```bash
go test ./pkg/a2a ./services/agent/... ./deploy/compose -count=1
go vet ./pkg/a2a ./services/agent/... ./services/billing/... ./services/gateway/...
go vet -tags 'e2e_agent_commerce,e2e_commerce,e2e_analytics' ./tests/e2e/
git diff --check
```

# AI 客服 A2A 主从架构（知识子 Agent 垂直切片）Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 建立 A2A 共享协议、任务与审计持久化、知识子 Agent 服务，并在 feature flag 下让主 Agent 完成“直接回答 / 调知识子 Agent”的第一条垂直切片。

**Architecture:** 新增 `pkg/a2a` 承载 Agent Card、签名调用者上下文、JSON-RPC 客户端/服务端、Task 生命周期与 JSON Schema 校验；Billing store 新增 `agent_tasks` 与 `agent_action_events` 表与管理端只读审计接口；新增 `subagents` 进程承载知识子 Agent（`/a2a/knowledge`）；主 Agent 通过受信任配置注册子 Agent Card，把远程 skill 暴露给 LLM 并调用 A2A 任务。对外 `/api/ai/*/chat`、SSE、归档与历史契约保持不变，`AGENT_A2A_ENABLED` 默认关闭。

**Tech Stack:** Go 1.26 单模块、net/http + JSON-RPC 2.0、GORM/MySQL、Redis、现有 `pkg/controlplane`/`pkg/config`/`pkg/observability`、现有知识语料 `services/agent/internal/knowledge`、现有 agent/LLM 客户端。

**Spec:** `docs/specs/agent-a2a-architecture.md`

## Global Constraints

- 保持现有 `/api/ai/*/chat`、SSE `meta/delta/done`、`pending_*`、历史/消息归档接口兼容；浏览器 JWT 响应不返回 `trace`/`telemetry`，正文移除 `[KB-xxx]`/`【KB-xxx】`。
- 主 Agent 只向子 Agent 传结构化任务字段，不传原始用户消息或全量对话历史；子 Agent 不接受领域外身份字段。
- 子 Agent 只被主 Agent 调用，不暴露公网路由；A2A 入口要求 `X-Control-Token` 与签名 `CallerContext`，缺失、过期、篡改均拒绝。
- 新增能力默认关闭：`AGENT_A2A_ENABLED` 默认 `0`，关闭时保持现有单 Agent 路径与测试行为。
- 主 Agent 不包含知识领域工具参数处理逻辑；本地 `search_platform_knowledge` 在知识子 Agent 注册后由 Card 的 `replaces_local_tool` 通用替换。
- 不新增第三方依赖；使用现有 Go module、MySQL/Redis 测试夹具与 `deploy/docker/go-service.Dockerfile`。
- 所有持久化表同时更新 GORM 模型、`services/billing/store/mysql.go` 的 `AutoMigrate` 与 `services/billing/scripts/schema.sql`。
- 提交信息使用 Conventional Commits；提交结尾附 `Co-Authored-By: Claude Haiku 5.5 <noreply@anthropic.com>`。

## Review Focus

1. **结构化任务边界**：输入包含 `messages`、`history` 或未知字段时，子 Agent/协议校验必须拒绝；不能把原始对话透传进 A2A。
2. **内部调用鉴权**：缺少/错误 `X-Control-Token`、篡改或过期的 `CallerContext`、跨 session/workspace 读取 task 都必须失败关闭。
3. **浏览器可见性**：知识子 Agent 返回的引用、trace、telemetry 在浏览器 JWT 路径必须被剥离；管理员路径保留。
4. **子 Agent 故障降级**：子 Agent 不可达/返回失败/输出 Schema 不合法时，主 Agent 返回固定暂不可用提示，不编造规则、不再调用 LLM 猜测。
5. **本地工具替换**：知识子 Agent 注册后，本地 `search_platform_knowledge` 不能再被 LLM 执行；旧测试/关闭 feature flag 时本地路径仍可用。

---

### Task 1: 共享 A2A 协议包 `pkg/a2a`

**Files:**
- Create: `pkg/a2a/types.go`
- Create: `pkg/a2a/schema.go`
- Create: `pkg/a2a/context.go`
- Create: `pkg/a2a/store.go`
- Create: `pkg/a2a/server.go`
- Create: `pkg/a2a/client.go`
- Test: `pkg/a2a/a2a_test.go`

**Interfaces:**
- Produces:
  - `AgentCard{ProtocolVersion, ID, Name, Description, Version, URL string; Capabilities Capabilities; Skills []Skill}`；`Capabilities{Streaming bool}`；Card `ProtocolVersion` 固定 `"1.0"`。
  - `Skill{ID, Name, Description, DisplayName, RunningLabel string; InputSchema, OutputSchema map[string]any; NeedsReasoning bool; CancelPolicy string; ConfirmationLevel int; ReplacesLocalTool string}`，JSON 字段使用 snake_case（`input_schema`、`output_schema`、`display_name`、`running_label`、`needs_reasoning`、`cancel_policy`、`confirmation_level`、`replaces_local_tool`）。
  - `TaskState` constants `TaskSubmitted`, `TaskWorking`, `TaskInputRequired`, `TaskCompleted`, `TaskCanceled`, `TaskFailed`, `TaskRejected`
  - `Task{ID, ContextID, AgentID, Skill string; State TaskState; StatusMessage string; Artifacts []Artifact; Error *TaskError; CreatedAt, UpdatedAt time.Time}`
  - `TaskMeta{SessionID string; WorkspaceID uint64; ActorSubjectID, Source string}`
  - `Artifact{Name, MIMEType string; Data json.RawMessage}`
  - `Message{Role string; Parts []Part; ContextID, TaskID string}`, `Part{Type string; Data json.RawMessage; Text string}`
  - `SendMessageParams{AgentID, Skill string; Message Message}`, `GetTaskParams{TaskID string}`, `CancelTaskParams{TaskID string}`
  - `CallerContext{SessionID, SubjectID string; WorkspaceID uint64; Source string; Roles []string; TraceID string; IssuedAt, ExpiresAt int64}`
  - `SkillRequest{TaskID, ContextID, AgentID, Skill string; Input json.RawMessage; Caller CallerContext}`
  - `SkillResult{State TaskState; StatusMessage string; Artifacts []Artifact; Error *TaskError}`
  - `SkillHandler func(context.Context, SkillRequest) (SkillResult, error)`
  - `Event{Type, SessionID, TaskID, ActionID, AgentID, Skill, ActorSubjectID string; WorkspaceID uint64; State string; Detail json.RawMessage; CreatedAt time.Time}`
  - `TaskStore` interface: `SaveTask(ctx, Task, TaskMeta) error`, `GetTask(ctx, taskID string) (Task, TaskMeta, error)`, `AppendEvent(ctx, Event) error`
  - `MemoryTaskStore` 线程安全实现，含 `NewMemoryTaskStore() *MemoryTaskStore`
  - `FetchCard(ctx context.Context, cli *http.Client, baseURL, internalToken string) (AgentCard, error)`，`ValidateCard(card AgentCard) error`；Card GET 同样要求 `X-Control-Token`。
  - `ValidateObject(schema map[string]any, raw json.RawMessage) error`
  - `SignCallerContext(secret []byte, c CallerContext) (payload, signature string, err error)`, `VerifyCallerContext(secret []byte, payload, signature string, now time.Time) (CallerContext, error)`, `DeriveSecret(controlToken string) []byte`
  - `NewServer(agentID string, card AgentCard, store TaskStore, internalToken string, secret []byte, handlers map[string]SkillHandler) (*Server, error)`, `(*Server).Handler() http.Handler`
  - `NewClient(baseURL, internalToken string, secret []byte, cli *http.Client) *Client`，方法 `SendMessage(ctx, CallerContext, skill string, input json.RawMessage) (*Task, error)`、`GetTask(ctx, CallerContext, taskID string) (*Task, error)`、`CancelTask(ctx, CallerContext, taskID string) (*Task, error)`

- [ ] **Step 1: 写失败测试 `pkg/a2a/a2a_test.go`**

覆盖：
```go
func TestValidateCardRejectsMissingSkillsAndBadSchema(t *testing.T)
func TestValidateObjectEnforcesRequiredUnknownFieldsAndTypes(t *testing.T) // 未知字段/缺字段/类型错误拒绝；合法 JSON 通过
func TestCallerContextSignVerifyAndExpiry(t *testing.T) // 篡改 payload/signature、过期均拒绝
func TestServerAuthRejectsMissingTokenAndTamperedContext(t *testing.T)
func TestServerMessageSendGetCancelAndEvents(t *testing.T)
func TestClientRoundTripAndCardFetch(t *testing.T)
```
`TestServerMessageSendGetCancelAndEvents` 用 `NewMemoryTaskStore`，注册 skill `demo.echo`，断言：card GET 缺 token 返回 401、带 token 返回 200 且通过 `ValidateCard`；`message/send` 返回 `completed` task 与 artifact；`tasks/get` 同 task；`tasks/cancel` 对已完成 task 返回 RPC 错误 `-32003`；store 事件含 `task.created`/`task.completed`；跨 session/workspace 的 `tasks/get` 返回 `-32002`；缺失 token/错误签名返回 `-32001`。

- [ ] **Step 2: 运行确认失败**

Run: `go test ./pkg/a2a -count=1`
Expected: FAIL（包/符号未定义）。

- [ ] **Step 3: 实现 `pkg/a2a`**

具体规则：
- Card 路径 `GET {baseURL}/.well-known/agent-card.json` 与 RPC 路径 `POST {baseURL}` 都校验 `X-Control-Token`；JSON-RPC 2.0 方法名 `message/send`、`tasks/get`、`tasks/cancel`。
- 错误码：`-32600` invalid request、`-32601` method not found、`-32602` invalid params、`-32001` unauthorized、`-32002` task not found/forbidden、`-32003` task not cancelable、`-32010` skill failed。
- `ValidateObject` 支持 `type`（`object`/`array`/`string`/`boolean`/`number`/`integer`）、`required`、`properties`、`additionalProperties:false`、`enum`、`minLength`/`maxLength`（按 rune）、`items`；遇到不支持的 schema 关键字按失败关闭处理。
- 服务端鉴权：`X-Control-Token` 常量时间比较；`X-Agent-Caller-Context` + `X-Agent-Caller-Signature` 使用 `VerifyCallerContext` 校验；签名格式为 `base64url(json)` + HMAC-SHA256 hex；默认有效期由调用方写入，服务端拒绝 `ExpiresAt < now`。
- `message/send`：校验 `skill` 存在、取 `message.parts` 第一个 `type=data` 的 `Data`（缺失返回 invalid params）、用 `ValidateObject(skill.InputSchema, data)` 校验；生成 `task_` + 16 hex 随机 ID；保存 `submitted` 并写事件 `task.created`（Detail 含输入）；执行 handler；结果状态为空默认 `completed`；校验每个 artifact 为合法 JSON 且符合 `skill.OutputSchema`（artifact.Data 对应输出对象）；handler 返回 error 或校验失败保存 `failed` + `TaskError{Code:"skill_failed"|"invalid_output", Message:...}` 并写 `task.failed`；成功写 `task.completed`；返回最新 Task。
- `tasks/get`：读取 store，核对 `meta.SessionID == caller.SessionID && meta.WorkspaceID == caller.WorkspaceID`，否则返回 `-32002`。
- `tasks/cancel`：仅 `submitted`/`working`/`input-required` 可置 `canceled` 并写 `task.canceled`；终态返回 `-32003`。
- `MemoryTaskStore` 返回 `ErrTaskNotFound`（定义在 `store.go`）；`Server` 在 `store` 为 nil 或 handlers 为空时构造失败。

- [ ] **Step 4: 运行验证通过**

Run: `go test ./pkg/a2a -count=1`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add pkg/a2a && git commit -m "feat(a2a): add shared agent card and task protocol" -m "Co-Authored-By: Claude Haiku 5.5 <noreply@anthropic.com>"
```

---

### Task 2: 任务与审计事件持久化 + 管理端读取接口

**Files:**
- Create: `services/billing/store/agent_tasks.go`
- Test: `services/billing/store/agent_tasks_test.go`
- Modify: `services/billing/store/mysql.go`（`AutoMigrate` 加 `&AgentTask{}`、`&AgentActionEvent{}`）
- Modify: `services/billing/scripts/schema.sql`
- Create: `services/billing/admin/agent_events.go`
- Test: `services/billing/admin/agent_events_test.go`
- Modify: `services/billing/admin/admin.go`（注册 `RegisterAgentEvents`）
- Modify: `services/gateway/internal/handler/admin.go`（在 `RegisterAdmin` 内新增 `g.GET("/agent-events", ...)` 代理到 billing `/admin/agent-events`）
- Test: `services/gateway/internal/handler/admin_agent_events_test.go`

**Interfaces:**
- Produces:
  - `AgentTask`（表 `agent_tasks`，唯一 `task_id`）与 `AgentActionEvent`（表 `agent_action_events`）GORM 模型
  - `AgentTaskRecord{TaskID, SessionID string; WorkspaceID uint64; ActorSubjectID, AgentID, Skill, State, StatusMessage, ArtifactsJSON, ErrorJSON string; CreatedAt, UpdatedAt time.Time}`
  - `(*Store).SaveAgentTask(ctx, AgentTaskRecord) error`（按 `task_id` upsert，保留原 `created_at`）
  - `(*Store).GetAgentTask(ctx, taskID string) (*AgentTaskRecord, error)`（不存在返回 `ErrAgentTaskNotFound`）
  - `AgentActionEventRecord{EventType, SessionID, TaskID, ActionID, AgentID, Skill, ActorSubjectID string; WorkspaceID uint64; State, DetailJSON string; CreatedAt time.Time}`
  - `(*Store).AppendAgentActionEvent(ctx, AgentActionEventRecord) error`
  - `AgentActionEventQuery{SessionID, TaskID, ActionID, AgentID, EventType string; WorkspaceID uint64; BeforeID uint64; Limit int}`
  - `(*Store).ListAgentActionEvents(ctx, AgentActionEventQuery) (*AgentActionEventPage, error)`；默认 `Limit=50`，上限 `200`；按 `id DESC`；返回 `Items []AgentActionEventItem`（`detail` 为合法 JSON 否则 `null`）、`HasMore bool`、`NextBeforeID uint64`
  - `RegisterAgentEvents(mux *http.ServeMux, st *store.Store, log *slog.Logger)`：在 `admin.Handler` 内注册 `GET /admin/agent-events`，支持 `session_id`、`task_id`、`action_id`、`agent_id`、`event_type`、`workspace_id`、`before_id`、`limit`；非法参数 `400`；无控制面令牌由现有 `controlplane.WrapHTTP` 拒绝。
- 现有 `auth.go`/admin 测试约定：`GET /admin/agent-events` 需要 `X-Control-Token`；Gateway `/admin/agent-events` 由现有 `AdminSession` 中间件保护。

- [ ] **Step 1: 写失败测试**

`services/billing/store/agent_tasks_test.go`：
```go
func TestAgentTaskSaveGetAndUpdate(t *testing.T)
func TestAgentActionEventsFiltersPaginationAndOrdering(t *testing.T)
```
断言 upsert 保留 `CreatedAt` 且更新 `State/ArtifactsJSON`；事件按 id 倒序、过滤 `session_id/task_id/event_type/workspace_id`、`Limit=2` 时 `HasMore=true` 且第二页使用 `BeforeID=NextBeforeID`；非法 detail 保存为空并在读取时返回 `null`。

`services/billing/admin/agent_events_test.go`：
```go
func TestAdminAgentEventsHTTPAuthFiltersAndValidation(t *testing.T)
```
断言用 `admin.Handler(st, log, controlToken)` 发起请求：无令牌 401、合法令牌 200 且 items 字段齐全、非法 limit/before_id/workspace_id 400、支持按 `session_id`/`event_type` 过滤。

`services/gateway/internal/handler/admin_agent_events_test.go`：
```go
func TestAdminAgentEventsProxyForwardsQueryAndToken(t *testing.T)
```
用 `RegisterAdmin` + fake billing upstream，断言路径、query、`X-Control-Token` 透传与响应体透传。

- [ ] **Step 2: 运行确认失败**

Run: `go test ./services/billing/store ./services/billing/admin ./services/gateway/internal/handler -run 'TestAgentTask|TestAgentActionEvents|TestAdminAgentEvents' -count=1`
Expected: FAIL。

- [ ] **Step 3: 实现表模型、store 方法、schema、admin 与 gateway 路由**

Schema（与 GORM 标签保持一致）：
```sql
CREATE TABLE IF NOT EXISTS agent_tasks (
  id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
  task_id VARCHAR(64) NOT NULL,
  session_id VARCHAR(64) NOT NULL DEFAULT '',
  workspace_id BIGINT UNSIGNED NOT NULL DEFAULT 0,
  actor_subject_id VARCHAR(64) NOT NULL DEFAULT '',
  agent_id VARCHAR(64) NOT NULL DEFAULT '',
  skill VARCHAR(64) NOT NULL DEFAULT '',
  state VARCHAR(32) NOT NULL DEFAULT '',
  status_message TEXT NULL,
  artifacts_json TEXT NULL,
  error_json TEXT NULL,
  created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  UNIQUE KEY uk_agent_task_id (task_id),
  KEY idx_agent_task_session (session_id),
  KEY idx_agent_task_workspace (workspace_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS agent_action_events (
  id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
  event_type VARCHAR(64) NOT NULL,
  session_id VARCHAR(64) NOT NULL DEFAULT '',
  task_id VARCHAR(64) NOT NULL DEFAULT '',
  action_id VARCHAR(64) NOT NULL DEFAULT '',
  agent_id VARCHAR(64) NOT NULL DEFAULT '',
  skill VARCHAR(64) NOT NULL DEFAULT '',
  actor_subject_id VARCHAR(64) NOT NULL DEFAULT '',
  workspace_id BIGINT UNSIGNED NOT NULL DEFAULT 0,
  state VARCHAR(32) NOT NULL DEFAULT '',
  detail_json TEXT NULL,
  created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  KEY idx_event_session (session_id),
  KEY idx_event_task (task_id),
  KEY idx_event_action (action_id),
  KEY idx_event_type_created (event_type, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
```

- [ ] **Step 4: 运行验证通过**

Run: `go test ./services/billing/store ./services/billing/admin ./services/gateway/internal/handler -run 'TestAgentTask|TestAgentActionEvents|TestAdminAgentEvents' -count=1`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add services/billing/store/agent_tasks.go services/billing/store/agent_tasks_test.go services/billing/store/mysql.go services/billing/scripts/schema.sql services/billing/admin/agent_events.go services/billing/admin/agent_events_test.go services/billing/admin/admin.go services/gateway/internal/handler/admin.go services/gateway/internal/handler/admin_agent_events_test.go && git commit -m "feat(a2a): persist tasks and audit events" -m "Co-Authored-By: Claude Haiku 5.5 <noreply@anthropic.com>"
```

---

### Task 3: 知识子 Agent、任务存储适配器与 subagents 进程

**Files:**
- Create: `services/agent/subagents/store_adapter.go`
- Test: `services/agent/subagents/store_adapter_test.go`
- Create: `services/agent/subagents/knowledge/service.go`
- Test: `services/agent/subagents/knowledge/service_test.go`
- Create: `services/agent/cmd/subagents/main.go`
- Test: `services/agent/cmd/subagents/main_test.go`

**Interfaces:**
- Produces:
  - `subagents.NewTaskStore(st *store.Store) *TaskStore` 实现 `a2a.TaskStore`，转换 `a2a.Task`/`TaskMeta`/`Event` 与 Billing store 记录；`GetTask` 将 `store.ErrAgentTaskNotFound` 映射为 `a2a.ErrTaskNotFound`。
  - `knowledge` 包常量：`AgentID = "knowledge"`、`SkillAnswer = "knowledge.answer"`、`AnswerArtifact = "knowledge_answer"`。
  - `knowledge.Service`：`NewService(corpus *corpus.Corpus, answerer Answerer) *Service`、`(*Service).Card(baseURL string) a2a.AgentCard`、`(*Service).Handle(ctx context.Context, req a2a.SkillRequest) (a2a.SkillResult, error)`；`Answerer` 接口 `Answer(ctx, query string, hits []corpus.Hit, channel string) (string, error)`。
  - `knowledge` 输入 Schema：
    ```json
    {"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string","minLength":1,"maxLength":256}}}
    ```
    输出 Schema：
    ```json
    {"type":"object","additionalProperties":false,"required":["answer","matched","citations"],"properties":{"answer":{"type":"string"},"matched":{"type":"boolean"},"citations":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["document_id","chunk_id"],"properties":{"document_id":{"type":"string"},"chunk_id":{"type":"string"},"title":{"type":"string"}}}}}}
    ```
    Card：`ID="knowledge"`、`Name="knowledge"`、`DisplayName="平台规则"`、`RunningLabel="正在核对平台规则"`、`NeedsReasoning=true`、`CancelPolicy="cancellable"`、`ConfirmationLevel=1`、`ReplacesLocalTool="search_platform_knowledge"`；输入/输出为上述 Schema。
  - `cmd/subagents`：`SUBAGENTS_PORT` 默认 `9106`；`SUBAGENTS_PUBLIC_URL` 默认 `http://127.0.0.1:9106/a2a/knowledge`；读取 `CONTROL_PLANE_TOKEN`、`AGENT_A2A_SECRET`（留空用 `a2a.DeriveSecret(controlToken)`）、`MYSQL_DSN`、`REDIS_ADDR`、`REDIS_PASSWORD`、`AGENT_KNOWLEDGE_ENABLED`、`AGENT_KNOWLEDGE_DIR`、`AGENT_LLM_BASE_URL/API_KEY/MODEL`；提供 `/healthz` 与 `/a2a/knowledge`。
  - 子 Agent 使用现有 `agent.NewLLMClient` 通过 `cmd/subagents` 中的适配器回答；领域包不导入主 Agent 包。

- [ ] **Step 1: 写失败测试**

`services/agent/subagents/store_adapter_test.go`：
```go
func TestTaskStoreRoundTripAndNotFound(t *testing.T)
```
用本地 MySQL/Redis fixture（独立测试库，Redis 不可用则按现有测试约定 skip）保存/更新/读取 task、追加事件并查询 `ListAgentActionEvents`；未知 task 返回 `a2a.ErrTaskNotFound`。

`services/agent/subagents/knowledge/service_test.go`：
```go
func TestKnowledgeCardSchemaAndMetadata(t *testing.T)
func TestKnowledgeHandleRejectsRawHistoryOrUnknownFields(t *testing.T) // {"query":"券","messages":[...]} 与未知字段失败
func TestKnowledgeHandleNoMatchSkipsAnswerer(t *testing.T)
func TestKnowledgeHandleReturnsAnswerAndOnlyHitCitations(t *testing.T)
func TestKnowledgeHandleAnswererFailure(t *testing.T)
```
断言 `Card` 通过 `a2a.ValidateCard`，skill 输入/输出 schema 与上表一致；无命中返回 `matched:false`、空 citations、answerer 调用次数 0；命中时 answerer 收到 query/hits，artifact `knowledge_answer` 的 citations 只使用命中的 `document_id`/`chunk_id`；answerer 错误返回 error。

`services/agent/cmd/subagents/main_test.go`：
```go
func TestLoadConfigRequiresControlTokenAndKnowledgeCorpus(t *testing.T)
func TestSubagentsHandlerServesCardAndKnowledgeTask(t *testing.T)
```
使用 `a2a.NewMemoryTaskStore` + fake `Answerer`，通过 `httptest.NewServer` 调用 `FetchCard(ctx, cli, baseURL, internalToken)`、`Client.SendMessage`、`GetTask`，断言需要 token/签名上下文且任务完成；测试语料路径 `../../knowledge/platform`。

- [ ] **Step 2: 运行确认失败**

Run: `go test ./services/agent/subagents/... ./services/agent/cmd/subagents -count=1`
Expected: FAIL。

- [ ] **Step 3: 实现 store adapter、knowledge 服务与 subagents 入口**

要求：
- `Handle` 严格解码输入（`DisallowUnknownFields`，拒绝尾随 JSON），校验 query 为合法 UTF-8、1–256 字符；`channel := "browser"` 当 `req.Caller.Source == "browser"`，否则 `"admin"`。
- 无命中 artifact：`{"answer":"未找到可核实的平台规则。","matched":false,"citations":[]}`；命中时调用 `answerer.Answer(ctx, query, result.Hits, channel)`；answer 为空返回错误 `"知识回答为空"`。
- `cmd/subagents` 用现有 `services/agent/internal/knowledge`（导入别名 `corpus`）的 `corpus.Load(os.DirFS(dir))` 加载语料，缺失/非法语料使启动失败；`llmAnswerer` 用 `agent.NewLLMClient` 的 `Chat`，system 提示“只依据给定资料回答，不编造；资料不足说明无法核实”，user 消息包含 query 与 hits JSON；`/healthz` 返回 `{"ok":true,"svc":"subagents"}`；优雅关闭 `http.Server`。
- 服务端 `a2a.Server` 的 `handlers` 映射 `knowledge.SkillAnswer -> svc.Handle`；`store` 为 `subagents.NewTaskStore(st)`。

- [ ] **Step 4: 运行验证通过**

Run: `go test ./services/agent/subagents/... ./services/agent/cmd/subagents -count=1`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add services/agent/subagents services/agent/cmd/subagents && git commit -m "feat(a2a): add knowledge subagent service" -m "Co-Authored-By: Claude Haiku 5.5 <noreply@anthropic.com>"
```

---

### Task 4: 主 Agent 子 Agent 注册表与编排集成（feature flag）

**Files:**
- Create: `services/agent/agent/a2a_subagents.go`
- Test: `services/agent/agent/a2a_subagents_test.go`
- Modify: `services/agent/agent/commerce_chat.go`（`availableTools` 追加远程 skill 工具并按 Card 过滤本地工具；`commerceEnabledPrompt` 规则问答行改为通用表述）
- Modify: `services/agent/agent/chat.go`（Handler 字段/setter、`llmLoop` 远程 skill 分支、直答/调度提示、本地被替换工具阻断）
- Modify: `services/agent/agent/knowledge.go`（本地知识被替换时跳过预取与旧知识消息注入）
- Modify: `services/agent/agent/customer_service_runtime.go`（`effectiveSystemPrompt`/`customerServiceScope` 按 `knowledgeActive` 判断本地知识提示与业务范围）
- Modify: `services/agent/cmd/agent/main.go`（读取 `AGENT_A2A_ENABLED`、`AGENT_SUBAGENTS`、`AGENT_SUBAGENTS_REFRESH_INTERVAL`、`AGENT_A2A_SECRET` 并注册 Card）
- Modify: `services/agent/agent/chat_test.go`（清理表加入 `agent_tasks`、`agent_action_events`）
- Test: `services/agent/agent/a2a_subagents_test.go` 与 `services/agent/cmd/agent/main_test.go`

**Interfaces:**
- Produces:
  - `SubagentRegistry`：`NewSubagentRegistry(internalToken string, secret []byte) *SubagentRegistry`
    - `Register(ctx context.Context, baseURL string) error`：`a2a.FetchCard(ctx, client, baseURL, r.internalToken)` + `a2a.ValidateCard`，按 `card.ID` 保存 Card 与 `a2a.Client`
    - `Refresh(ctx context.Context) error`：重新拉取已注册 Card；失败保留旧 Card 并返回错误
    - `Tools() []Tool`：由 Card skills 生成主 Agent `Tool`，名称为 `remoteSkillToolName(agentID, skillID)`（前缀 `subagent__`，非字母数字/`_`/`-` 字符替换为 `_`，例如 `subagent__knowledge__knowledge_answer`）；`Parameters = skill.InputSchema`；描述包含 `DisplayName`、`Description` 与“只传结构化字段，不传原始对话历史”
    - `ToolTarget(name string) (agentID, skillID string, ok bool)`
    - `ReplacedLocalTools() map[string]bool`：收集所有 `ReplacesLocalTool`
    - `HasLocalReplacement(toolName string) bool`：是否有已注册 skill 的 `ReplacesLocalTool == toolName`
    - `HasRegisteredSkill(agentID, skillID string) bool`（用于测试/状态）
    - `Invoke(ctx context.Context, caller a2a.CallerContext, agentID, skillID string, input json.RawMessage) (*a2a.Task, error)`
  - `Handler.SetSubagents(enabled bool, registry *SubagentRegistry)`
  - `callerContextForTurn(ctx context.Context, sessionID string, tenantID uint64) a2a.CallerContext`：从 `requestIdentityFrom` 取 `Source`/`ActorSubjectID`/`WorkspaceAccess.Role`，写入 `IssuedAt` 与 `5min` 后 `ExpiresAt`；未知身份时仍设置 `SessionID`/`WorkspaceID`。
  - `(*Handler).localKnowledgeReplaced() bool` 与 `(*Handler).knowledgeActive() bool`：本地知识被远程 skill 的 `replaces_local_tool` 替换时，跳过 `prefetchKnowledge`、`knowledgeMessages` 与本地 `platformKnowledgeInstructions`；`knowledgeActive` 在本地知识或远程替换任一存在时为 true，用于管理员引用提示、浏览器回复通道提示和扩展业务范围。
  - 主 Agent 在 `llmLoop` 中：
    - 远程 skill 工具调用先按卡片的 `InputSchema` 调用 `a2a.ValidateObject`；参数不合法时把 `"错误：参数不符合技能要求"` 作为 tool result 回填并继续（不调用子 Agent）。
    - 合法时调用 `Invoke`；`TaskCompleted` 校验 artifact JSON 与 `OutputSchema`，result 为 artifact.Data 字符串；`TaskInputRequired` 直接返回 `StatusMessage` 作为澄清回复；传输错误、`TaskFailed`/`TaskRejected` 或输出校验失败返回固定 `"该能力暂不可用，请稍后重试。"`，记录失败审计与 trace，终止本轮，不再让 LLM 猜测。
    - 成功的远程调用写入 `agent_audit_log`（tool 为远程工具名，outcome `success`）并返回 tool result 给 LLM；最终回复仍走 `sanitizeReply`/浏览器 `browserVisibleReply`。
    - 当 `enabled && registry != nil` 时，`availableTools` 移除 `ReplacedLocalTools()` 中的本地工具并追加 `registry.Tools()`；如果 LLM 仍调用被替换的本地工具，记录失败审计并返回错误结果，不执行本地工具。
    - `subagentOrchestrationPrompt` 追加到系统提示：直接回答仅用于问候/能力/简单澄清；规则、流程、价格、库存、订单、售后、账户/余额/套餐/账单必须调用对应子 Agent；不传原始对话历史；子 Agent 不可用说明暂不可用，不编造。
  - `main.go` 配置 helper：`configureSubagents(h *agent.Handler, get func(string) string, controlToken string) (stop func(), err error)`。
    - `AGENT_A2A_ENABLED` 仅 `"0"`/`"1"`/空（默认 0）；非法值返回错误。
    - 启用时按逗号解析 `AGENT_SUBAGENTS`（去空白、忽略空项），为每个 URL 用 5 秒超时 `Register`，失败记录 error 并继续其他 URL；`AGENT_A2A_SECRET` 留空时用 `a2a.DeriveSecret(controlToken)`；`AGENT_SUBAGENTS_REFRESH_INTERVAL` 默认为 `5m`，非正数或非法时长返回错误。
    - `h.SetSubagents(enabled, registry)`；启动后台 ticker 定期 `Refresh`（每次 5 秒超时，失败只记录 error），返回幂等 stop 函数关闭 ticker；关闭时返回 no-op stop 与 nil error。

- [ ] **Step 1: 写失败测试 `services/agent/agent/a2a_subagents_test.go`**

测试辅助：加载真实语料 `knowledge.Load(os.DirFS("../knowledge/platform"))` 并 `h.tb.SetKnowledge(corpus)`；启动 `httptest.NewServer` 承载真实 `a2a.Server` + `knowledge.Service`（fake answerer 返回 `"优惠券规则见 [KB-016]。"`，citations 可选），使用 `a2a.NewMemoryTaskStore` 给子 Agent 服务端，主 Agent 侧 `a2a_subagents_test.go` 直接调用真实 store 保存事件时用 `newAgentHandler(t)` 返回的 `st` + `subagents.NewTaskStore(st)`；主 Agent `h.SetSubagents(true, registry)`。

```go
func TestSubagentRegistryRegistersCardAndBuildsRemoteTools(t *testing.T)
func TestSubagentRegistryRefreshKeepsOldCardOnFailure(t *testing.T)
func TestBrowserKnowledgeChatDelegatesToSubagentAndStripsCitation(t *testing.T)
func TestAdminKnowledgeChatRetainsSubagentCitation(t *testing.T)
func TestDirectAnswerDoesNotCallSubagent(t *testing.T)
func TestKnowledgeSubagentFailureReturnsFixedDegradation(t *testing.T)
func TestReplacedLocalKnowledgeToolCannotExecute(t *testing.T)
```
断言：
- 注册后 `Tools()` 含 `subagent__knowledge__knowledge_answer`，`ReplacedLocalTools()["search_platform_knowledge"]==true`，`HasLocalReplacement("search_platform_knowledge")==true`。
- `Refresh` 在子 Agent 不可达时返回错误，旧工具仍可用。
- 浏览器 JWT 请求 First LLM step 调用远程工具 `{"query":"优惠券怎么用"}`，Second step 返回 `"优惠券规则见 [KB-016]。"`；HTTP 200 回复为 `"优惠券规则见。"`，无 `trace`/`telemetry`，fake answerer 调用 1 次，`agent_action_events` 至少有 `task.created` 与 `task.completed`（按 session 查询 `store.ListAgentActionEvents`），且主 Agent 未预取本地知识（fake answerer 是唯一回答方）。
- 管理员内部路径同一流程回复保留 `[KB-016]` 且含 `trace`/`telemetry`。
- 主 LLM 只返回 `contentMsg("你好，我可以帮你挑选商品和查规则。")` 时远程子 Agent 不被调用，回复直答。
- 子 Agent 故障用三个子场景断言：URL 不可达、任务返回 `failed`、输出不符合 `OutputSchema`；主 LLM 只消耗第一步 tool call，最终回复固定 `"该能力暂不可用，请稍后重试。"`，审计 outcome 为 `failure`。
- 让脚本 LLM 直接调用本地 `search_platform_knowledge` 时，不执行本地工具（corpus 查询不触发），返回错误或降级结果。

`services/agent/cmd/agent/main_test.go` 增加：
```go
func TestA2AConfigValidation(t *testing.T) // configureSubagents：非法 AGENT_A2A_ENABLED 或刷新间隔返回错误；空/0 关闭；1 且 URL 为空不报错
```

- [ ] **Step 2: 运行确认失败**

Run: `go test ./services/agent/agent ./services/agent/cmd/agent -run 'TestSubagent|TestBrowserKnowledgeChat|TestAdminKnowledgeChat|TestDirectAnswer|TestKnowledgeSubagentFailure|TestReplacedLocal|TestA2AConfig' -count=1`
Expected: FAIL（符号未定义）。

- [ ] **Step 3: 实现注册表、远程工具分支、feature flag 与配置**

要点：
- `SubagentRegistry` 用 `sync.RWMutex`；`Register` 规范化 `baseURL`（去尾斜杠），用 `a2a.FetchCard` 拉取 Card，校验后保存；`Register` 重复 ID 更新已有条目；`Refresh` 遍历已有条目拉取新 Card，失败的条目保留旧 Card，最后返回合并错误（`errors.Join`）。
- `callerContextForTurn` 保持 `WorkspaceID=tenantID`，这样工作空间请求的 task 归属校验生效；浏览器无 workspace 为 0。
- 远程工具分支放在 `llmLoop` 的 tool 循环最前（commerce/read/write 分支之前），并保留 `readTools` 的本地工具阻断；远程调用失败分支不得把 `assistant tool_calls` 消息写入历史（防止无配对 tool 消息）。
- `effectiveSystemPrompt` 仅在 `h.tb != nil && h.tb.knowledge != nil && !h.localKnowledgeReplaced()` 时追加 `platformKnowledgeInstructions`；`prefetchKnowledge` 与 `knowledgeMessages` 在 `localKnowledgeReplaced()` 时直接返回/不注入；`replyChannelPrompt` 的 `hasKnowledge` 参数改为 `h.knowledgeActive()`；`commerceEnabledPrompt` 规则问答行改为“平台、购物、支付、优惠券、售后规则使用当前可用的平台规则知识工具（本地 search_platform_knowledge 或已注册规则子 Agent），并按当前端的输出规则决定是否标注资料编号”。
- `main.go` 在 `NewHandler` 后调用 `configureSubagents(h, os.Getenv, controlToken)`，成功后 `defer stop()`；日志记录 `enabled`、`agents`、`skills` 数量，不打印 token/secret；`AGENT_SUBAGENTS` 为空时保持本地工具。
- `newAgentStore` 清理表列表加 `agent_tasks`、`agent_action_events`；测试夹具如需 `store.ListAgentActionEvents` 已由 Task 2 提供。

- [ ] **Step 4: 运行验证通过**

Run: `go test ./services/agent/agent ./services/agent/cmd/agent -count=1`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add services/agent/agent/a2a_subagents.go services/agent/agent/a2a_subagents_test.go services/agent/agent/commerce_chat.go services/agent/agent/chat.go services/agent/agent/knowledge.go services/agent/agent/customer_service_runtime.go services/agent/agent/chat_test.go services/agent/cmd/agent/main.go services/agent/cmd/agent/main_test.go && git commit -m "feat(agent): route knowledge requests through a2a subagent" -m "Co-Authored-By: Claude Haiku 5.5 <noreply@anthropic.com>"
```

---

### Task 5: Compose 部署接线、文档与真实链路契约测试

**Files:**
- Modify: `deploy/compose/docker-compose.yml`（新增 `subagents` 服务，agent 注入 `AGENT_A2A_ENABLED`、`AGENT_SUBAGENTS`、`AGENT_A2A_SECRET`）
- Modify: `deploy/compose/.env.example`
- Modify: `docs/specs/ai-customer-service.md`（架构图、入口表、A2A 配置与已知边界）
- Modify: `docs/specs/agent-a2a-architecture.md`（补首个切片落地状态和测试命令）
- Modify: `services/agent/README.md`（A2A/subagents 启动与配置）
- Modify: `tests/e2e/agent_commerce_tools_test.go`（新增 `TestAgentKnowledgeSubagentContract`）

**Interfaces:**
- Compose `subagents`（profile `ai`）：build SVC `services/agent/cmd/subagents`，image `my-market/agent-subagents:local`，端口 `9106:9106`，环境包含 `CONTROL_PLANE_TOKEN`、`MYSQL_DSN`、`REDIS_ADDR/PASSWORD`、`AGENT_LLM_*`、`AGENT_KNOWLEDGE_ENABLED/DIR`、`AGENT_A2A_SECRET`、`SUBAGENTS_PORT=9106`、`SUBAGENTS_PUBLIC_URL=http://subagents:9106/a2a/knowledge`、`LOG_LEVEL`；健康检查 `/healthz`；依赖 mysql/redis `required:false`。
- agent 服务新增：
  - `AGENT_A2A_ENABLED: ${AGENT_A2A_ENABLED:-0}`
  - `AGENT_SUBAGENTS: ${AGENT_SUBAGENTS:-http://subagents:9106/a2a/knowledge}`
  - `AGENT_SUBAGENTS_REFRESH_INTERVAL: ${AGENT_SUBAGENTS_REFRESH_INTERVAL:-5m}`
  - `AGENT_A2A_SECRET: ${AGENT_A2A_SECRET:-}`
  - `depends_on` 增加 `subagents`（`condition: service_started`, `required: false`）。
- `.env.example` 新增 `AGENT_A2A_ENABLED=0`、`AGENT_SUBAGENTS=http://subagents:9106/a2a/knowledge`、`AGENT_SUBAGENTS_REFRESH_INTERVAL=5m`、`AGENT_A2A_SECRET=`（注释说明留空由 control token 派生）。
- `TestAgentKnowledgeSubagentContract`：当 `MARKET_E2E_GATEWAY_URL` 与 `MARKET_E2E_BUYER_TOKEN` 设置时，向 `/api/ai/assistant/chat` 发送“优惠券怎么用”，断言 200、`reply` 非空且不含 `KB-`；若同时设置 `MARKET_E2E_ADMIN_TOKEN`，以 `GET {gateway}/admin/agent-events?session_id=<sid>&agent_id=knowledge` 并带 `X-Admin-Token` 头读取管理端审计，断言至少一条 `task.completed` 且 `agent_id=knowledge`。
- 文档补充：`services/agent/README.md` 与 `docs/specs/ai-customer-service.md` 说明 A2A 开关、subagents 服务、任务/审计表与首个切片边界。

- [ ] **Step 1: 写失败测试 / 调整 live E2E**

在 `tests/e2e/agent_commerce_tools_test.go` 加 `TestAgentKnowledgeSubagentContract`；先更新 `.env.example`/compose 后运行现有单测确认没有破坏；live E2E 在栈未重建前允许 skip（缺少 env）。

- [ ] **Step 2: 更新 Compose、环境模板与文档**

按 `Interfaces` 写入；确保 `subagents` 也使用现有 Dockerfile 并因 Dockerfile 已复制 `/knowledge/platform` 能加载语料；agent 默认关闭 A2A 不改变现有部署行为，打开 `AGENT_A2A_ENABLED=1` 时使用子 Agent。

- [ ] **Step 3: 运行全量验证**

Run:
```bash
go test ./pkg/a2a ./services/agent/... ./services/billing/store ./services/billing/admin ./services/gateway/internal/handler -count=1
go vet ./pkg/a2a ./services/agent/... ./services/billing/... ./services/gateway/...
go vet -tags 'e2e_agent_commerce,e2e_commerce,e2e_analytics' ./tests/e2e/
git diff --check
```
Expected: PASS / 无输出。

重建本地栈后运行：
```bash
MARKET_E2E_GATEWAY_URL=http://127.0.0.1:18080 \
MARKET_E2E_BUYER_TOKEN="$TOKEN" \
MARKET_E2E_ADMIN_TOKEN="$ADMIN_TOKEN" \
go test -tags e2e_agent_commerce ./tests/e2e -run '^TestAgentKnowledgeSubagentContract$' -count=1 -v
```
Expected: PASS（未设置 live 环境时测试按约定 skip）。

- [ ] **Step 4: Commit**

```bash
git add deploy/compose/docker-compose.yml deploy/compose/.env.example docs/specs/ai-customer-service.md docs/specs/agent-a2a-architecture.md services/agent/README.md tests/e2e/agent_commerce_tools_test.go && git commit -m "docs(a2a): wire knowledge subagent stack and contract" -m "Co-Authored-By: Claude Haiku 5.5 <noreply@anthropic.com>"
```

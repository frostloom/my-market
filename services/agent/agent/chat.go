package agent

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	goredis "github.com/redis/go-redis/v9"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/pkg/gatewayclient"
	"github.com/frostloom/my-market/pkg/observability"
	billingv1 "github.com/frostloom/my-market/pkg/proto/billing/v1"
	"github.com/frostloom/my-market/services/billing/store"
)

const sessionTTL = 30 * time.Minute

// pendingAction 写操作待确认状态：算好预览后挂起，等用户「确认/取消」。
type pendingAction struct {
	ActionID           string         `json:"action_id,omitempty"`
	PendingID          string         `json:"pending_id,omitempty"`
	TaskID             string         `json:"task_id,omitempty"`
	Subagent           string         `json:"subagent,omitempty"`
	Status             string         `json:"status,omitempty"`
	CancelPolicy       string         `json:"cancel_policy,omitempty"`
	ConfirmationLevel  int            `json:"confirmation_level,omitempty"`
	Irreversible       bool           `json:"irreversible,omitempty"`
	Retryable          bool           `json:"retryable,omitempty"`
	CreatedAt          *time.Time     `json:"created_at,omitempty"`
	UpdatedAt          *time.Time     `json:"updated_at,omitempty"`
	Tool               string         `json:"tool"`
	Args               map[string]any `json:"args"`
	Preview            string         `json:"preview"`
	IdemKey            string         `json:"idem_key"` // 幂等锚点：重试同一次确认不重复入账
	TenantID           uint64         `json:"tenant_id"`
	CommerceToken      string         `json:"commerce_token,omitempty"` // 本地商城写操作的一次性确认令牌；子 Agent 托管时为空
	RemoteAgent        string         `json:"remote_agent,omitempty"`   // 子 Agent 托管的动作所属 Agent
	RemoteSkill        string         `json:"remote_skill,omitempty"`   // 子 Agent 托管的写 skill
	CompensationStatus string         `json:"compensation_status,omitempty"`
	ExpiresAt          *time.Time     `json:"expires_at,omitempty"` // 预览过期时间；计费写操作为空
}

type session struct {
	History        []Message        `json:"history"`
	PendingAction  *pendingAction   `json:"pending_action,omitempty"`
	PendingActions []*pendingAction `json:"pending_actions,omitempty"`
	Tasks          []taskSnapshot   `json:"tasks,omitempty"`
}

// traceItem 单次工具执行的审计可见结果（回给前端渲染 trace）。
type traceItem struct {
	Tool         string  `json:"tool"`
	Args         string  `json:"args"`
	Confirmed    bool    `json:"confirmed"`
	Preview      string  `json:"preview"`
	Result       string  `json:"result"`
	ResolvedArgs string  `json:"resolved_args,omitempty"`
	Phase        string  `json:"phase,omitempty"`
	Outcome      string  `json:"outcome,omitempty"`
	DurationMS   float64 `json:"duration_ms"`
}

// llmChat LLM 调用面：生产是真实 DeepSeek（LLMClient），单测注入脚本化假 LLM（无网络）。
type llmChat interface {
	Chat(ctx context.Context, messages []Message, tools []Tool) (*Message, error)
}

// billingAuth 鉴权面：生产是 client.Billing（gRPC），单测注入桩。
type billingAuth interface {
	ValidateAPIKey(ctx context.Context, keyHash string) (*billingv1.ValidateAPIKeyResponse, error)
}

// JWTVerifier verifies Keycloak access tokens locally against realm JWKS.
type JWTVerifier interface {
	Verify(ctx context.Context, token string) (authcontext.Principal, error)
}

// requestIdentity is the execution-layer identity for one chat request. It is
// built only from a verified JWT, a validated API key, or a gateway-signed
// internal admin context. Request bodies and LLM output never set it.
type requestIdentity struct {
	TenantID        uint64
	APIKeyID        uint64
	ActorSubjectID  string
	Source          string
	JWT             bool
	Local           bool
	WorkspaceAccess *store.WorkspaceAccess
	BearerToken     string
}

type requestIdentityKey struct{}

func withRequestIdentity(ctx context.Context, identity requestIdentity) context.Context {
	return context.WithValue(ctx, requestIdentityKey{}, identity)
}

func requestIdentityFrom(ctx context.Context) (requestIdentity, bool) {
	identity, ok := ctx.Value(requestIdentityKey{}).(requestIdentity)
	return identity, ok
}

// Handler AI 客服运行时：鉴权（key→tenant）→ 会话 → 意图路由（LLM）→ 工具执行 / 确认挂起。
type Handler struct {
	observer    *observability.Observer
	routingMode RoutingMode
	billing     billingAuth // 用 ValidateAPIKey 鉴权，tenant 只从这里来
	tb          *Toolbox
	llm         llmChat
	st          *store.Store // 会话落库 + 审计
	rdb         *goredis.Client
	log         *slog.Logger

	/*** P3 Jev 判断引擎（nil = 停用，行为与未接入时一致） ***/
	jev                   jevEvaluator
	jevGuardMin           float64 // 写操作守门阈值（默认 0.8）
	jevBlockMin           float64 // 每轮判定：合法性低于此值直接拦截（默认 0.30）
	jevWarnMin            float64 // 每轮判定：合法性低于此值放行但警告+强制确认（默认 0.60）
	jevIntentMin          float64 // 意图预判阈值（默认 0.75）
	jevFastPathConfigured bool
	jevFastPathEnabled    bool
	jevFastPathMin        float64

	/*** 管理面板身份（gateway 注入内部密钥头时生效） ***/
	internalToken string // AGENT_INTERNAL_TOKEN：gateway 与 agent 共享，防伪造管理员
	defaultTenant uint64 // ADMIN_DEFAULT_TENANT：管理员未指定租户时的默认作用域

	customerServiceRevision uint64

	// commerceBaseURL is the trade-service base URL for buyer commerce tools.
	// Empty disables the tools even when a buyer header is present.
	commerceBaseURL string
	// commerceConfirmationSecret signs confirmation tokens across replicas.
	// Empty falls back to the process-local secret used by tests.
	commerceConfirmationSecret []byte

	jwtVerifier JWTVerifier
	openAuth    bool

	// subagentsEnabled mounts remote a2a subagent skills into the main loop.
	subagentsEnabled bool
	subagents        *SubagentRegistry
}

// SetJWTAuth installs the Keycloak verifier used for browser chat requests.
func (h *Handler) SetJWTAuth(verifier JWTVerifier) { h.jwtVerifier = verifier }

// SetOpenAuth makes browser chat requests without a credential act as the
// local user, so the assistant works without signing in.
func (h *Handler) SetOpenAuth(open bool) { h.openAuth = open }

// SetObserver installs an independent optional telemetry sink before serving requests.
func (h *Handler) SetObserver(observer *observability.Observer) { h.observer = observer }

// SetCommerceBaseURL 配置商城工具调用的 trade-service 地址（空 = 关闭商城工具）。
func (h *Handler) SetCommerceBaseURL(baseURL string) {
	h.commerceBaseURL = strings.TrimSpace(baseURL)
}

// SetCommerceConfirmationSecret configures the shared HMAC secret used to sign
// commerce confirmation tokens. Replicas must use the same value.
func (h *Handler) SetCommerceConfirmationSecret(secret []byte) {
	if len(secret) > 0 {
		h.commerceConfirmationSecret = append([]byte(nil), secret...)
	}
}

// SetAdminAccess 配置管理面板代操作能力（internalToken 为空 = 关闭该路径）。
func (h *Handler) SetAdminAccess(internalToken string, defaultTenant uint64) {
	h.internalToken = internalToken
	h.defaultTenant = defaultTenant
}

func NewHandler(b *client.Billing, tb *Toolbox, llm *LLMClient, st *store.Store, rdb *goredis.Client, log *slog.Logger) *Handler {
	return &Handler{billing: b, tb: tb, llm: llm, st: st, rdb: rdb, log: log,
		routingMode: RoutingJevSelective, jevFastPathConfigured: true, jevFastPathEnabled: true, jevFastPathMin: .90,
		jevGuardMin: 0.8, jevBlockMin: 0.30, jevWarnMin: 0.60, jevIntentMin: 0.75}
}

func (h *Handler) observabilitySummary(stats *TurnTelemetry, pending bool) observability.Summary {
	tool := stats.JevFastPathTool
	if tool != "" && (h.tb == nil || h.tb.tools[tool] == nil) {
		tool = "invalid"
	}
	return observability.Summary{Stage: stats.TurnStage, LLMCalls: stats.LLMCalls, JevCalls: stats.JevCalls, JevErrors: stats.JevErrors, LLMUsageMissing: stats.LLMUsageMissing, JevUsageMissing: stats.JevUsageMissing, FastPath: stats.JevFastPath, FastReason: stats.JevFastPathReason, Intent: stats.JevIntent, IntentConfidence: stats.JevIntentConfidence, Pending: pending,
		JevEnabled: stats.JevEnabled, JevBlocked: stats.JevBlocked, JevShortCircuit: stats.JevShortCircuit, RouteShape: stats.JevRouteShape, ShapeConfidence: stats.JevShapeConfidence, LegitProbability: stats.JevLegitProbability, RiskScore: stats.JevRiskScore, RiskConfidence: stats.JevRiskConfidence, FastPathEligible: stats.JevFastPathEligible, FastPathTool: tool}
}

// ServeHTTP POST /chat：body {session_id?, message, tenant_id?}。
//
// 两种身份（都从「执行层」解析，LLM 永远无法覆盖 tenant）：
//  1. 租户自助：Authorization: Bearer <租户 key> → billing ValidateAPIKey 派生 tenant；
//  2. 管理面板：gateway 已用 AdminSession 校验过管理员登录态，转发时带内部共享密钥头
//     X-Agent-Internal + X-Agent-Tenant（管理员以某个租户身份代为操作，默认租户由 gateway 决定）。
//     内部头必须匹配 AGENT_INTERNAL_TOKEN，否则一律按未授权处理——防止直接打 :9105 伪造管理员。
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/actions":
		h.handleAction(w, r)
		return
	case "/tasks":
		h.handleTasks(w, r)
		return
	}
	stats := &TurnTelemetry{JevEnabled: h.jev != nil && h.usesJevTurn(), Runtime: h.runtimeMetadata(), TurnStage: "request"}
	tw := &telemetryWriter{ResponseWriter: w, stats: stats, started: time.Now(), status: 200}
	w = tw
	ctx := context.WithValue(r.Context(), telemetryKey{}, stats)
	ctx, observedTurn := h.observer.StartTurn(ctx, string(h.RoutingMode()))
	stats.LangfuseTraceID = observedTurn.TraceID()
	defer func() {
		observedTurn.End(tw.status, h.observabilitySummary(stats, tw.pending))
	}()

	var req struct {
		SessionID string `json:"session_id"`
		Message   string `json:"message"`
		TenantID  uint64 `json:"tenant_id"` // 仅管理面板路径生效（管理员切换目标租户）
		Stream    bool   `json:"stream"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		h.writeErrForRequest(w, r, http.StatusBadRequest, "bad json body")
		return
	}

	identity, ok := h.resolveIdentity(w, r, req.TenantID)
	if !ok {
		return
	}
	ctx = withRequestIdentity(ctx, identity)
	tenantID, apiKeyID := identity.TenantID, identity.APIKeyID

	ctx = h.attachCommerceRuntime(ctx, r, identity)

	req.Message = strings.TrimSpace(req.Message)
	if req.Message == "" {
		writeErrForContext(ctx, w, http.StatusBadRequest, "message 不能为空")
		return
	}
	if req.SessionID == "" {
		req.SessionID = newSessionID()
	} else if utf8.RuneCountInString(req.SessionID) > 64 {
		writeErrForContext(ctx, w, http.StatusBadRequest, "session_id 长度不能超过 64 个字符")
		return
	}
	observedTurn.BindIdentity(tenantID, req.SessionID)
	observedTurn.Input(req.Message)
	stats.TurnStage = "session"
	if err := h.st.RecordSession(ctx, req.SessionID, tenantID, apiKeyID, identity.ActorSubjectID); err != nil {
		h.log.Error("record session", "err", err)
		if errors.Is(err, store.ErrSessionTenantMismatch) {
			writeErrForContext(ctx, w, http.StatusForbidden, "无权访问该客服会话")
		} else {
			writeErrForContext(ctx, w, http.StatusServiceUnavailable, "会话服务暂不可用")
		}
		return
	}
	unlock, lockErr := h.lockSession(ctx, req.SessionID)
	if lockErr != nil {
		if errors.Is(lockErr, errSessionBusy) || errors.Is(lockErr, context.Canceled) || errors.Is(lockErr, context.DeadlineExceeded) {
			writeErrForContext(ctx, w, http.StatusConflict, "会话正在处理中，请稍后重试")
			return
		}
		writeJSONForRequest(ctx, w, http.StatusInternalServerError, chatResponseBodyForRequest(
			ctx, stats, req.SessionID, &session{}, map[string]any{
				"error": "session 读取失败",
				"trace": nil,
			}))
		return
	}
	defer unlock()

	ses, err := h.loadSession(ctx, req.SessionID)
	if err != nil {
		writeJSONForRequest(ctx, w, http.StatusInternalServerError, chatResponseBodyForRequest(
			ctx, stats, req.SessionID, &session{}, map[string]any{
				"error": "session 读取失败",
				"trace": nil,
			}))
		return
	}

	var sse *sseWriter
	var citationFilter *citationStreamFilter
	if req.Stream || acceptsEventStream(r) {
		sse = newSSEWriter(w)
		if err := sse.start(); err != nil {
			return
		}
		_ = sse.event("meta", map[string]any{"session_id": req.SessionID})
		citationFilter = &citationStreamFilter{enabled: isBrowserUserTurn(ctx)}
		ctx = withDeltaEmitter(ctx, func(delta string) error {
			if delta == "" {
				return nil
			}
			if citationFilter.enabled {
				delta = citationFilter.Push(delta)
			}
			if delta == "" {
				return nil
			}
			return sse.event("delta", map[string]any{"delta": delta})
		})
		ctx = withTaskEmitter(ctx, func(task taskSnapshot) error {
			return sse.event("task", taskEventPayload(req.SessionID, task))
		})
	}

	stats.TurnStage = "process"
	reply, trace, err := h.process(ctx, req.SessionID, tenantID, req.Message, ses)
	observedTurn.Output(reply)
	observedTurn.Error(err)
	if isBrowserUserTurn(ctx) {
		reply = browserVisibleReply(reply)
		scrubBrowserReplyHistory(ses)
	}
	// 成功也必须落盘：写工具挂起的 pending_action、多轮历史都在这。
	// 只在错误时保存会导致确认流程在下一请求丢失（挂起状态没了）。
	if saveErr := h.saveSession(ctx, req.SessionID, ses); saveErr != nil {
		h.log.Error("save session", "err", saveErr)
		if err == nil {
			err = fmt.Errorf("会话状态保存失败：%w", saveErr)
		}
	}
	if err != nil {
		// 必须记日志：这条路径把内部错误直接透出成 500，
		// 若不记录，排查时只能看到客户端报错，agent 侧毫无线索。
		h.log.Error("process failed",
			"sid", req.SessionID, "tenant", tenantID,
			"msg", truncate(req.Message, 60), "err", err)
		errorBody := err.Error()
		if isBrowserUserTurn(ctx) {
			errorBody = "服务暂不可用，请稍后重试。"
		}
		if sse != nil {
			h.finishSSE(ctx, sse, citationFilter, w, stats, http.StatusInternalServerError, req.SessionID, ses, map[string]any{
				"error": errorBody,
				"trace": trace,
			})
			return
		}
		writeJSONForRequest(ctx, w, http.StatusInternalServerError, chatResponseBodyForRequest(ctx, stats, req.SessionID, ses, map[string]any{
			"error": errorBody,
			"trace": trace,
		}))
		return
	}

	if archiveErr := h.archiveTurn(req.SessionID, tenantID, identity.ActorSubjectID, req.Message, reply); archiveErr != nil {
		h.log.Error("archive messages", "sid", req.SessionID, "err", archiveErr)
	}
	if sse != nil {
		h.finishSSE(ctx, sse, citationFilter, w, stats, http.StatusOK, req.SessionID, ses, map[string]any{
			"reply": reply,
			"trace": trace,
		})
		return
	}
	writeJSONForRequest(ctx, w, http.StatusOK, chatResponseBodyForRequest(ctx, stats, req.SessionID, ses, map[string]any{
		"reply": reply,
		"trace": trace,
	}))
}

// archiveTurn appends the completed user/assistant pair to MySQL. The Redis
// session remains the hot window; archive failures are logged without failing
// the already-computed reply.
func (h *Handler) archiveTurn(sessionID string, tenantID uint64, actor, userMsg, reply string) error {
	if h.st == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return h.st.AppendAgentMessages(ctx, sessionID, tenantID, actor, []store.AgentMessageEntry{
		{Role: store.MessageRoleUser, Content: userMsg},
		{Role: store.MessageRoleAssistant, Content: reply},
	})
}

// finishSSE flushes any held citation fragment and sends the terminal done
// envelope. The done payload matches the non-stream chat response body.
func (h *Handler) finishSSE(ctx context.Context, sse *sseWriter, filter *citationStreamFilter, w http.ResponseWriter, stats *TurnTelemetry, code int, sessionID string, ses *session, fields map[string]any) {
	if filter != nil {
		if tail := filter.Flush(); tail != "" {
			_ = sse.event("delta", map[string]any{"delta": tail})
		}
	}
	stats.TotalLatencyMS = float64(time.Since(streamStartTime(w)).Milliseconds())
	if tw, ok := w.(*telemetryWriter); ok {
		tw.status = code
		tw.pending = len(ses.pendingList()) > 0
	}
	body := chatResponseBodyForRequest(ctx, stats, sessionID, ses, fields)
	_ = sse.event("done", body)
}

func streamStartTime(w http.ResponseWriter) time.Time {
	if tw, ok := w.(*telemetryWriter); ok {
		return tw.started
	}
	return time.Now()
}

// resolveIdentity 解析请求身份，返回 requestIdentity；不 ok 时已写响应。
//
// 身份路径：
//  1. 管理面板：必须带 gateway 注入的内部共享密钥头，tenant 由 gateway 指定；
//  2. Keycloak 浏览器 JWT：本地验签后取 sub；可选 X-Agent-Workspace-ID 是候选
//     workspace，必须向 Billing 校验有效成员关系与角色能力；
//  3. 租户 API key：Billing ValidateAPIKey 派生 workspace 与签发主体。
func (h *Handler) resolveIdentity(w http.ResponseWriter, r *http.Request, wantTenant uint64) (requestIdentity, bool) {
	// ---- 1) 管理面板路径（gateway 已校验管理员登录态） ----
	if h.internalToken != "" && subtleEqual(r.Header.Get("X-Agent-Internal"), h.internalToken) {
		tid := uint64(0)
		if v := strings.TrimSpace(r.Header.Get("X-Agent-Tenant")); v != "" {
			if n, err := strconv.ParseUint(v, 10, 64); err == nil {
				tid = n
			}
		}
		if wantTenant > 0 {
			tid = wantTenant
		}
		if tid == 0 {
			tid = h.defaultTenant
		}
		if tid == 0 {
			h.writeErrForRequest(w, r, http.StatusBadRequest, "管理员会话缺少目标租户（请选择租户）")
			return requestIdentity{}, false
		}
		return requestIdentity{TenantID: tid, Source: "agent_admin", ActorSubjectID: strings.TrimSpace(r.Header.Get("X-Agent-Subject"))}, true
	}

	// ---- 2) Keycloak 浏览器 JWT（或开放本地模式） ----
	if h.openAuth && !apiKeyCredential(r) {
		return h.browserIdentity(w, r, requestIdentity{
			ActorSubjectID: authcontext.LocalSubjectID,
			Source:         "browser",
			Local:          true,
		})
	}
	if token, ok := jwtBearer(r); ok {
		if h.jwtVerifier == nil {
			h.writeErrForRequest(w, r, http.StatusUnauthorized, "jwt authentication unavailable")
			return requestIdentity{}, false
		}
		principal, err := h.jwtVerifier.Verify(r.Context(), token)
		if err != nil || principal.SubjectID == "" || principal.ServiceAccount {
			h.writeErrForRequest(w, r, http.StatusUnauthorized, "invalid token")
			return requestIdentity{}, false
		}
		return h.browserIdentity(w, r, requestIdentity{
			ActorSubjectID: principal.SubjectID,
			Source:         "browser",
			JWT:            true,
			BearerToken:    token,
		})
	}

	// ---- 3) 租户 key 路径 ----
	key := extractKey(r)
	if key == "" {
		h.writeErrForRequest(w, r, http.StatusUnauthorized, "missing api key（请带租户 API key）")
		return requestIdentity{}, false
	}
	sum := sha256.Sum256([]byte(key))
	authCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	resp, err := h.billing.ValidateAPIKey(authCtx, hex.EncodeToString(sum[:]))
	if err != nil {
		h.log.Error("agent auth validate", "err", err)
		h.writeErrForRequest(w, r, http.StatusServiceUnavailable, "billing 鉴权服务不可用")
		return requestIdentity{}, false
	}
	if resp == nil || !resp.Valid {
		h.writeErrForRequest(w, r, http.StatusUnauthorized, "invalid api key")
		return requestIdentity{}, false
	}
	return requestIdentity{
		TenantID:       uint64(resp.TenantId),
		APIKeyID:       uint64(resp.ApiKeyId),
		ActorSubjectID: resp.CreatedBySubjectId,
		Source:         "api_key",
	}, true
}

// apiKeyCredential reports whether the request carries a non-JWT API key,
// which keeps the tenant API-key path working even when browser auth is open.
func apiKeyCredential(r *http.Request) bool {
	if extractKey(r) == "" {
		return false
	}
	_, isJWT := jwtBearer(r)
	return !isJWT
}

// browserIdentity validates the optional workspace header and returns the
// browser request identity unmodified when no workspace was selected.
func (h *Handler) browserIdentity(w http.ResponseWriter, r *http.Request, identity requestIdentity) (requestIdentity, bool) {
	if ws := strings.TrimSpace(r.Header.Get("X-Agent-Workspace-ID")); ws != "" {
		workspaceID, err := strconv.ParseUint(ws, 10, 64)
		if err != nil || workspaceID == 0 {
			h.writeErrForRequest(w, r, http.StatusBadRequest, "invalid workspace id")
			return requestIdentity{}, false
		}
		if h.tb == nil || h.tb.admin == nil {
			h.writeErrForRequest(w, r, http.StatusServiceUnavailable, "workspace authorization unavailable")
			return requestIdentity{}, false
		}
		access, err := h.tb.admin.WorkspaceAccess(r.Context(), workspaceID, identity.ActorSubjectID)
		if err != nil {
			if errors.Is(err, errWorkspaceAuthorizationUnavailable) {
				h.writeErrForRequest(w, r, http.StatusServiceUnavailable, "workspace authorization unavailable")
			} else {
				h.writeErrForRequest(w, r, http.StatusForbidden, "工作空间不可用或无权访问")
			}
			return requestIdentity{}, false
		}
		if !access.CanUseAI {
			h.writeErrForRequest(w, r, http.StatusForbidden, "当前工作空间角色不能使用 AI")
			return requestIdentity{}, false
		}
		identity.TenantID = workspaceID
		identity.WorkspaceAccess = access
	}
	return identity, true
}

// jwtBearer extracts a Bearer JWT shape from Authorization. API keys fall
// through to extractKey instead.
func jwtBearer(r *http.Request) (string, bool) {
	header := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return "", false
	}
	token := strings.TrimSpace(header[len(prefix):])
	if strings.Count(token, ".") != 2 || !strings.HasPrefix(token, "eyJ") {
		return "", false
	}
	return token, true
}

// subtleEqual 常数时间比较（避免共享密钥被时序侧信道爆破）。
func subtleEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func previewOf(p *pendingAction) string {
	if p == nil {
		return ""
	}
	return p.Preview
}
func toolOf(p *pendingAction) string {
	if p == nil {
		return ""
	}
	return p.Tool
}

// pendingActionView is the public pending-action shape returned to clients.
// Internal binding fields (confirmation token, idempotency key, tenant) never
// leave the server; nil means no action is pending.
func pendingActionView(p *pendingAction) map[string]any {
	if p == nil {
		return nil
	}
	args := p.Args
	if args == nil {
		args = map[string]any{}
	}
	view := map[string]any{
		"tool":    p.Tool,
		"args":    args,
		"preview": p.Preview,
	}
	if p.ExpiresAt != nil {
		view["expires_at"] = p.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return view
}

// chatResponseBody builds the shared chat response envelope so success and
// process-error responses carry the same pending-action fields.
func chatResponseBody(stats *TurnTelemetry, sessionID string, ses *session, fields map[string]any) map[string]any {
	pending := activePendingView(ses)
	var pendingList []*pendingAction
	var tasks []taskSnapshot
	if ses != nil {
		pendingList = ses.pendingList()
		tasks = ses.Tasks
	}
	body := map[string]any{
		"telemetry":       stats,
		"session_id":      sessionID,
		"pending_confirm": len(pendingList) > 0,
		"pending_preview": previewOf(pending),
		"pending_tool":    toolOf(pending),
		"pending_action":  pendingActionView(pending),
		"pending_actions": pendingActionsView(pendingList),
		"tasks":           taskSnapshotsView(tasks),
	}
	for key, value := range fields {
		body[key] = value
	}
	return body
}

// chatResponseBodyForRequest keeps the final result and pending confirmation
// for ordinary browser pages, while admin/legacy callers keep diagnostics.
func chatResponseBodyForRequest(ctx context.Context, stats *TurnTelemetry, sessionID string, ses *session, fields map[string]any) map[string]any {
	body := chatResponseBody(stats, sessionID, ses, fields)
	if isBrowserUserTurn(ctx) {
		delete(body, "trace")
		delete(body, "telemetry")
	}
	return body
}

// process 处理一条用户消息，返回答复 + 本次工具 trace。
func (h *Handler) process(ctx context.Context, sessionID string, tenantID uint64, userMsg string, ses *session) (string, []traceItem, error) {
	ses.History = append(ses.History, Message{Role: "user", Content: userMsg})
	ses.normalizePending()
	h.recoverInterruptedActions(ctx, sessionID, tenantID, ses)
	h.ensurePendingTaskSnapshots(ctx, sessionID, tenantID, ses)

	// 商城预览过期由服务端判定：清掉挂起项并审计，绝不执行过期操作。
	if expired, stopReply := h.expirePendingActions(ctx, sessionID, tenantID, ses, userMsg, time.Now()); len(expired) > 0 {
		if stopReply != "" {
			return stopReply, nil, nil
		}
	}

	pendingList := ses.pendingList()
	// 有挂起的写操作 → 先判定确认/取消（不依赖 LLM：完整词句匹配，避免幻觉误触发）。
	if len(pendingList) > 0 {
		switch classifyConfirmation(userMsg) {
		case -1: // 取消
			if len(pendingList) > 1 {
				reply := "当前有多个待确认操作，请在操作卡片中选择要取消的一项。"
				ses.History = append(ses.History, Message{Role: "assistant", Content: reply})
				return reply, nil, nil
			}
			pa := pendingList[0]
			ensureActionMetadata(pa)
			cancelReply := "好的，已取消本次操作，没有做任何改动。"
			if pa.RemoteAgent != "" {
				result, err := h.decideSubagentAction(ctx, sessionID, tenantID, pa.RemoteAgent, pa.ActionID, "cancel", false, 0)
				if err != nil || result == nil || result.State != actionStatusCancelled || result.ErrorCode != "" {
					reply := "取消没有完成，请稍后在操作卡片中重试。"
					if result != nil && strings.TrimSpace(result.StatusMessage) != "" {
						reply = result.StatusMessage
					}
					ses.History = append(ses.History, Message{Role: "assistant", Content: reply})
					return reply, nil, nil
				}
				if msg := strings.TrimSpace(result.StatusMessage); msg != "" {
					cancelReply = msg
				}
			}
			ses.removePendingPtr(pa)
			pa.Status = actionStatusCancelled
			pa.Retryable = false
			pa.UpdatedAt = actionNowPtr()
			h.updateActionTask(ctx, sessionID, tenantID, ses, pa, actionStatusCancelled, "", "", false)
			h.recordActionEvent(ctx, sessionID, tenantID, pa, "card.cancelled", actionStatusCancelled, nil)
			h.audit(ctx, sessionID, tenantID, "cancel_confirmation", pa.Args, false, pa.Preview, "cancelled", "cancelled")
			ses.History = append(ses.History, Message{Role: "assistant", Content: cancelReply})
			return cancelReply, nil, nil
		case 1: // 确认 → 执行
			if len(pendingList) > 1 {
				reply := "当前有多个待确认操作，请在操作卡片中逐项确认或取消。"
				ses.History = append(ses.History, Message{Role: "assistant", Content: reply})
				return reply, nil, nil
			}
			pa := pendingList[0]
			ensureActionMetadata(pa)
			if pa.Status == actionStatusPaused {
				reply := "该操作已暂停，请在操作卡片中恢复后再确认。"
				ses.History = append(ses.History, Message{Role: "assistant", Content: reply})
				return reply, nil, nil
			}
			if requiresSecondaryConfirmation(pa) {
				reply := "该操作不可逆，请点击确认卡片并完成二次确认后再执行。"
				ses.History = append(ses.History, Message{Role: "assistant", Content: reply})
				return reply, nil, nil
			}
			h.recordActionEvent(ctx, sessionID, tenantID, pa, "card.confirmed", pa.Status, map[string]any{"decision_source": "chat"})
			if pa.Status == actionStatusFailed {
				h.recordActionEvent(ctx, sessionID, tenantID, pa, "action.retry_requested", pa.Status, map[string]any{"decision_source": "chat"})
			}
			reply, trace := h.executePendingAction(ctx, sessionID, tenantID, ses, pa, "confirm", false, 0)
			ses.History = append(ses.History, Message{Role: "assistant", Content: reply})
			return reply, []traceItem{trace}, nil
		}
		// other：保留挂起状态，继续正常对话（LLM 会提醒还有待确认操作）
	}

	// A bare confirmation cannot authorize or create a new proposal without
	// pending state. Complete phrase matching keeps compound applications routed.
	if len(pendingList) == 0 && classifyConfirmation(userMsg) == 1 {
		reply := "当前没有待确认操作，没有执行任何改动。若需办理，请重新提出申请。"
		ses.History = append(ses.History, Message{Role: "assistant", Content: reply})
		return reply, nil, nil
	}

	// P3 每轮统一前置判定：一次 JEV 请求拿到「意图 + 合法性 + 风险」及置信度，
	// 再按分层策略决定后续 —— 高置信高风险直接拦下（不调 LLM、不碰工具），
	// 中等可疑放行但警告+强制确认，正常则注入意图预判提示帮 LLM 一次选对工具。
	// JEV 未接入或调用失败时静默退回原行为，绝不因判断引擎故障阻塞业务。
	v := h.evaluateTurn(ctx, userMsg, ses)
	if v.Block {
		if stats := turnTelemetry(ctx); stats != nil {
			stats.JevBlocked = true
			stats.JevShortCircuit = true
		}
		reply := v.BlockReply
		if reply == "" {
			reply = "抱歉，这个请求我不能执行。它未通过安全校验，可能存在越权或异常操作的风险。" +
				"如果你确实需要办理，请联系人工客服核实。"
		}
		h.audit(ctx, sessionID, tenantID, "jev_block", map[string]any{"message": userMsg}, false, "", v.Reason, "blocked",
			guardJSON("jev", "block", v.Reason, map[string]any{
				"legit": round2(v.LegitProb), "risk": round2(v.RiskScore),
				"risk_conf": round2(v.RiskConf), "intent": v.Intent,
			}))
		ses.History = append(ses.History, Message{Role: "assistant", Content: reply})
		return reply, nil, nil
	}
	if reply, handled := h.refuseOffTopic(ctx, sessionID, tenantID, ses, v); handled {
		return reply, nil, nil
	}

	if reply, trace, handled, err := h.tryJevFastPath(ctx, sessionID, tenantID, userMsg, ses, v); handled {
		return reply, trace, err
	}

	reply, trace, err := h.llmLoop(ctx, sessionID, tenantID, v, ses)
	if err != nil {
		return "", trace, err
	}
	return sanitizeReply(reply), trace, nil
}

// round2 保留两位小数（审计可读性）。
func round2(f float64) float64 {
	return float64(int(f*100+0.5)) / 100
}

// browserCitationPattern removes knowledge-base reference markers from replies
// shown on ordinary user pages. Admins receive the full reply with citations.
var browserCitationPattern = regexp.MustCompile(`\s*[\[【]KB-\d+(?::\d+)?[\]】]`)

func isBrowserUserTurn(ctx context.Context) bool {
	identity, ok := requestIdentityFrom(ctx)
	return ok && identity.Source == "browser"
}

func browserVisibleReply(reply string) string {
	return strings.TrimSpace(browserCitationPattern.ReplaceAllString(reply, ""))
}

func scrubBrowserReplyHistory(ses *session) {
	if ses == nil || len(ses.History) == 0 {
		return
	}
	last := len(ses.History) - 1
	if ses.History[last].Role == "assistant" {
		ses.History[last].Content = browserVisibleReply(ses.History[last].Content)
	}
}

// sanitizeReply 防御性清洗：剔除独占「⚙ 工具名」行、压缩连续空行（M9 输出格式修复的后备）。
// 正常 LLM 遵循 prompt 规则不会产生这些；这里兜底偶发回显工具调用痕迹。
func sanitizeReply(s string) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if isGearToolLine(t) {
			continue
		}
		if t == "" && len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
			continue // 压缩连续空行
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func isGearToolLine(t string) bool {
	if !strings.HasPrefix(t, "⚙") {
		return false
	}
	for _, n := range []string{"get_balance", "get_consumption", "get_recent_bills", "list_models", "list_plans", "get_my_subscription", "recharge", "refund", "subscribe_plan", "change_plan", "cancel_subscription", "search_products", "compare_products", "get_order", "get_after_sale", "get_coupons", "add_to_cart", "batch_add_to_cart", "request_after_sale"} {
		if strings.Contains(t, n) {
			return true
		}
	}
	return false
}

// llmLoop 标准 function-calling 循环：读工具即时执行并回填，写工具算预览挂起等确认。
// 每轮最多 5 次工具迭代，防 LLM 死循环。v 为 JEV 前置判定（含提示行与警告标记）。
func (h *Handler) llmLoop(ctx context.Context, sessionID string, tenantID uint64, v jevVerdict, ses *session) (string, []traceItem, error) {
	var trace []traceItem
	ctx = h.prefetchKnowledge(ctx, lastUserMsg(ses))
	pending := ses.PendingAction
	// Request-local only: current-balance queries in a later turn must hit billing again.
	readResults := map[string]string{}
	readReuses := map[string]int{}
	repair := ""
	repaired := false

	for iter := 0; iter < 5; iter++ {
		messages := buildMessages(ses, pending, v, h.effectiveSystemPrompt())
		if commercePrompt := h.commercePrompt(ctx); commercePrompt != "" {
			messages[0].Content += "\n\n" + commercePrompt
		}
		if channelPrompt := replyChannelPrompt(ctx, h.knowledgeActive()); channelPrompt != "" {
			messages[0].Content += "\n\n" + channelPrompt
		}
		if repair != "" {
			messages[0].Content += "\n【纠正】" + repair
		}
		messages = h.knowledgeMessages(ctx, messages)
		// 计时：多轮 loop 的耗时排查全靠这个（"总耗时 300s 但上游每次只要 2s"，
		// 没有每轮计时就只能猜）。
		t0 := time.Now()
		msg, err := h.chatModel(ctx, messages, h.availableTools(ctx))
		elapsed := time.Since(t0)
		if elapsed > 10*time.Second || err != nil {
			h.log.Info("llm turn", "sid", sessionID, "iter", iter,
				"ms", elapsed.Milliseconds(), "msgs", len(messages), "err", err)
		}
		if err != nil {
			return "", trace, err
		}
		if len(msg.ToolCalls) == 0 {
			reason := replyRepairReason(msg.Content, lastUserMsg(ses), ses.PendingAction)
			missingCashRead := h.cashBalanceClaimNeedsRead(msg.Content, trace)
			if missingCashRead {
				reason = "本轮尚无成功的现金余额读取，不能沿用历史金额。需要现金余额时调用余额读工具，拿到本轮结果后再回答；无法读取就说明限制，不输出余额数值。"
			}
			if reason != "" {
				if !repaired && iter < 4 {
					repaired, repair = true, reason
					if stats := turnTelemetry(ctx); stats != nil {
						stats.ReplyRepairs++
					}
					continue
				}
				if missingCashRead {
					if repaired {
						if reply, read, recovered := h.recoverCashRead(ctx, sessionID, tenantID, lastUserMsg(ses), ses.PendingAction, trace); recovered {
							ses.History = append(ses.History, Message{Role: "assistant", Content: reply})
							return reply, append(trace, read), nil
						}
					}
					msg.Content = "本轮未能核实当前现金余额，请稍后重新查询。"
				} else {
					msg.Content = "目前没有生成可确认的操作，也没有执行改动。请核对办理事项及参数后重试。"
				}
			}
			ses.History = append(ses.History, *msg)
			return msg.Content, trace, nil
		}

		// 只保留**第一个**工具调用，其余丢弃。
		//
		// 为什么必须这样（实测定位，不是优化而是规避上游缺陷）：
		// 当历史里出现「assistant 一次发起 ≥2 个 tool_use + user 回填对应 tool_result」
		// 时，上游 deepseek-v4.1-flash 会陷入超长推理 —— 单请求耗时直接顶到
		// 300s 超时（max_tokens 从 4096 一路加到 32768 都被思考吃光）。
		// 二分验证：
		//   1 个 tool_use 回填 → 1.8~3.6s 正常
		//   2 个 tool_use 回填 → 75s+ 超时（无论 system 长短、工具多少、结果多短）
		// 在 prompt 里加"一次只调一个工具"的约束**无效** —— 触发点是已回填的历史，
		// 不是模型接下来打算怎么做。所以只能在实现层限制。
		//
		// 副作用很小：模型每轮少拿一个结果，下一轮会继续调它需要的工具
		//（loop 上限 5 轮足够覆盖），最终质量不受影响，只是多一次往返。
		//
		// 注意：assistant 消息与 tool 结果必须严格配对（缺配对上游会 400），
		// 所以裁剪 tool_calls 的同时也必须裁掉对应的 tool 消息 —— 这里通过
		// 只遍历首个 tc 自然实现（toolResults 只会有 1 条）。
		parallelContent := ""
		if len(msg.ToolCalls) > 1 && h.subagentsEnabled && h.subagents != nil {
			if calls, ok := h.parallelReadCalls(ctx, msg.ToolCalls); ok {
				merged, allFailed := h.runParallelReadTools(ctx, sessionID, tenantID, calls, &trace)
				if allFailed {
					ses.History = append(ses.History, Message{Role: "assistant", Content: subagentUnavailableReply})
					return subagentUnavailableReply, trace, nil
				}
				parallelContent = merged
				msg.ToolCalls = msg.ToolCalls[:1]
			}
		}
		if len(msg.ToolCalls) > 1 {
			h.log.Info("trim multi tool_calls", "sid", sessionID, "iter", iter,
				"got", len(msg.ToolCalls), "keep", msg.ToolCalls[0].Function.Name,
				"dropped", len(msg.ToolCalls)-1)
			msg.ToolCalls = msg.ToolCalls[:1]
		}

		// 该轮有工具调用：逐条执行。注意 assistant tool_calls 消息只能整条入历史一次，
		// 且必须与每条 tool_call_id 的响应配对（DeepSeek 校验：tool_calls 后每个 id 都有 tool 消息，
		// 缺失/错位会 400）。所以先把结果收集起来，最后一次性配对写入。
		var toolResults []Message
		pendingReply := ""
		for _, tc := range msg.ToolCalls {
			name := tc.Function.Name
			var args map[string]any
			if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil || args == nil {
				args = map[string]any{}
			}
			if parallelContent != "" {
				toolResults = append(toolResults, Message{Role: "tool", ToolCallID: tc.ID, Content: parallelContent})
				continue
			}

			if h.subagentsEnabled && h.subagents != nil {
				if agentID, skillID, ok := h.subagents.ToolTarget(name); ok {
					skill, _ := h.subagents.skillDefinition(agentID, skillID)
					if isBillingTool(skill.ReplacesLocalTool) && !h.billingRemoteToolAllowed(ctx, skill.ReplacesLocalTool) {
						result := "错误：当前对话中没有启用该工具"
						h.audit(ctx, sessionID, tenantID, name, args, false, "", result, "failure")
						trace = append(trace, traceItem{Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(args), Result: result, Phase: "subagent", Outcome: "failure"})
						toolResults = append(toolResults, Message{Role: "tool", ToolCallID: tc.ID, Content: result})
						continue
					}
					var outcome subagentToolOutcome
					if isSubagentWriteSkill(skill) {
						outcome = h.runSubagentWritePreview(ctx, sessionID, tenantID, ses, tc, args, name, agentID, skillID, msg.Content, &trace)
					} else {
						outcome = h.runSubagentTool(ctx, sessionID, tenantID, tc, args, name, agentID, skillID, &trace)
					}
					if outcome.reply != "" {
						ses.History = append(ses.History, Message{Role: "assistant", Content: outcome.reply})
						return outcome.reply, trace, nil
					}
					toolResults = append(toolResults, Message{Role: "tool", ToolCallID: tc.ID, Content: outcome.toolResult})
					continue
				}
				if h.subagents.HasLocalReplacement(name) {
					result := h.blockReplacedLocalTool(ctx, sessionID, tenantID, tc, args, name, &trace)
					toolResults = append(toolResults, Message{Role: "tool", ToolCallID: tc.ID, Content: result})
					continue
				}
			}

			if isCommerceReadTool(name) {
				readKey := name + ":" + jsonString(args)
				if result, repeated := readResults[readKey]; repeated {
					if readReuses[readKey] == 0 {
						readReuses[readKey]++
						toolResults = append(toolResults, Message{Role: "tool", ToolCallID: tc.ID, Content: result})
						continue
					}
					reply := sanitizeReply(result)
					ses.History = append(ses.History, Message{Role: "assistant", Content: reply})
					return reply, trace, nil
				}
				started := time.Now()
				var result string
				var err error
				if runtime := commerceRuntimeFrom(ctx); runtime == nil {
					err = errCommerceUnavailable
				} else {
					result, err = runCommerceRead(ctx, runtime, name, args)
				}
				outcome := "success"
				if err != nil {
					result = "错误：" + commerceErrorReply(err)
					outcome = "failure"
				}
				h.audit(ctx, sessionID, tenantID, name, args, false, "", result, outcome)
				trace = append(trace, traceItem{Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(args), Confirmed: false, Result: result, Phase: "read", Outcome: outcome, DurationMS: float64(time.Since(started)) / float64(time.Millisecond)})
				readResults[readKey] = result
				toolResults = append(toolResults, Message{Role: "tool", ToolCallID: tc.ID, Content: result})
				continue
			}

			if _, read := readTools[name]; read {
				readKey := name + ":" + jsonString(args)
				if result, repeated := readResults[readKey]; repeated {
					if readReuses[readKey] == 0 {
						// One reuse lets the model continue a composite request without
						// another billing read. Keep the call/result pair valid but do not
						// invent a second executed tool in the trace.
						readReuses[readKey]++
						toolResults = append(toolResults, Message{Role: "tool", ToolCallID: tc.ID, Content: result})
						continue
					}
					// The previous call/result remains paired in history. Do not append an
					// unexecuted call to the trace or let the model spin on the same query.
					reply := sanitizeReply(result)
					if name == "search_platform_knowledge" {
						reply = "已查阅相关平台规则。请具体说明需要了解的事项；账户余额、当前权益和价格需实时查询。"
					}
					ses.History = append(ses.History, Message{Role: "assistant", Content: reply})
					return reply, trace, nil
				}
				started := time.Now()
				result, err := h.runTimedTool(ctx, name, args, tenantID, "")
				outcome := "success"
				if err != nil {
					result = "错误：" + err.Error()
					outcome = "failure"
				}
				h.audit(ctx, sessionID, tenantID, name, args, false, "", result, outcome)
				trace = append(trace, traceItem{Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(args), Confirmed: false, Result: result, Phase: "read", Outcome: outcome, DurationMS: float64(time.Since(started)) / float64(time.Millisecond)})
				readResults[readKey] = result
				toolResults = append(toolResults, Message{Role: "tool", ToolCallID: tc.ID, Content: result})
				continue
			}

			// 写操作：先过 Jev 守门（P3，nil 时直接放行）→ 算预览 + 挂起，回确认文案，本轮结束。
			if clarification := writeProposalClarification(name, lastUserMsg(ses)); clarification != "" {
				ses.History = append(ses.History, Message{Role: "assistant", Content: clarification})
				return clarification, trace, nil
			}
			started := time.Now()
			var preview string
			var commerceToken string
			var resolvedArgs = args
			var expiresAt *time.Time
			var err error
			if isCommerceWriteTool(name) {
				runtime := commerceRuntimeFrom(ctx)
				if runtime == nil {
					err = errCommerceUnavailable
				} else {
					var previewExpiresAt time.Time
					resolvedArgs, preview, commerceToken, previewExpiresAt, err = previewCommerceWrite(ctx, runtime, name, args)
					if err == nil {
						expiresAt = &previewExpiresAt
					}
				}
			} else {
				preview, err = h.previewTimedTool(ctx, name, args, tenantID)
			}
			if err != nil {
				result := "操作不可执行：" + err.Error()
				if isCommerceWriteTool(name) {
					result = "操作不可执行：" + commerceErrorReply(err)
				}
				h.audit(ctx, sessionID, tenantID, name, args, false, "", result, "failure")
				trace = append(trace, traceItem{Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(args), Confirmed: false, Preview: preview, Result: result, Phase: "preview", Outcome: "failure", DurationMS: float64(time.Since(started)) / float64(time.Millisecond)})
				toolResults = append(toolResults, Message{Role: "tool", ToolCallID: tc.ID, Content: result})
				continue
			}
			if h.jev != nil && h.usesJevWriteGuard() {
				allowed, reason := h.guardWrite(ctx, tenantID, name, args, lastUserMsg(ses))
				if !allowed {
					if stats := turnTelemetry(ctx); stats != nil {
						stats.JevBlocked = true
					}
					result := reason
					h.audit(ctx, sessionID, tenantID, name, args, false, preview, result, "blocked",
						fmt.Sprintf(`{"engine":"jev","decision":"block","reason":%q}`, reason))
					trace = append(trace, traceItem{Tool: name, Args: tc.Function.Arguments, Confirmed: false, Preview: preview, Result: result})
					// A guard rejection is terminal for this turn. Another model call
					// must not turn it into a retry or tell the user to confirm a blocked action.
					ses.History = append(ses.History, Message{Role: "assistant", Content: result})
					return result, trace, nil
				}
			}
			oldActive := ses.PendingAction
			hadPending := len(ses.pendingList()) > 0
			pa := h.newPendingAction(name, resolvedArgs, preview, tenantID, commerceToken, expiresAt)
			ses.addPending(pa)
			h.updateActionTask(ctx, sessionID, tenantID, ses, pa, actionStatusPendingConfirmation, "", "", false)
			h.recordActionEvent(ctx, sessionID, tenantID, pa, "card.created", actionStatusPendingConfirmation, map[string]any{
				"subagent":           pa.Subagent,
				"confirmation_level": secondaryConfirmationLevel(pa),
				"irreversible":       requiresSecondaryConfirmation(pa),
			})
			h.audit(ctx, sessionID, tenantID, name, args, false, preview, "pending_confirmation", "pending")
			trace = append(trace, traceItem{Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(args), Confirmed: false, Preview: preview, Result: "等待确认", Phase: "preview", Outcome: "pending", DurationMS: float64(time.Since(started)) / float64(time.Millisecond)})
			// 写操作挂起：不把含 tool_calls 的 assistant 消息写入历史（否则该消息的
			// tool_call_id 没有完整配对，下一轮 LLM 校验会 400）。等确认时单独处理。
			pendingReply = pendingConfirmationReply(pa, oldActive, hadPending)
			explanation := sanitizeReply(msg.Content)
			if name == "recharge" && rechargeCompletion.MatchString(explanation) {
				explanation = "本次仅生成充值预览，尚未执行。"
			}
			if name == "refund_recharge" && refundCompletion.MatchString(explanation) {
				explanation = "本次仅生成退款预览，尚未执行。"
			}
			if h.cashBalanceClaimNeedsRead(explanation, trace) {
				// A preview already exists: preserve its confirmation binding;
				// do not call the model again or repeat the proposed operation.
				explanation = "本轮未能核实当前现金余额。"
			}
			// The shared preview renderer must not drop an accompanying refund
			// question just because the model emitted only a cancel tool call.
			if name == "cancel_subscription" && consultationPatterns["refund_recharge"].MatchString(strings.TrimRight(strings.ToLower(lastUserMsg(ses)), "。？?!！. ")) &&
				(!strings.Contains(explanation, "订单") || !strings.Contains(explanation, "金额")) {
				explanation = "余额退款需提供本人充值订单号或退款金额（元），实际最多退到当前余额；退订不退当期费用。"
			}
			if explanation != "" && !confirmationInvitation.MatchString(explanation) {
				pendingReply = explanation + "\n" + pendingReply
			}
			break
		}

		if pendingReply != "" {
			ses.History = append(ses.History, Message{Role: "assistant", Content: pendingReply})
			return pendingReply, trace, nil
		}
		if len(toolResults) == 0 {
			// 全部 tool_calls 都不可执行（Preview 全报错且无任何结果）。
			return "（无有效操作）", trace, nil
		}
		// 读工具全部执行完：assistant tool_calls 消息一次 + 每条 tool 结果配对，回填后再让 LLM 给结论。
		ses.History = append(ses.History, *msg)
		ses.History = append(ses.History, toolResults...)
	}
	return "（工具循环次数过多，请换一种说法）", trace, nil
}

func pendingConfirmationReply(pa *pendingAction, oldActive *pendingAction, hadPending bool) string {
	if pa == nil {
		return ""
	}
	preview := pa.Preview
	switch {
	case hadPending && oldActive != nil && requiresSecondaryConfirmation(pa):
		return preview + "\n\n已生成新的待确认卡片，该操作不可逆，请在确认卡片中完成二次确认后执行；当前还有待确认操作：" + oldActive.Preview + "。"
	case hadPending && oldActive != nil:
		return preview + "\n\n已生成新的待确认卡片；当前还有待确认操作：" + oldActive.Preview + "。请在操作卡片中确认或取消。"
	case requiresSecondaryConfirmation(pa):
		return preview + "\n\n该操作不可逆，请在确认卡片中完成二次确认后执行，或取消放弃。"
	default:
		return preview + "\n\n请回复「确认」执行，或「取消」放弃。"
	}
}

// buildMessages 组装 LLM 消息：系统提示（含 JEV 判定行 + 挂起确认提醒）+ 会话历史。
//
// JEV 的两类提示行语义不同，都要带进去：
//   - Hint：意图预判（正常请求，帮 LLM 一次选对工具）
//   - Warn：安全提醒（中等可疑，要求谨慎并强制确认）
func buildMessages(ses *session, pending *pendingAction, v jevVerdict, basePrompt ...string) []Message {
	sys := systemPrompt
	if len(basePrompt) > 0 {
		sys = basePrompt[0]
	}
	if v.Warn {
		sys += "\n\n【安全模式】本轮请求的合理性判定偏低，请严格遵守：" +
			"只做用户明确要求的事，涉及资金/合同的操作必须先给出预览并等用户确认，禁止推测执行。"
	}
	if v.Hint != "" {
		sys += "\n\n" + v.Hint
	}
	var pendingList []*pendingAction
	if ses != nil {
		pendingList = ses.pendingList()
	}
	if pending == nil && len(pendingList) > 0 {
		pending = pendingList[0]
	}
	if pending != nil {
		switch {
		case len(pendingList) > 1:
			sys += fmt.Sprintf("\n\n【待确认操作】当前有 %d 个待确认操作，请提醒用户在操作卡片中逐项确认、暂停或取消，不要代为执行、不要编造结果。", len(pendingList))
		case requiresSecondaryConfirmation(pending):
			sys += "\n\n【待确认操作】用户有一个不可逆操作等待二次确认：" + pending.Preview +
				"。请引导用户点击确认卡片完成二次确认，或取消放弃；不要代为执行、不要编造结果。"
		default:
			sys += "\n\n【待确认操作】用户有一个写操作等待确认：" + pending.Preview +
				"。请只引导用户在操作卡片中确认或取消，不要代为执行、不要编造结果。"
		}
	}
	msgs := make([]Message, 0, len(ses.History)+1)
	msgs = append(msgs, Message{Role: "system", Content: sys})
	msgs = append(msgs, trimHistory(ses.History, 24)...)
	return msgs
}

// trimHistory 裁剪会话历史，**保证 tool_use 与 tool_result 配对完整**。
//
// 为什么不能简单地 hist[len-N:]：
// 那会把「assistant 带 tool_calls」和紧随其后的「tool 结果」从中间切开，
// 产生孤儿消息。实测后果很严重 —— 上游遇到不成对的 tool 消息时会陷入
// 超长推理（单请求 130s+，甚至顶到超时）。这在日志里表现为
// "msgs=6 但耗时 132s"，而同样内容配对完整时只要几秒。
//
// 规则：从目标起点向前回退，直到落在一个「安全的边界」——
// 即该条不是 tool 消息，且前一条不是带 tool_calls 的 assistant。
func trimHistory(hist []Message, max int) []Message {
	if len(hist) <= max {
		return hist
	}
	start := len(hist) - max
	// 向前回退，找到不与前面 tool_calls 断裂的位置
	for start > 0 {
		prevIsToolCalls := hist[start-1].Role == "assistant" && len(hist[start-1].ToolCalls) > 0
		if hist[start].Role == "tool" || prevIsToolCalls {
			start--
			continue
		}
		break
	}
	return hist[start:]
}

// audit 写一条审计（读写都记；写操作带确认标记 + 预览）。guard 可空（P3 Jev 决策 JSON）。
func (h *Handler) audit(ctx context.Context, sessionID string, tenantID uint64, tool string, args map[string]any, confirmed bool, preview, result, outcome string, guard ...string) {
	if h.st == nil {
		return
	}
	raw, _ := json.Marshal(args)
	guardStr := ""
	if len(guard) > 0 {
		guardStr = guard[0]
	}
	actor := ""
	if identity, ok := requestIdentityFrom(ctx); ok {
		actor = identity.ActorSubjectID
	}
	if err := h.st.RecordAudit(context.Background(), sessionID, tenantID, tool, string(raw), confirmed, preview, result, outcome, guardStr, actor); err != nil {
		h.log.Error("audit", "tool", tool, "err", err)
	}
}

// ---------- 会话持久（Redis JSON，TTL 30min） ----------

func sessionKey(id string) string { return "agent:session:" + id }

func (h *Handler) loadSession(ctx context.Context, sid string) (*session, error) {
	raw, err := h.rdb.Get(ctx, sessionKey(sid)).Result()
	if err == goredis.Nil {
		return &session{}, nil
	}
	if err != nil {
		return nil, err
	}
	var s session
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		h.log.Error("session corrupt", "sid", sid, "err", err)
		return &session{}, nil
	}
	s.normalizePending()
	return &s, nil
}

func (h *Handler) saveSession(ctx context.Context, sid string, s *session) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return h.rdb.Set(ctx, sessionKey(sid), raw, sessionTTL).Err()
}

// ---------- 确认分类（不依赖 LLM：完整词句匹配） ----------

var (
	confirmKeywords = []string{"确认", "确定", "好的", "可以", "是的", "嗯", "ok", "yes", "yes.", "执行", "没问题"}
	cancelKeywords  = []string{"取消", "算了", "不要", "不用", "放弃", "不了", "no", "stop", "退出"}
)

func classifyConfirmation(text string) int {
	n := strings.ToLower(strings.TrimSpace(text))
	n = strings.TrimRight(n, "。！？!?.,， ")
	for _, k := range cancelKeywords {
		if n == k {
			return -1
		}
	}
	if isPendingCancellation(strings.ToLower(strings.TrimSpace(text))) {
		return -1
	}
	for _, k := range confirmKeywords {
		if n == k {
			return 1
		}
	}
	return 0
}

// isPendingCancellation accepts only complete abort clauses. A business request
// such as “取消订阅”, a negated cancellation, or a mixed request stays with the
// normal conversation path; substring/prefix matches must not clear pending state.
func isPendingCancellation(text string) bool {
	clauses := strings.FieldsFunc(text, func(r rune) bool {
		return strings.ContainsRune("，,。.!！;；\n", r)
	})
	if len(clauses) == 0 {
		return false
	}
	for i, clause := range clauses {
		clause = strings.TrimSpace(clause)
		abort := false
		for _, k := range cancelKeywords {
			abort = abort || clause == k
		}
		for _, verb := range []string{"取消", "放弃", "不执行", "不要执行", "不用执行"} {
			if !strings.HasPrefix(clause, verb) {
				continue
			}
			target := strings.TrimPrefix(clause, verb)
			abort = abort || target == "操作" || target == "这次操作" || target == "本次操作" || target == "当前操作"
			if verb == "不执行" || verb == "不要执行" || verb == "不用执行" {
				abort = abort || target == "" || target == "了"
			}
		}
		// A reason such as “不充值了” is accepted only after an explicit abort
		// clause, never as an independent intent or an arbitrary trailing request.
		if !abort && i > 0 {
			for _, action := range []string{"充值", "退款", "订阅", "换套餐"} {
				abort = abort || clause == "不"+action+"了"
			}
		}
		if !abort {
			return false
		}
	}
	return true
}

// readTools 只读工具集（即时执行，无需确认）。
var readTools = map[string]bool{
	"search_platform_knowledge": true,
	"get_balance":               true,
	"get_consumption":           true,
	"get_recent_bills":          true,
	"list_models":               true,
	"list_plans":                true,
	"get_my_subscription":       true,
}

// ---------- 小工具 ----------

func extractKey(r *http.Request) string {
	const prefix = "Bearer "
	if h := r.Header.Get("Authorization"); len(h) > len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
		return strings.TrimSpace(h[len(prefix):])
	}
	return r.Header.Get("api-key")
}

func newSessionID() string { return "sid_" + randHex(8) }
func newIdemKey(tool string) string {
	return fmt.Sprintf("agent:%s:%d:%s", tool, time.Now().UnixNano(), randHex(4))
}

func jsonString(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	writeJSONResponse(w, code, v, true)
}

func writeJSONForRequest(ctx context.Context, w http.ResponseWriter, code int, v any) {
	writeJSONResponse(w, code, v, !isBrowserUserTurn(ctx))
}

func writeJSONResponse(w http.ResponseWriter, code int, v any, includeTelemetry bool) {
	if tw, ok := w.(*telemetryWriter); ok {
		tw.status = code
		if body, ok := v.(map[string]any); ok {
			tw.pending, _ = body["pending_confirm"].(bool)
		}
		tw.stats.TotalLatencyMS = float64(time.Since(tw.started)) / float64(time.Millisecond)
		if body, ok := v.(map[string]any); ok && includeTelemetry {
			body["telemetry"] = tw.stats
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

type telemetryWriter struct {
	status  int
	pending bool
	http.ResponseWriter
	stats   *TurnTelemetry
	started time.Time
}

func (tw *telemetryWriter) Unwrap() http.ResponseWriter { return tw.ResponseWriter }

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}

// writeErrForRequest writes a pre-identity error without diagnostics for the
// browser JWT surface. Only a matched internal token is treated as admin
// traffic; any other request carrying an Authorization JWT is a browser turn.
func (h *Handler) writeErrForRequest(w http.ResponseWriter, r *http.Request, code int, msg string) {
	includeTelemetry := true
	internal := r != nil && h.internalToken != "" && subtleEqual(r.Header.Get("X-Agent-Internal"), h.internalToken)
	if r != nil && !internal {
		if _, ok := jwtBearer(r); ok {
			includeTelemetry = false
		}
	}
	writeJSONResponse(w, code, map[string]any{"error": msg}, includeTelemetry)
}

func writeErrForContext(ctx context.Context, w http.ResponseWriter, code int, msg string) {
	writeJSONForRequest(ctx, w, code, map[string]any{"error": msg})
}

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/a2a"
	"github.com/frostloom/my-market/pkg/jev"
	"github.com/frostloom/my-market/services/billing/store"
)

type fakeRemoteBilling struct {
	mu                sync.Mutex
	nextID            int
	calls             []string
	callers           []a2a.CallerContext
	decisions         []a2a.ActionDecisionRequest
	actions           map[string]*fakeBillingAction
	executions        int
	failFirstConfirm  bool
	confirmedFailures int
}

type fakeBillingAction struct {
	skill     string
	tool      string
	state     string
	message   string
	level     int
	irrev     bool
	failCount int
}

func newFakeRemoteBilling() *fakeRemoteBilling {
	return &fakeRemoteBilling{actions: map[string]*fakeBillingAction{}}
}

var fakeBillingResultSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"summary"},
	"properties":           map[string]any{"summary": map[string]any{"type": "string"}},
}

var fakeBillingConfirmationSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required": []string{
		"summary", "action_id", "status", "expires_at",
		"cancel_policy", "confirmation_level", "irreversible", "args",
	},
	"properties": map[string]any{
		"summary":            map[string]any{"type": "string"},
		"action_id":          map[string]any{"type": "string"},
		"status":             map[string]any{"type": "string"},
		"expires_at":         map[string]any{"type": "string"},
		"cancel_policy":      map[string]any{"type": "string"},
		"confirmation_level": map[string]any{"type": "integer"},
		"irreversible":       map[string]any{"type": "boolean"},
		"args":               map[string]any{"type": "object", "additionalProperties": true},
	},
}

func fakeBillingCard(baseURL string) a2a.AgentCard {
	empty := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{}}
	read := func(id, tool string, input map[string]any) a2a.Skill {
		return a2a.Skill{
			ID: id, Name: tool, Description: tool, DisplayName: tool, RunningLabel: "正在查询",
			InputSchema: input, OutputSchema: fakeBillingResultSchema, CancelPolicy: "cancellable",
			ConfirmationLevel: 1, ReplacesLocalTool: tool,
		}
	}
	write := func(id, tool string, input map[string]any, level int, irreversible bool) a2a.Skill {
		return a2a.Skill{
			ID: id, Name: tool, Description: tool, DisplayName: tool, RunningLabel: "正在准备",
			InputSchema: input, OutputSchema: fakeBillingConfirmationSchema, CancelPolicy: cancelPolicyBeforeExecute,
			ConfirmationLevel: level, ReplacesLocalTool: tool,
		}
	}
	limitSchema := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"limit": map[string]any{"type": "number"}}}
	vendorSchema := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"vendor": map[string]any{"type": "string"}}}
	rechargeSchema := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"amount_money"}, "properties": map[string]any{"amount_money": map[string]any{"type": "number"}}}
	refundSchema := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"order_no": map[string]any{"type": "string"}, "amount_money": map[string]any{"type": "number"}}}
	planSchema := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"plan_name": map[string]any{"type": "string"}, "plan_id": map[string]any{"type": "number"}}}
	return a2a.AgentCard{
		ProtocolVersion: a2a.ProtocolVersion,
		ID:              "billing",
		Name:            "billing",
		URL:             baseURL,
		Skills: []a2a.Skill{
			read("billing.get_balance", "get_balance", empty),
			read("billing.get_consumption", "get_consumption", empty),
			read("billing.get_recent_bills", "get_recent_bills", limitSchema),
			read("billing.list_models", "list_models", vendorSchema),
			read("billing.list_plans", "list_plans", empty),
			read("billing.get_my_subscription", "get_my_subscription", empty),
			write("billing.recharge", "recharge", rechargeSchema, 1, false),
			write("billing.refund_recharge", "refund_recharge", refundSchema, 2, true),
			write("billing.subscribe_plan", "subscribe_plan", planSchema, 1, false),
			write("billing.change_plan", "change_plan", planSchema, 1, false),
			write("billing.cancel_subscription", "cancel_subscription", empty, 1, false),
		},
	}
}

func (f *fakeRemoteBilling) server(t *testing.T) *httptest.Server {
	t.Helper()
	card := fakeBillingCard("http://subagent.test/a2a/billing")
	handlers := map[string]a2a.SkillHandler{}
	for _, skill := range card.Skills {
		skillID := skill.ID
		localTool := skill.ReplacesLocalTool
		handlers[skillID] = func(ctx context.Context, req a2a.SkillRequest) (a2a.SkillResult, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.calls = append(f.calls, skillID)
			f.callers = append(f.callers, req.Caller)
			if strings.HasPrefix(skillID, "billing.get_") || strings.HasPrefix(skillID, "billing.list_") {
				data, _ := json.Marshal(map[string]any{"summary": fmt.Sprintf("%s 结果：¥100.00", localTool)})
				return a2a.SkillResult{
					State: a2a.TaskCompleted,
					Artifacts: []a2a.Artifact{{
						Name: "billing_result", MIMEType: "application/json", Data: data,
					}},
				}, nil
			}
			f.nextID++
			actionID := fmt.Sprintf("act_billing_%d", f.nextID)
			level := 1
			irreversible := false
			summary := fmt.Sprintf("将执行 %s。", localTool)
			if localTool == "refund_recharge" {
				level, irreversible = 2, true
				summary = "将退款 ¥10：当前可用余额 ¥100.00，实际退款 ¥10.00（最多退到当前余额）。确认后执行。"
			}
			args := map[string]any{}
			_ = json.Unmarshal(req.Input, &args)
			action := &fakeBillingAction{
				skill: skillID, tool: localTool, state: actionStatusPendingConfirmation,
				message: summary, level: level, irrev: irreversible,
			}
			if f.failFirstConfirm && localTool == "refund_recharge" {
				action.failCount = 1
				f.failFirstConfirm = false
			}
			f.actions[actionID] = action
			data, _ := json.Marshal(map[string]any{
				"summary":            summary,
				"action_id":          actionID,
				"status":             actionStatusPendingConfirmation,
				"expires_at":         "",
				"cancel_policy":      cancelPolicyBeforeExecute,
				"confirmation_level": level,
				"irreversible":       irreversible,
				"args":               args,
			})
			return a2a.SkillResult{
				State:         a2a.TaskInputRequired,
				StatusMessage: summary,
				Artifacts: []a2a.Artifact{{
					Name: "billing_confirmation", MIMEType: "application/json", Data: data,
				}},
			}, nil
		}
	}
	server, err := a2a.NewServer("billing", card, a2a.NewMemoryTaskStore(), testA2AControlToken, testA2ASecret(), handlers)
	if err != nil {
		t.Fatalf("new fake billing server: %v", err)
	}
	server.SetActionHandler(func(ctx context.Context, caller a2a.CallerContext, req a2a.ActionDecisionRequest) (a2a.ActionDecisionResult, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.decisions = append(f.decisions, req)
		action := f.actions[req.ActionID]
		if action == nil {
			return a2a.ActionDecisionResult{ActionID: req.ActionID, ErrorCode: a2a.ActionErrorNotFound, StatusMessage: "没有找到对应的待确认操作"}, nil
		}
		switch req.Decision {
		case "confirm":
			if action.irrev && (!req.AcknowledgedIrreversible || req.ConfirmationLevel < action.level) {
				return a2a.ActionDecisionResult{ActionID: req.ActionID, State: action.state, ErrorCode: a2a.ActionErrorConfirmationRequired, StatusMessage: "该操作不可逆，请完成二次确认后再提交"}, nil
			}
			if action.failCount > 0 {
				action.failCount--
				action.state = actionStatusFailed
				f.confirmedFailures++
				return a2a.ActionDecisionResult{ActionID: req.ActionID, State: actionStatusFailed, Retryable: true, StatusMessage: "执行失败：后端暂不可用"}, nil
			}
			action.state = actionStatusSucceeded
			f.executions++
			if action.tool == "refund_recharge" {
				action.message = "退款成功：退回 ¥10.00，当前可用余额 ¥90.00。"
			} else {
				action.message = fmt.Sprintf("%s 已执行。", action.tool)
			}
			return a2a.ActionDecisionResult{ActionID: req.ActionID, State: actionStatusSucceeded, StatusMessage: action.message}, nil
		case "cancel":
			action.state = actionStatusCancelled
			return a2a.ActionDecisionResult{ActionID: req.ActionID, State: actionStatusCancelled, StatusMessage: "好的，已取消本次操作，没有做任何改动。"}, nil
		default:
			return a2a.ActionDecisionResult{ActionID: req.ActionID, State: action.state, ErrorCode: a2a.ActionErrorInvalidState, StatusMessage: "当前状态不支持该决策"}, nil
		}
	})
	mux := http.NewServeMux()
	mux.Handle("/a2a/billing", server.Handler())
	mux.Handle("/a2a/billing/", server.Handler())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func registerFakeRemoteBilling(t *testing.T, ts *httptest.Server) *SubagentRegistry {
	t.Helper()
	registry := NewSubagentRegistry(testA2AControlToken, testA2ASecret())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := registry.Register(ctx, ts.URL+"/a2a/billing"); err != nil {
		t.Fatalf("register fake billing subagent: %v", err)
	}
	return registry
}

func billingToolNamesForTest(tools []Tool) map[string]bool {
	out := map[string]bool{}
	for _, tool := range tools {
		out[tool.Function.Name] = true
	}
	return out
}

func TestBillingSubagentToolsRespectWorkspaceRoles(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	fake := newFakeRemoteBilling()
	ts := fake.server(t)
	h.SetSubagents(true, registerFakeRemoteBilling(t, ts))

	allRemoteReads := []string{
		"subagent__billing__billing_get_balance",
		"subagent__billing__billing_get_consumption",
		"subagent__billing__billing_get_recent_bills",
		"subagent__billing__billing_list_models",
		"subagent__billing__billing_list_plans",
		"subagent__billing__billing_get_my_subscription",
	}
	allRemoteWrites := []string{
		"subagent__billing__billing_recharge",
		"subagent__billing__billing_refund_recharge",
		"subagent__billing__billing_subscribe_plan",
		"subagent__billing__billing_change_plan",
		"subagent__billing__billing_cancel_subscription",
	}
	localTools := []string{
		"get_balance", "get_consumption", "get_recent_bills", "list_models",
		"list_plans", "get_my_subscription", "recharge", "refund_recharge",
		"subscribe_plan", "change_plan", "cancel_subscription",
	}
	ctxFor := func(source string, jwt bool, access *store.WorkspaceAccess) context.Context {
		return withRequestIdentity(context.Background(), requestIdentity{
			TenantID: 42, ActorSubjectID: "member-1", Source: source, JWT: jwt, WorkspaceAccess: access,
		})
	}
	cases := []struct {
		name      string
		ctx       context.Context
		wantReads bool
		wantWrite bool
	}{
		{"legacy api key", context.Background(), true, true},
		{"workspace viewer billing", ctxFor("browser", true, &store.WorkspaceAccess{Role: "owner", CanUseAI: true, CanViewBilling: true}), true, true},
		{"workspace developer", ctxFor("browser", true, &store.WorkspaceAccess{Role: "developer", CanUseAI: true, CanViewBilling: false}), true, false},
		{"plain buyer", ctxFor("browser", true, nil), false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			offered := billingToolNamesForTest(h.availableTools(tc.ctx))
			for _, local := range localTools {
				if offered[local] {
					t.Fatalf("offered local billing tool %q alongside billing subagent", local)
				}
			}
			for _, name := range allRemoteReads {
				if offered[name] != tc.wantReads {
					t.Fatalf("offered[%q] = %v, want %v (tools=%v)", name, offered[name], tc.wantReads, offered)
				}
			}
			for _, name := range allRemoteWrites {
				if offered[name] != tc.wantWrite {
					t.Fatalf("offered[%q] = %v, want %v (tools=%v)", name, offered[name], tc.wantWrite, offered)
				}
			}
		})
	}

	// A direct hallucinated call to a disallowed remote write is rejected before
	// reaching the subagent.
	devCtx := ctxFor("browser", true, &store.WorkspaceAccess{Role: "developer", CanUseAI: true, CanViewBilling: false})
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", "subagent__billing__billing_refund_recharge", `{"amount_money":10}`),
		contentMsg("该操作不可用。"),
	}}
	ses := &session{}
	_, trace, err := h.llmTurnForTest(devCtx, "sid-billing-denied", 42, "退款10元", ses)
	if err != nil {
		t.Fatalf("process remote denied: %v", err)
	}
	if len(trace) != 1 || trace[0].Tool != "subagent__billing__billing_refund_recharge" ||
		!strings.Contains(trace[0].Result, "没有启用该工具") {
		t.Fatalf("trace = %+v", trace)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.calls) != 0 || len(fake.decisions) != 0 {
		t.Fatalf("disallowed remote write reached subagent: calls=%v decisions=%v", fake.calls, fake.decisions)
	}
}

// llmTurnForTest runs the standard LLM loop with a request identity attached.
func (h *Handler) llmTurnForTest(ctx context.Context, sid string, tenant uint64, msg string, ses *session) (string, []traceItem, error) {
	ses.History = append(ses.History, Message{Role: "user", Content: msg})
	return h.llmLoop(ctx, sid, tenant, jevVerdict{}, ses)
}

func TestBillingSubagentReadAndRefundDecisionFlow(t *testing.T) {
	h, _, db, done := newAgentHandler(t)
	defer done()
	fake := newFakeRemoteBilling()
	ts := fake.server(t)
	h.SetSubagents(true, registerFakeRemoteBilling(t, ts))
	ctx := context.Background()

	// Remote billing read completes and forwards the tenant workspace in the
	// signed caller context.
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("read_1", "subagent__billing__billing_get_balance", `{}`),
		contentMsg("当前可用余额 ¥100.00。"),
	}}
	ses := &session{}
	reply, trace, err := h.llmTurnForTest(ctx, "sid-billing-read", 42, "查余额", ses)
	if err != nil || !strings.Contains(reply, "¥100.00") {
		t.Fatalf("read reply=%q err=%v", reply, err)
	}
	if len(trace) != 1 || trace[0].Outcome != "success" || !strings.Contains(trace[0].Result, "get_balance 结果") {
		t.Fatalf("trace = %+v", trace)
	}
	fake.mu.Lock()
	if len(fake.calls) != 1 || fake.calls[0] != "billing.get_balance" || fake.callers[0].WorkspaceID != 42 ||
		fake.callers[0].SessionID != "sid-billing-read" {
		t.Fatalf("billing read calls=%v callers=%+v", fake.calls, fake.callers)
	}
	fake.mu.Unlock()

	// Refund preview produces a bank-grade secondary-confirmation card owned by
	// the billing subagent.
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("refund_1", "subagent__billing__billing_refund_recharge", `{"amount_money":10}`),
	}}
	ses = &session{}
	previewReply, _, err := h.llmTurnForTest(ctx, "sid-billing-refund", 42, "退款10元", ses)
	if err != nil {
		t.Fatalf("refund preview: %v", err)
	}
	if !strings.Contains(previewReply, "二次确认") {
		t.Fatalf("preview reply = %q", previewReply)
	}
	if err := h.saveSession(ctx, "sid-billing-refund", ses); err != nil {
		t.Fatal(err)
	}
	pa := ses.PendingAction
	if pa == nil || pa.RemoteAgent != "billing" || pa.ActionID == "" || pa.Tool != "refund_recharge" ||
		!requiresSecondaryConfirmation(pa) || pa.ExpiresAt != nil {
		t.Fatalf("pending = %+v", pa)
	}
	fake.mu.Lock()
	if fake.executions != 0 || len(fake.decisions) != 0 {
		t.Fatalf("preview executed refund: executions=%d decisions=%+v", fake.executions, fake.decisions)
	}
	fake.mu.Unlock()

	headers := map[string]string{"Authorization": "Bearer sk-test-key-1"}
	w, _ := postActionRequest(t, h, headers, map[string]any{
		"session_id": "sid-billing-refund", "action_id": pa.ActionID, "decision": "confirm",
	})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "二次确认") {
		t.Fatalf("unacknowledged confirm status=%d body=%s", w.Code, w.Body.String())
	}
	fake.mu.Lock()
	if len(fake.decisions) != 0 || fake.executions != 0 {
		t.Fatalf("remote decision reached before secondary confirmation: %+v executions=%d", fake.decisions, fake.executions)
	}
	fake.mu.Unlock()

	w, out := postActionRequest(t, h, headers, map[string]any{
		"session_id": "sid-billing-refund", "action_id": pa.ActionID, "decision": "confirm",
		"acknowledged_irreversible": true, "confirmation_level": 2,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("confirm status=%d body=%s", w.Code, w.Body.String())
	}
	if reply, _ := out["reply"].(string); !strings.Contains(reply, "退款成功") {
		t.Fatalf("confirm reply = %v", out["reply"])
	}
	task, _ := out["task"].(map[string]any)
	if task == nil || task["state"] != actionStatusSucceeded || task["subagent"] != "billing" {
		t.Fatalf("task = %v", task)
	}
	fake.mu.Lock()
	if fake.executions != 1 || len(fake.decisions) != 1 || fake.decisions[0].Decision != "confirm" ||
		!fake.decisions[0].AcknowledgedIrreversible || fake.decisions[0].ConfirmationLevel != 2 {
		t.Fatalf("decisions=%+v executions=%d", fake.decisions, fake.executions)
	}
	fake.mu.Unlock()
	var events int64
	if err := db.Table("agent_action_events").Where("session_id = ? AND action_id = ? AND event_type = ?", "sid-billing-refund", pa.ActionID, "action.succeeded").Count(&events).Error; err != nil {
		t.Fatalf("count action event: %v", err)
	}
	if events == 0 {
		t.Fatal("missing main action.succeeded event for remote billing refund")
	}

	// Replaying the completed action is rejected and does not execute again.
	w, _ = postActionRequest(t, h, headers, map[string]any{
		"session_id": "sid-billing-refund", "action_id": pa.ActionID, "decision": "confirm",
		"acknowledged_irreversible": true, "confirmation_level": 2,
	})
	if w.Code == http.StatusOK {
		t.Fatalf("replay unexpected success: %s", w.Body.String())
	}
	fake.mu.Lock()
	if fake.executions != 1 {
		t.Fatalf("replay executed refund: executions=%d", fake.executions)
	}
	fake.mu.Unlock()
}

func TestBillingSubagentRetryableFailureKeepsCardAndReusesConfirm(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	fake := newFakeRemoteBilling()
	fake.failFirstConfirm = true
	ts := fake.server(t)
	h.SetSubagents(true, registerFakeRemoteBilling(t, ts))
	ctx := context.Background()
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("refund_1", "subagent__billing__billing_refund_recharge", `{"amount_money":10}`),
	}}
	ses := &session{}
	if _, _, err := h.llmTurnForTest(ctx, "sid-billing-retry", 42, "退款10元", ses); err != nil {
		t.Fatalf("preview: %v", err)
	}
	if err := h.saveSession(ctx, "sid-billing-retry", ses); err != nil {
		t.Fatal(err)
	}
	pa := ses.PendingAction
	headers := map[string]string{"Authorization": "Bearer sk-test-key-1"}
	confirmBody := map[string]any{
		"session_id": "sid-billing-retry", "action_id": pa.ActionID, "decision": "confirm",
		"acknowledged_irreversible": true, "confirmation_level": 2,
	}
	w, out := postActionRequest(t, h, headers, confirmBody)
	if w.Code != http.StatusOK {
		t.Fatalf("first confirm status=%d body=%s", w.Code, w.Body.String())
	}
	if reply, _ := out["reply"].(string); !strings.Contains(reply, "执行失败") {
		t.Fatalf("first confirm reply = %v", out["reply"])
	}
	reloaded, err := h.loadSession(ctx, "sid-billing-retry")
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.findPending(pa.ActionID); got == nil || got.Status != actionStatusFailed || !got.Retryable {
		t.Fatalf("pending after retryable failure = %+v", got)
	}
	if out["pending_confirm"] != true {
		t.Fatalf("pending_confirm after retryable failure = %v", out["pending_confirm"])
	}
	w, out = postActionRequest(t, h, headers, confirmBody)
	if w.Code != http.StatusOK {
		t.Fatalf("retry confirm status=%d body=%s", w.Code, w.Body.String())
	}
	if reply, _ := out["reply"].(string); !strings.Contains(reply, "退款成功") {
		t.Fatalf("retry reply = %v", out["reply"])
	}
	task, _ := out["task"].(map[string]any)
	if task == nil || task["state"] != actionStatusSucceeded {
		t.Fatalf("retry task = %v", task)
	}
	reloaded, err = h.loadSession(ctx, "sid-billing-retry")
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.findPending(pa.ActionID) != nil {
		t.Fatalf("pending remained after retry success: %+v", reloaded.pendingList())
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.executions != 1 || fake.confirmedFailures != 1 || len(fake.decisions) != 2 {
		t.Fatalf("executions=%d failures=%d decisions=%+v", fake.executions, fake.confirmedFailures, fake.decisions)
	}
}

func TestBillingConfirmRechecksWorkspaceRole(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	var mu sync.Mutex
	access := store.WorkspaceAccess{
		WorkspaceID: 7, Kind: store.WorkspaceKindOrganization, Role: store.WorkspaceRoleOwner,
		CanManageMembers: true, CanManageKeys: true, CanUseAI: true, CanViewBilling: true, CanViewUsage: true,
	}
	admin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ai/workspaces/7/access" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		current := access
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(current)
	}))
	defer admin.Close()
	h.tb = NewToolbox(NewAdminClientWithToken(admin.URL, ""))
	h.jwtVerifier = &fakeFrontendJWTVerifier{subjects: map[string]string{"eyJ.valid.sig": "member-1"}}
	fake := newFakeRemoteBilling()
	ts := fake.server(t)
	h.SetSubagents(true, registerFakeRemoteBilling(t, ts))
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("refund_1", "subagent__billing__billing_refund_recharge", `{"amount_money":10}`),
	}}
	headers := map[string]string{
		"Authorization":        "Bearer eyJ.valid.sig",
		"X-Agent-Workspace-ID": "7",
	}
	w, out := postFrontendChat(t, h, map[string]any{"message": "退款10元"}, headers)
	if w.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", w.Code, w.Body.String())
	}
	sessionID, _ := out["session_id"].(string)
	cards, _ := out["pending_actions"].([]any)
	if sessionID == "" || len(cards) != 1 {
		t.Fatalf("preview missed billing card: %s", w.Body.String())
	}
	actionID, _ := cards[0].(map[string]any)["action_id"].(string)
	if actionID == "" {
		t.Fatalf("pending card = %v", cards[0])
	}

	mu.Lock()
	access.Role = store.WorkspaceRoleDeveloper
	access.CanViewBilling = false
	access.CanManageMembers = false
	mu.Unlock()
	w, _ = postActionRequest(t, h, headers, map[string]any{
		"session_id": sessionID, "action_id": actionID, "decision": "confirm",
		"acknowledged_irreversible": true, "confirmation_level": 2,
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("downgraded confirm status=%d body=%s", w.Code, w.Body.String())
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.decisions) != 0 || fake.executions != 0 {
		t.Fatalf("downgraded confirm reached subagent: decisions=%+v executions=%d", fake.decisions, fake.executions)
	}
}

func TestBillingReplacementSkipsFastPathAndLocalCashRecovery(t *testing.T) {
	h, fa, _, done := newAgentHandler(t)
	defer done()
	fake := newFakeRemoteBilling()
	ts := fake.server(t)
	h.SetSubagents(true, registerFakeRemoteBilling(t, ts))
	if err := h.SetRoutingMode(string(RoutingJevSelective)); err != nil {
		t.Fatal(err)
	}
	h.SetJev(jev.NewFake(fastVerdict("get_balance", .98)))
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("read_1", "subagent__billing__billing_get_balance", `{}`),
		contentMsg("当前可用余额 ¥100.00。"),
	}}
	stats := &TurnTelemetry{}
	ctx := context.WithValue(context.Background(), telemetryKey{}, stats)
	reply, trace, err := h.process(ctx, "sid-billing-fast-replaced", 42, "查询余额", &session{})
	if err != nil || stats.JevFastPath || stats.JevFastPathReason != "tool_replaced" ||
		len(trace) != 1 || trace[0].Tool != "subagent__billing__billing_get_balance" || !strings.Contains(reply, "¥100.00") {
		t.Fatalf("replaced read bypassed subagent: reply=%q trace=%+v stats=%+v err=%v", reply, trace, stats, err)
	}
	fake.mu.Lock()
	calls := append([]string(nil), fake.calls...)
	fake.mu.Unlock()
	if len(calls) != 1 || calls[0] != "billing.get_balance" {
		t.Fatalf("subagent calls = %v, want billing.get_balance", calls)
	}
	reply, tr, handled := h.recoverCashRead(context.Background(), "sid-billing-recovery-skip", 42, "查询本人现金余额", nil, nil)
	if handled || reply != "" || tr.Tool != "" {
		t.Fatalf("local recovery bypassed replacement: reply=%q trace=%+v handled=%v", reply, tr, handled)
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if len(fa.meCalls) != 0 {
		t.Fatalf("local billing admin called %d times after replacement", len(fa.meCalls))
	}
}

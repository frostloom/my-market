package billing

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/a2a"
	"github.com/frostloom/my-market/services/billing/store"
)

const (
	testControlToken = "test-billing-control-token"
	testSecretSeed   = "test-billing-secret"
)

type fakeBillingAdmin struct {
	mu         sync.Mutex
	queries    map[string][]string
	posts      []map[string]any
	failRefund bool
}

func newFakeBillingAdmin() *fakeBillingAdmin {
	return &fakeBillingAdmin{queries: map[string][]string{}}
}

func (f *fakeBillingAdmin) handler(t *testing.T) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	requireToken := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("X-Control-Token") != testControlToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return false
		}
		return true
	}
	mux.HandleFunc("/admin/me", func(w http.ResponseWriter, r *http.Request) {
		if !requireToken(w, r) {
			return
		}
		f.mu.Lock()
		f.queries["/admin/me"] = append(f.queries["/admin/me"], r.URL.Query().Get("tenant_id"))
		f.mu.Unlock()
		end := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
		_ = json.NewEncoder(w).Encode(store.MeView{
			Balance: 10000, LedgerBalance: 10000, Consistent: true,
			Subscription: &store.Subscription{PlanID: 2, AutoRenew: true, CycleEnd: &end},
			Plans: []store.Plan{
				{ID: 2, Name: "月度·标准", PlanType: store.PlanTypeRecurring, PriceMoney: 80, ValidityDays: 30, RefreshHours: 5, WindowQuotaCent: 1000},
			},
		})
	})
	mux.HandleFunc("/admin/bills", func(w http.ResponseWriter, r *http.Request) {
		if !requireToken(w, r) {
			return
		}
		f.mu.Lock()
		f.queries["/admin/bills"] = append(f.queries["/admin/bills"], r.URL.Query().Get("tenant_id"))
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{
			"Model": "deepseek-chat", "PromptTokens": 100, "CompletionTokens": 20,
			"ActualQuota": 30, "CreatedAt": "2026-12-18T10:00:00Z",
		}}})
	})
	mux.HandleFunc("/portal/models", func(w http.ResponseWriter, r *http.Request) {
		if !requireToken(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []store.Model{{
			Vendor: "DeepSeek", ModelID: "deepseek-chat", InputPriceCent: 100, OutputPriceCent: 200, ContextLen: 128000,
		}}})
	})
	mux.HandleFunc("/admin/recharge-orders", func(w http.ResponseWriter, r *http.Request) {
		if !requireToken(w, r) {
			return
		}
		f.mu.Lock()
		f.queries["/admin/recharge-orders"] = append(f.queries["/admin/recharge-orders"], r.URL.Query().Get("tenant_id"))
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []store.RechargeOrder{{
			TenantID: 42, OrderNo: "ORD-1", AmountMoney: 50, AmountCent: 5000, Status: store.RechargePaid,
		}}})
	})
	mux.HandleFunc("/admin/recharge/refund", func(w http.ResponseWriter, r *http.Request) {
		if !requireToken(w, r) {
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.posts = append(f.posts, body)
		fail := f.failRefund
		if fail {
			f.failRefund = false
		}
		f.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"refund backend down"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(store.RefundResult{OrderNo: "ORD-1", AmountCent: 10000, RefundCent: 10000, BalanceAfter: 0})
	})
	mux.HandleFunc("/admin/cancel-subscription", func(w http.ResponseWriter, r *http.Request) {
		if !requireToken(w, r) {
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.posts = append(f.posts, body)
		f.mu.Unlock()
		end := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
		_ = json.NewEncoder(w).Encode(store.CancelResult{PlanName: "月度·标准", CurrentCycleEnd: &end})
	})
	return mux
}

func (f *fakeBillingAdmin) snapshot() ([][]byte, map[string][]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	posts := make([][]byte, 0, len(f.posts))
	for _, p := range f.posts {
		raw, _ := json.Marshal(p)
		posts = append(posts, raw)
	}
	queries := make(map[string][]string, len(f.queries))
	for k, v := range f.queries {
		queries[k] = append([]string(nil), v...)
	}
	return posts, queries
}

func newTestBillingServer(t *testing.T, adminURL string, opts ...Option) *httptest.Server {
	t.Helper()
	all := append([]Option{WithControlToken(testControlToken)}, opts...)
	svc, err := NewServiceWithOptions(adminURL, all...)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	server, err := a2a.NewServer(
		AgentID,
		svc.Card("http://subagent.test/a2a/billing"),
		a2a.NewMemoryTaskStore(),
		testControlToken,
		a2a.DeriveSecret(testSecretSeed),
		svc.SkillHandlers(),
	)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	server.SetActionHandler(svc.HandleActionDecision)
	mux := http.NewServeMux()
	mux.Handle("/a2a/billing", server.Handler())
	mux.Handle("/a2a/billing/", server.Handler())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func testCaller() a2a.CallerContext {
	now := time.Now()
	return a2a.CallerContext{
		SessionID:   "sid-billing",
		SubjectID:   "member-1",
		WorkspaceID: 42,
		Source:      "browser",
		IssuedAt:    now.Unix(),
		ExpiresAt:   now.Add(5 * time.Minute).Unix(),
	}
}

func testBillingClient(t *testing.T, server *httptest.Server) *a2a.Client {
	t.Helper()
	return a2a.NewClient(server.URL+"/a2a/billing", testControlToken, a2a.DeriveSecret(testSecretSeed), server.Client())
}

func previewBillingWrite(t *testing.T, client *a2a.Client, ctx context.Context, caller a2a.CallerContext, skill, input string) confirmationOutput {
	t.Helper()
	task, err := client.SendMessage(ctx, caller, skill, json.RawMessage(input))
	if err != nil {
		t.Fatalf("preview %s: %v", skill, err)
	}
	if task.State != a2a.TaskInputRequired || len(task.Artifacts) != 1 {
		t.Fatalf("preview task = %+v", task)
	}
	artifact := task.Artifacts[0]
	if artifact.Name != ArtifactConfirmation {
		t.Fatalf("artifact name = %q, want %q", artifact.Name, ArtifactConfirmation)
	}
	if err := a2a.ValidateObject(confirmationOutputSchema, artifact.Data); err != nil {
		t.Fatalf("confirmation artifact schema: %v", err)
	}
	var out confirmationOutput
	if err := json.Unmarshal(artifact.Data, &out); err != nil {
		t.Fatalf("decode confirmation: %v", err)
	}
	if !strings.HasPrefix(out.ActionID, "act_") || out.Status != actionStatusPendingConfirmation ||
		out.CancelPolicy != cancelPolicyBeforeExecute || out.ExpiresAt != "" || strings.TrimSpace(out.Summary) == "" {
		t.Fatalf("confirmation = %+v", out)
	}
	return out
}

func TestBillingCardAndReadSkillsUseCallerWorkspace(t *testing.T) {
	admin := newFakeBillingAdmin()
	adminSrv := httptest.NewServer(admin.handler(t))
	defer adminSrv.Close()
	server := newTestBillingServer(t, adminSrv.URL)

	svc, err := NewService(adminSrv.URL)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	card := svc.Card("http://127.0.0.1:9106/a2a/billing")
	if err := a2a.ValidateCard(card); err != nil {
		t.Fatalf("card invalid: %v", err)
	}
	if card.ID != AgentID || len(card.Skills) != 11 {
		t.Fatalf("card = %+v", card)
	}
	want := map[string]struct {
		local string
		level int
		write bool
	}{
		SkillGetBalance:         {ToolGetBalance, 1, false},
		SkillGetConsumption:     {ToolGetConsumption, 1, false},
		SkillGetRecentBills:     {ToolGetRecentBills, 1, false},
		SkillListModels:         {ToolListModels, 1, false},
		SkillListPlans:          {ToolListPlans, 1, false},
		SkillGetMySubscription:  {ToolGetMySubscription, 1, false},
		SkillRecharge:           {ToolRecharge, 1, true},
		SkillRefundRecharge:     {ToolRefundRecharge, 2, true},
		SkillSubscribePlan:      {ToolSubscribePlan, 1, true},
		SkillChangePlan:         {ToolChangePlan, 1, true},
		SkillCancelSubscription: {ToolCancelSubscription, 1, true},
	}
	for _, skill := range card.Skills {
		expected, ok := want[skill.ID]
		if !ok || skill.ReplacesLocalTool != expected.local || skill.ConfirmationLevel != expected.level {
			t.Fatalf("skill metadata = %+v", skill)
		}
		if expected.write && skill.CancelPolicy != cancelPolicyBeforeExecute {
			t.Fatalf("write skill %s cancel policy = %q", skill.ID, skill.CancelPolicy)
		}
		if !expected.write && skill.CancelPolicy != "cancellable" {
			t.Fatalf("read skill %s cancel policy = %q", skill.ID, skill.CancelPolicy)
		}
	}

	client := testBillingClient(t, server)
	caller := testCaller()
	ctx := context.Background()
	for _, tc := range []struct {
		skill string
		input string
		want  string
	}{
		{SkillGetBalance, `{}`, "¥100.00"},
		{SkillGetConsumption, `{}`, "近 7 天"},
		{SkillGetRecentBills, `{"limit":3}`, "deepseek-chat"},
		{SkillListModels, `{"vendor":"DeepSeek"}`, "deepseek-chat"},
		{SkillListPlans, `{}`, "月度·标准"},
		{SkillGetMySubscription, `{}`, "套餐#2"},
	} {
		task, err := client.SendMessage(ctx, caller, tc.skill, json.RawMessage(tc.input))
		if err != nil {
			t.Fatalf("%s: %v", tc.skill, err)
		}
		if task.State != a2a.TaskCompleted || len(task.Artifacts) != 1 || task.Artifacts[0].Name != ArtifactResult {
			t.Fatalf("%s task = %+v", tc.skill, task)
		}
		if !strings.Contains(string(task.Artifacts[0].Data), tc.want) {
			t.Fatalf("%s artifact = %s, want %q", tc.skill, task.Artifacts[0].Data, tc.want)
		}
	}
	_, queries := admin.snapshot()
	if got := queries["/admin/me"]; len(got) == 0 || got[len(got)-1] != "42" {
		t.Fatalf("admin/me tenant queries = %v, want workspace 42", got)
	}
	if got := queries["/admin/bills"]; len(got) == 0 || got[len(got)-1] != "42" {
		t.Fatalf("admin/bills tenant queries = %v, want workspace 42", got)
	}

	noWorkspace := caller
	noWorkspace.WorkspaceID = 0
	task, err := client.SendMessage(ctx, noWorkspace, SkillGetBalance, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("no workspace send: %v", err)
	}
	if task.State != a2a.TaskFailed || task.Error == nil || task.Error.Code != a2a.TaskErrorCodeUserFacing {
		t.Fatalf("no workspace task = %+v", task)
	}
}

func TestBillingRefundOwnedBySubagentWithSecondaryConfirmation(t *testing.T) {
	recorder := &memoryEventRecorder{}
	admin := newFakeBillingAdmin()
	adminSrv := httptest.NewServer(admin.handler(t))
	defer adminSrv.Close()
	server := newTestBillingServer(t, adminSrv.URL, WithEventRecorder(recorder))
	client := testBillingClient(t, server)
	caller := testCaller()
	ctx := context.Background()

	preview := previewBillingWrite(t, client, ctx, caller, SkillRefundRecharge, `{"amount_money":100}`)
	if preview.ConfirmationLevel != 2 || !preview.Irreversible || !strings.Contains(preview.Summary, "¥100") {
		t.Fatalf("preview = %+v", preview)
	}
	posts, _ := admin.snapshot()
	if len(posts) != 0 {
		t.Fatalf("preview wrote refund: %v", posts)
	}
	rejected, err := client.DecideAction(ctx, caller, a2a.ActionDecisionRequest{
		ActionID: preview.ActionID, Decision: "confirm",
	})
	if err != nil || rejected.ErrorCode != a2a.ActionErrorConfirmationRequired {
		t.Fatalf("unacknowledged confirm = %+v err=%v", rejected, err)
	}
	posts, _ = admin.snapshot()
	if len(posts) != 0 {
		t.Fatalf("unacknowledged confirm wrote refund: %v", posts)
	}

	confirmed, err := client.DecideAction(ctx, caller, a2a.ActionDecisionRequest{
		ActionID: preview.ActionID, Decision: "confirm",
		AcknowledgedIrreversible: true, ConfirmationLevel: 2,
	})
	if err != nil || confirmed.State != actionStatusSucceeded || !strings.Contains(confirmed.StatusMessage, "退款成功") {
		t.Fatalf("confirm = %+v err=%v", confirmed, err)
	}
	posts, _ = admin.snapshot()
	if len(posts) != 1 {
		t.Fatalf("refund posts = %d, want 1", len(posts))
	}
	var body map[string]any
	_ = json.Unmarshal(posts[0], &body)
	if body["tenant_id"] != float64(42) || body["amount_money"] != float64(100) || body["idem_key"] == "" {
		t.Fatalf("refund body = %v", body)
	}
	idemKey, _ := body["idem_key"].(string)

	// Replaying confirm returns the recorded result without a second refund.
	replay, err := client.DecideAction(ctx, caller, a2a.ActionDecisionRequest{
		ActionID: preview.ActionID, Decision: "confirm",
		AcknowledgedIrreversible: true, ConfirmationLevel: 2,
	})
	if err != nil || replay.State != actionStatusSucceeded || replay.StatusMessage != confirmed.StatusMessage {
		t.Fatalf("replay = %+v err=%v", replay, err)
	}
	posts, _ = admin.snapshot()
	if len(posts) != 1 {
		t.Fatalf("replay refund posts = %d, want 1", len(posts))
	}

	// Another caller in another session/subject cannot decide the action.
	foreignCaller := caller
	foreignCaller.SubjectID = "member-2"
	foreign, err := client.DecideAction(ctx, foreignCaller, a2a.ActionDecisionRequest{
		ActionID: preview.ActionID, Decision: "cancel",
	})
	if err != nil || foreign.ErrorCode != a2a.ActionErrorNotFound || foreign.State != "" {
		t.Fatalf("foreign decision = %+v err=%v", foreign, err)
	}

	// A failed execution stays retryable and reuses the same idempotency key.
	admin.mu.Lock()
	admin.failRefund = true
	admin.mu.Unlock()
	failedPreview := previewBillingWrite(t, client, ctx, caller, SkillRefundRecharge, `{"amount_money":100}`)
	failed, err := client.DecideAction(ctx, caller, a2a.ActionDecisionRequest{
		ActionID: failedPreview.ActionID, Decision: "confirm",
		AcknowledgedIrreversible: true, ConfirmationLevel: 2,
	})
	if err != nil || failed.State != actionStatusFailed || !failed.Retryable {
		t.Fatalf("failed confirm = %+v err=%v", failed, err)
	}
	posts, _ = admin.snapshot()
	if len(posts) != 2 {
		t.Fatalf("failed refund posts = %d, want 2", len(posts))
	}
	var failedBody map[string]any
	_ = json.Unmarshal(posts[1], &failedBody)
	retryKey, _ := failedBody["idem_key"].(string)
	if retryKey == "" || retryKey == idemKey {
		t.Fatalf("retry idem key = %q, want a new preview key", retryKey)
	}
	retried, err := client.DecideAction(ctx, caller, a2a.ActionDecisionRequest{
		ActionID: failedPreview.ActionID, Decision: "confirm",
		AcknowledgedIrreversible: true, ConfirmationLevel: 2,
	})
	if err != nil || retried.State != actionStatusSucceeded {
		t.Fatalf("retry confirm = %+v err=%v", retried, err)
	}
	posts, _ = admin.snapshot()
	if len(posts) != 3 {
		t.Fatalf("retry refund posts = %d, want 3", len(posts))
	}
	var retryBody map[string]any
	_ = json.Unmarshal(posts[2], &retryBody)
	if retryBody["idem_key"] != retryKey {
		t.Fatalf("retry idem key = %v, want %q reused", retryBody["idem_key"], retryKey)
	}
	if types := recorder.typesFor(failedPreview.ActionID); !containsString(types, "action.failed") || !containsString(types, "action.succeeded") {
		t.Fatalf("retry events = %v", types)
	}
}

func TestBillingCancelSubscriptionLifecycleAndClosedWrites(t *testing.T) {
	recorder := &memoryEventRecorder{}
	admin := newFakeBillingAdmin()
	adminSrv := httptest.NewServer(admin.handler(t))
	defer adminSrv.Close()
	server := newTestBillingServer(t, adminSrv.URL, WithEventRecorder(recorder))
	client := testBillingClient(t, server)
	caller := testCaller()
	ctx := context.Background()

	preview := previewBillingWrite(t, client, ctx, caller, SkillCancelSubscription, `{}`)
	paused, err := client.DecideAction(ctx, caller, a2a.ActionDecisionRequest{ActionID: preview.ActionID, Decision: "pause"})
	if err != nil || paused.State != actionStatusPaused {
		t.Fatalf("pause = %+v err=%v", paused, err)
	}
	blocked, err := client.DecideAction(ctx, caller, a2a.ActionDecisionRequest{ActionID: preview.ActionID, Decision: "confirm"})
	if err != nil || blocked.ErrorCode != a2a.ActionErrorInvalidState {
		t.Fatalf("confirm paused = %+v err=%v", blocked, err)
	}
	resumed, err := client.DecideAction(ctx, caller, a2a.ActionDecisionRequest{ActionID: preview.ActionID, Decision: "resume"})
	if err != nil || resumed.State != actionStatusPendingConfirmation {
		t.Fatalf("resume = %+v err=%v", resumed, err)
	}
	confirmed, err := client.DecideAction(ctx, caller, a2a.ActionDecisionRequest{ActionID: preview.ActionID, Decision: "confirm"})
	if err != nil || confirmed.State != actionStatusSucceeded || !strings.Contains(confirmed.StatusMessage, "已退订") {
		t.Fatalf("confirm cancel = %+v err=%v", confirmed, err)
	}
	posts, _ := admin.snapshot()
	if len(posts) != 1 {
		t.Fatalf("cancel posts = %d, want 1", len(posts))
	}
	var body map[string]any
	_ = json.Unmarshal(posts[0], &body)
	if body["tenant_id"] != float64(42) {
		t.Fatalf("cancel body = %v", body)
	}
	types := recorder.typesFor(preview.ActionID)
	for _, want := range []string{"card.created", "card.paused", "card.resumed", "card.confirmed", "action.succeeded"} {
		if !containsString(types, want) {
			t.Fatalf("events = %v, missing %s", types, want)
		}
	}

	// Closed write entries still produce a user-facing preview failure.
	task, err := client.SendMessage(ctx, caller, SkillRecharge, json.RawMessage(`{"amount_money":100}`))
	if err != nil {
		t.Fatalf("closed recharge send: %v", err)
	}
	if task.State != a2a.TaskFailed || task.Error == nil || task.Error.Code != a2a.TaskErrorCodeUserFacing ||
		!strings.Contains(task.StatusMessage, "充值入口暂时关闭") {
		t.Fatalf("closed recharge task = %+v", task)
	}
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

type memoryEventRecorder struct {
	mu     sync.Mutex
	events []ActionEvent
}

func (r *memoryEventRecorder) RecordActionEvent(_ context.Context, ev ActionEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
	return nil
}

func (r *memoryEventRecorder) typesFor(actionID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var types []string
	for _, ev := range r.events {
		if ev.ActionID == actionID {
			types = append(types, ev.EventType)
		}
	}
	return types
}

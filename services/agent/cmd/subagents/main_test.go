package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/a2a"
	corpus "github.com/frostloom/my-market/services/agent/internal/knowledge"
	billingagent "github.com/frostloom/my-market/services/agent/subagents/billing"
	commerceagent "github.com/frostloom/my-market/services/agent/subagents/commerce"
	"github.com/frostloom/my-market/services/agent/subagents/knowledge"
	"github.com/frostloom/my-market/services/billing/store"
)

func mapGetter(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestLoadConfigRequiresControlTokenAndKnowledgeCorpus(t *testing.T) {
	corpusDir := "../../knowledge/platform"
	for _, tc := range []struct {
		name   string
		values map[string]string
	}{
		{
			name:   "missing control token",
			values: map[string]string{"AGENT_KNOWLEDGE_DIR": corpusDir},
		},
		{
			name:   "missing corpus default dir",
			values: map[string]string{"CONTROL_PLANE_TOKEN": "internal-token"},
		},
		{
			name: "empty corpus dir",
			values: map[string]string{
				"CONTROL_PLANE_TOKEN": "internal-token",
				"AGENT_KNOWLEDGE_DIR": t.TempDir(),
			},
		},
		{
			name: "invalid enabled flag",
			values: map[string]string{
				"CONTROL_PLANE_TOKEN":     "internal-token",
				"AGENT_KNOWLEDGE_ENABLED": "yes",
				"AGENT_KNOWLEDGE_DIR":     corpusDir,
			},
		},
		{
			name: "knowledge disabled",
			values: map[string]string{
				"CONTROL_PLANE_TOKEN":     "internal-token",
				"AGENT_KNOWLEDGE_ENABLED": "0",
				"AGENT_KNOWLEDGE_DIR":     corpusDir,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := loadConfig(mapGetter(tc.values)); err == nil {
				t.Fatal("expected configuration error")
			}
		})
	}

	cfg, err := loadConfig(mapGetter(map[string]string{
		"CONTROL_PLANE_TOKEN": "internal-token",
		"AGENT_KNOWLEDGE_DIR": corpusDir,
	}))
	if err != nil {
		t.Fatalf("load defaults config: %v", err)
	}
	if cfg.port != "9106" || cfg.publicURL != "http://127.0.0.1:9106/a2a/knowledge" ||
		cfg.commercePublicURL != "http://127.0.0.1:9106/a2a/commerce" || cfg.commerceTradeURL != "" ||
		cfg.billingPublicURL != "http://127.0.0.1:9106/a2a/billing" || cfg.billingAdminURL != "" {
		t.Fatalf("defaults port=%q publicURL=%q commercePublicURL=%q commerceTradeURL=%q billingPublicURL=%q billingAdminURL=%q",
			cfg.port, cfg.publicURL, cfg.commercePublicURL, cfg.commerceTradeURL, cfg.billingPublicURL, cfg.billingAdminURL)
	}
	if cfg.controlToken != "internal-token" || !bytes.Equal(cfg.secret, a2a.DeriveSecret("internal-token")) {
		t.Fatalf("control token/secret not configured from defaults")
	}
	if cfg.corpus == nil {
		t.Fatal("corpus not loaded")
	}

	cfg, err = loadConfig(mapGetter(map[string]string{
		"CONTROL_PLANE_TOKEN":           "internal-token",
		"AGENT_A2A_SECRET":              "explicit-secret",
		"SUBAGENTS_PORT":                "9200",
		"SUBAGENTS_PUBLIC_URL":          "http://subagents:9200/a2a/knowledge",
		"SUBAGENTS_COMMERCE_PUBLIC_URL": "http://subagents:9200/a2a/commerce",
		"SUBAGENTS_BILLING_PUBLIC_URL":  "http://subagents:9200/a2a/billing",
		"COMMERCE_TRADE_URL":            "http://trade-service:8080",
		"BILLING_ADMIN_ADDR":            "http://billing:9103",
		"AGENT_KNOWLEDGE_ENABLED":       "1",
		"AGENT_KNOWLEDGE_DIR":           corpusDir,
		"AGENT_LLM_API_KEY":             "llm-key",
	}))
	if err != nil {
		t.Fatalf("load explicit config: %v", err)
	}
	if cfg.port != "9200" || cfg.publicURL != "http://subagents:9200/a2a/knowledge" ||
		cfg.commercePublicURL != "http://subagents:9200/a2a/commerce" ||
		cfg.commerceTradeURL != "http://trade-service:8080" ||
		cfg.billingPublicURL != "http://subagents:9200/a2a/billing" ||
		cfg.billingAdminURL != "http://billing:9103" {
		t.Fatalf("explicit port=%q publicURL=%q commercePublicURL=%q commerceTradeURL=%q billingPublicURL=%q billingAdminURL=%q",
			cfg.port, cfg.publicURL, cfg.commercePublicURL, cfg.commerceTradeURL, cfg.billingPublicURL, cfg.billingAdminURL)
	}
	if !bytes.Equal(cfg.secret, []byte("explicit-secret")) {
		t.Fatalf("explicit secret not used")
	}
	if cfg.corpus == nil || cfg.llmAPIKey != "llm-key" {
		t.Fatalf("explicit config incomplete: %+v", cfg)
	}
}

type stubAnswerer struct {
	calls   int
	query   string
	channel string
}

func (s *stubAnswerer) Answer(_ context.Context, query string, hits []corpus.Hit, channel string) (string, error) {
	s.calls++
	s.query = query
	s.channel = channel
	return "优惠券规则见 [KB-016]。", nil
}

func TestSubagentsHandlerServesCardAndKnowledgeTask(t *testing.T) {
	cfg, err := loadConfig(mapGetter(map[string]string{
		"CONTROL_PLANE_TOKEN": "internal-token",
		"AGENT_KNOWLEDGE_DIR": "../../knowledge/platform",
	}))
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	answerer := &stubAnswerer{}
	handler, err := newSubagentsHandler(cfg, a2a.NewMemoryTaskStore(), answerer, nil, nil)
	if err != nil {
		t.Fatalf("build handler: %v", err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx := context.Background()
	httpClient := server.Client()

	resp, err := httpClient.Get(server.URL + "/healthz")
	if err != nil {
		t.Fatalf("healthz: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != `{"ok":true,"svc":"subagents"}` {
		t.Fatalf("healthz status=%d body=%q", resp.StatusCode, body)
	}

	baseURL := server.URL + "/a2a/knowledge"
	if _, err := a2a.FetchCard(ctx, httpClient, baseURL, ""); err == nil {
		t.Fatal("card fetch without token succeeded")
	}
	card, err := a2a.FetchCard(ctx, httpClient, baseURL, cfg.controlToken)
	if err != nil {
		t.Fatalf("fetch card: %v", err)
	}
	if card.ID != knowledge.AgentID || len(card.Skills) != 1 || card.Skills[0].ID != knowledge.SkillAnswer {
		t.Fatalf("card = %+v", card)
	}

	now := time.Now()
	caller := a2a.CallerContext{
		SessionID:   "sid-subagent",
		SubjectID:   "actor-1",
		WorkspaceID: 7,
		Source:      "browser",
		IssuedAt:    now.Unix(),
		ExpiresAt:   now.Add(5 * time.Minute).Unix(),
	}
	input := json.RawMessage(`{"query":"优惠券怎么用"}`)

	noToken := a2a.NewClient(baseURL, "", cfg.secret, httpClient)
	if _, err := noToken.SendMessage(ctx, caller, knowledge.SkillAnswer, input); !isRPCError(err, a2a.RPCUnauthorized) {
		t.Fatalf("missing token err = %v, want RPCUnauthorized", err)
	}
	badSecret := a2a.NewClient(baseURL, cfg.controlToken, []byte("wrong-secret"), httpClient)
	if _, err := badSecret.SendMessage(ctx, caller, knowledge.SkillAnswer, input); !isRPCError(err, a2a.RPCUnauthorized) {
		t.Fatalf("bad signature err = %v, want RPCUnauthorized", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"task_id":"any"}}`))
	if err != nil {
		t.Fatalf("build unauthenticated rpc: %v", err)
	}
	req.Header.Set(a2a.HeaderControlToken, cfg.controlToken)
	rawResp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("unauthenticated rpc: %v", err)
	}
	var envelope struct {
		Error *a2a.RPCError `json:"error"`
	}
	if err := json.NewDecoder(rawResp.Body).Decode(&envelope); err != nil {
		rawResp.Body.Close()
		t.Fatalf("decode rpc error: %v", err)
	}
	rawResp.Body.Close()
	if envelope.Error == nil || envelope.Error.Code != a2a.RPCUnauthorized {
		t.Fatalf("missing caller context response = %+v", envelope.Error)
	}

	client := a2a.NewClient(baseURL, cfg.controlToken, cfg.secret, httpClient)
	task, err := client.SendMessage(ctx, caller, knowledge.SkillAnswer, input)
	if err != nil {
		t.Fatalf("send message: %v", err)
	}
	if task.ID == "" || task.State != a2a.TaskCompleted || task.AgentID != knowledge.AgentID ||
		task.Skill != knowledge.SkillAnswer || len(task.Artifacts) != 1 ||
		task.Artifacts[0].Name != knowledge.AnswerArtifact {
		t.Fatalf("task = %+v", task)
	}
	var output struct {
		Answer  string `json:"answer"`
		Matched bool   `json:"matched"`
	}
	if err := json.Unmarshal(task.Artifacts[0].Data, &output); err != nil {
		t.Fatalf("decode artifact: %v", err)
	}
	if output.Answer != "优惠券规则见 [KB-016]。" || !output.Matched {
		t.Fatalf("artifact output = %+v", output)
	}
	if answerer.calls != 1 || answerer.query != "优惠券怎么用" || answerer.channel != "browser" {
		t.Fatalf("answerer = %+v", answerer)
	}

	got, err := client.GetTask(ctx, caller, task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if got.ID != task.ID || got.State != a2a.TaskCompleted || len(got.Artifacts) != 1 ||
		got.Artifacts[0].Name != knowledge.AnswerArtifact {
		t.Fatalf("get task = %+v", got)
	}
	otherCaller := caller
	otherCaller.SessionID = "other-session"
	if _, err := client.GetTask(ctx, otherCaller, task.ID); !isRPCError(err, a2a.RPCTaskNotFound) {
		t.Fatalf("cross-session get task err = %v, want RPCTaskNotFound", err)
	}
}

func TestSubagentsHandlerServesCommerceCardAndTask(t *testing.T) {
	var authHeaders []string
	trade := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		if r.Method != http.MethodGet || r.URL.Path != "/api/me/coupons" {
			t.Errorf("unexpected trade request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"coupons":[{"couponId":11,"status":"AVAILABLE","title":"满100减10"}],"offers":[]}`))
	}))
	defer trade.Close()
	cfg, err := loadConfig(mapGetter(map[string]string{
		"CONTROL_PLANE_TOKEN":           "internal-token",
		"AGENT_KNOWLEDGE_DIR":           "../../knowledge/platform",
		"SUBAGENTS_COMMERCE_PUBLIC_URL": "http://subagents:9106/a2a/commerce",
		"COMMERCE_TRADE_URL":            trade.URL,
	}))
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	handler, err := newSubagentsHandler(cfg, a2a.NewMemoryTaskStore(), &stubAnswerer{}, nil, nil)
	if err != nil {
		t.Fatalf("build handler: %v", err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx := context.Background()
	httpClient := server.Client()

	baseURL := server.URL + "/a2a/commerce"
	card, err := a2a.FetchCard(ctx, httpClient, baseURL, cfg.controlToken)
	if err != nil {
		t.Fatalf("fetch commerce card: %v", err)
	}
	if card.ID != commerceagent.AgentID || len(card.Skills) != 8 {
		t.Fatalf("commerce card = %+v", card)
	}
	now := time.Now()
	caller := a2a.CallerContext{
		SessionID: "sid-commerce", SubjectID: "buyer-1", Source: "browser",
		IssuedAt: now.Unix(), ExpiresAt: now.Add(5 * time.Minute).Unix(),
	}
	client := a2a.NewClient(baseURL, cfg.controlToken, cfg.secret, httpClient)
	buyerCtx := a2a.WithBuyerToken(ctx, "buyer-token")
	task, err := client.SendMessage(buyerCtx, caller, commerceagent.SkillGetCoupons, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("commerce send message: %v", err)
	}
	if task.State != a2a.TaskCompleted || len(task.Artifacts) != 1 || task.Artifacts[0].Name != commerceagent.ArtifactCoupons {
		t.Fatalf("commerce task = %+v", task)
	}
	if !strings.Contains(string(task.Artifacts[0].Data), "优惠券 11") {
		t.Fatalf("commerce artifact = %s", task.Artifacts[0].Data)
	}
	if len(authHeaders) != 1 || authHeaders[0] != "Bearer buyer-token" {
		t.Fatalf("trade auth headers = %v, want forwarded buyer bearer", authHeaders)
	}
}

func isRPCError(err error, code int) bool {
	var rpcErr *a2a.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == code
}

func TestSubagentsHandlerCommerceWriteDecide(t *testing.T) {
	var writes int
	var auth string
	trade := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/catalog/products/101":
			_, _ = w.Write([]byte(`{"productId":101,"skuId":1011,"shopId":7,"shopName":"店铺甲","name":"模型A","availableStock":5}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/cart":
			_, _ = w.Write([]byte(`{"cartVersion":4,"lines":[]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/cart/lines":
			writes++
			auth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte(`{"cartVersion":5,"lines":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer trade.Close()
	cfg, err := loadConfig(mapGetter(map[string]string{
		"CONTROL_PLANE_TOKEN":           "internal-token",
		"AGENT_KNOWLEDGE_DIR":           "../../knowledge/platform",
		"SUBAGENTS_COMMERCE_PUBLIC_URL": "http://subagents:9106/a2a/commerce",
		"COMMERCE_TRADE_URL":            trade.URL,
	}))
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	handler, err := newSubagentsHandler(cfg, a2a.NewMemoryTaskStore(), &stubAnswerer{}, nil, nil)
	if err != nil {
		t.Fatalf("build handler: %v", err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	client := a2a.NewClient(server.URL+"/a2a/commerce", cfg.controlToken, cfg.secret, server.Client())
	now := time.Now()
	caller := a2a.CallerContext{
		SessionID: "sid-commerce-write", SubjectID: "buyer-1", Source: "browser",
		IssuedAt: now.Unix(), ExpiresAt: now.Add(5 * time.Minute).Unix(),
	}
	buyerCtx := a2a.WithBuyerToken(context.Background(), "buyer-token")
	task, err := client.SendMessage(buyerCtx, caller, commerceagent.SkillAddToCart, json.RawMessage(`{"product_id":101,"quantity":2}`))
	if err != nil {
		t.Fatalf("preview write: %v", err)
	}
	if task.State != a2a.TaskInputRequired || len(task.Artifacts) != 1 || task.Artifacts[0].Name != commerceagent.ArtifactConfirmation {
		t.Fatalf("preview task = %+v", task)
	}
	var confirmation struct {
		ActionID string `json:"action_id"`
	}
	if err := json.Unmarshal(task.Artifacts[0].Data, &confirmation); err != nil || confirmation.ActionID == "" {
		t.Fatalf("confirmation = %s err=%v", task.Artifacts[0].Data, err)
	}
	if writes != 0 {
		t.Fatalf("preview wrote trade %d times", writes)
	}
	result, err := client.DecideAction(buyerCtx, caller, a2a.ActionDecisionRequest{
		ActionID: confirmation.ActionID, Decision: "confirm",
	})
	if err != nil {
		t.Fatalf("decide confirm: %v", err)
	}
	if result.State != "succeeded" || writes != 1 || auth != "Bearer buyer-token" {
		t.Fatalf("result=%+v writes=%d auth=%q", result, writes, auth)
	}
}

func TestSubagentsHandlerServesBillingCardReadAndRefundDecision(t *testing.T) {
	var refundBodies []map[string]any
	admin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("X-Control-Token") != "internal-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/admin/me":
			_ = json.NewEncoder(w).Encode(store.MeView{Balance: 20000, LedgerBalance: 20000, Consistent: true})
		case r.Method == http.MethodPost && r.URL.Path == "/admin/recharge/refund":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			refundBodies = append(refundBodies, body)
			_ = json.NewEncoder(w).Encode(store.RefundResult{OrderNo: "ORD-1", AmountCent: 10000, RefundCent: 10000, BalanceAfter: 10000})
		default:
			http.NotFound(w, r)
		}
	}))
	defer admin.Close()
	cfg, err := loadConfig(mapGetter(map[string]string{
		"CONTROL_PLANE_TOKEN":          "internal-token",
		"AGENT_KNOWLEDGE_DIR":          "../../knowledge/platform",
		"SUBAGENTS_BILLING_PUBLIC_URL": "http://subagents:9106/a2a/billing",
		"BILLING_ADMIN_ADDR":           admin.URL,
	}))
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	handler, err := newSubagentsHandler(cfg, a2a.NewMemoryTaskStore(), &stubAnswerer{}, nil, nil)
	if err != nil {
		t.Fatalf("build handler: %v", err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx := context.Background()
	httpClient := server.Client()

	baseURL := server.URL + "/a2a/billing"
	card, err := a2a.FetchCard(ctx, httpClient, baseURL, cfg.controlToken)
	if err != nil {
		t.Fatalf("fetch billing card: %v", err)
	}
	if card.ID != billingagent.AgentID || len(card.Skills) != 11 {
		t.Fatalf("billing card = %+v", card)
	}
	now := time.Now()
	caller := a2a.CallerContext{
		SessionID: "sid-billing", SubjectID: "member-1", WorkspaceID: 42, Source: "browser",
		IssuedAt: now.Unix(), ExpiresAt: now.Add(5 * time.Minute).Unix(),
	}
	client := a2a.NewClient(baseURL, cfg.controlToken, cfg.secret, httpClient)
	readTask, err := client.SendMessage(ctx, caller, billingagent.SkillGetBalance, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("billing read: %v", err)
	}
	if readTask.State != a2a.TaskCompleted || len(readTask.Artifacts) != 1 ||
		!strings.Contains(string(readTask.Artifacts[0].Data), "¥200.00") {
		t.Fatalf("billing read task = %+v", readTask)
	}
	previewTask, err := client.SendMessage(ctx, caller, billingagent.SkillRefundRecharge, json.RawMessage(`{"amount_money":10}`))
	if err != nil {
		t.Fatalf("billing refund preview: %v", err)
	}
	if previewTask.State != a2a.TaskInputRequired || len(previewTask.Artifacts) != 1 ||
		previewTask.Artifacts[0].Name != billingagent.ArtifactConfirmation {
		t.Fatalf("billing refund preview task = %+v", previewTask)
	}
	var confirmation struct {
		ActionID string `json:"action_id"`
	}
	if err := json.Unmarshal(previewTask.Artifacts[0].Data, &confirmation); err != nil || confirmation.ActionID == "" {
		t.Fatalf("confirmation = %s err=%v", previewTask.Artifacts[0].Data, err)
	}
	rejected, err := client.DecideAction(ctx, caller, a2a.ActionDecisionRequest{
		ActionID: confirmation.ActionID, Decision: "confirm",
	})
	if err != nil || rejected.ErrorCode != a2a.ActionErrorConfirmationRequired || len(refundBodies) != 0 {
		t.Fatalf("unacknowledged refund = %+v err=%v bodies=%v", rejected, err, refundBodies)
	}
	result, err := client.DecideAction(ctx, caller, a2a.ActionDecisionRequest{
		ActionID: confirmation.ActionID, Decision: "confirm",
		AcknowledgedIrreversible: true, ConfirmationLevel: 2,
	})
	if err != nil || result.State != "succeeded" || len(refundBodies) != 1 || refundBodies[0]["tenant_id"] != float64(42) {
		t.Fatalf("refund result=%+v err=%v bodies=%v", result, err, refundBodies)
	}
}

func TestSubagentsRolesFilterMountedCards(t *testing.T) {
	if _, err := loadConfig(mapGetter(map[string]string{
		"CONTROL_PLANE_TOKEN": "internal-token",
		"AGENT_KNOWLEDGE_DIR": "../../knowledge/platform",
		"SUBAGENTS_ROLES":     "unknown",
	})); err == nil {
		t.Fatal("unsupported role accepted")
	}
	cfg, err := loadConfig(mapGetter(map[string]string{
		"CONTROL_PLANE_TOKEN": "internal-token",
		"AGENT_KNOWLEDGE_DIR": "../../knowledge/platform",
		"SUBAGENTS_ROLES":     "billing",
	}))
	if err != nil {
		t.Fatalf("load roles config: %v", err)
	}
	handler, err := newSubagentsHandler(cfg, a2a.NewMemoryTaskStore(), &stubAnswerer{}, nil, nil)
	if err != nil {
		t.Fatalf("build handler: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/a2a/knowledge/.well-known/agent-card.json", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("knowledge card status = %d, want 404 when role is not mounted", rec.Code)
	}
	health := httptest.NewRecorder()
	handler.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if health.Code != http.StatusOK {
		t.Fatalf("healthz status = %d", health.Code)
	}
}

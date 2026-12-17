package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/services/billing/store"
)

// fakeFrontendJWTVerifier accepts the exact test tokens and maps each to a
// browser subject; everything else fails verification.
type fakeFrontendJWTVerifier struct {
	mu       sync.Mutex
	subjects map[string]string
	calls    int
}

func newFrontendJWTVerifier(token, subject string) *fakeFrontendJWTVerifier {
	return &fakeFrontendJWTVerifier{subjects: map[string]string{token: subject}}
}

func (f *fakeFrontendJWTVerifier) Verify(_ context.Context, token string) (authcontext.Principal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	subject, ok := f.subjects[token]
	if !ok || subject == "" {
		return authcontext.Principal{}, errors.New("invalid token")
	}
	return authcontext.Principal{SubjectID: subject}, nil
}

// frontendRecordingLLM returns a plain content reply and records the tool set
// passed to Chat.
type frontendRecordingLLM struct {
	mu        sync.Mutex
	calls     int
	toolNames []string
	reply     string
}

func (r *frontendRecordingLLM) Chat(_ context.Context, _ []Message, tools []Tool) (*Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.toolNames = r.toolNames[:0]
	for _, tool := range tools {
		r.toolNames = append(r.toolNames, tool.Function.Name)
	}
	return contentMsg(r.reply), nil
}

func (r *frontendRecordingLLM) snapshot() (int, map[string]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	set := make(map[string]bool, len(r.toolNames))
	for _, name := range r.toolNames {
		set[name] = true
	}
	return r.calls, set
}

// frontendKnowledgeToolLLM offers a public knowledge tool call first and then
// checks that the tool result was returned before producing a cited reply.
type frontendKnowledgeToolLLM struct {
	mu        sync.Mutex
	calls     int
	tools     map[string]bool
	sawResult bool
}

func (l *frontendKnowledgeToolLLM) Chat(_ context.Context, msgs []Message, tools []Tool) (*Message, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	if l.calls == 1 {
		l.tools = map[string]bool{}
		for _, tool := range tools {
			l.tools[tool.Function.Name] = true
		}
		return toolCallMsg("call_1", platformKnowledgeToolName, `{"query":"优惠券怎么用"}`), nil
	}
	for _, msg := range msgs {
		if msg.Role == "tool" && msg.ToolCallID == "call_1" && strings.Contains(msg.Content, "hits") {
			l.sawResult = true
		}
	}
	return contentMsg("优惠券规则见 [KB-016]。"), nil
}

func postFrontendChat(t *testing.T, h *Handler, body map[string]any, headers map[string]string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal chat body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/chat", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode chat response %q: %v", w.Body.String(), err)
	}
	return w, out
}

func assertFrontendNoPending(t *testing.T, out map[string]any, raw string) {
	t.Helper()
	if out["pending_confirm"] != false {
		t.Fatalf("pending_confirm = %v, want false: %s", out["pending_confirm"], raw)
	}
	value, present := out["pending_action"]
	if !present {
		t.Fatalf("pending_action missing, want JSON null: %s", raw)
	}
	if value != nil {
		t.Fatalf("pending_action = %v, want JSON null: %s", value, raw)
	}
}

func frontendCartWriteCount(fake *fakeTradeServer) int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	n := 0
	for _, path := range fake.paths {
		if path == "/api/cart/lines" {
			n++
		}
	}
	return n
}

func newFrontendCommerceHandler(t *testing.T) (*Handler, *fakeTradeServer, string, func()) {
	t.Helper()
	h, _, _, done := newAgentHandler(t)
	fake, trade := newTestTrade(t)
	// buyerSubjectFromToken decodes the JWT payload for the commerce subject,
	// so use a JWT-shaped token carrying {"sub":"buyer-1"}.
	token := testBuyerJWT("buyer-1")
	h.jwtVerifier = newFrontendJWTVerifier(token, "buyer-1")
	h.commerceBaseURL = trade.URL
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", "add_to_cart", `{"product_id":101,"quantity":2}`),
	}}
	return h, fake, token, done
}

// Fails if browser JWT chat does not enable buyer commerce reads, pass the JWT
// to trade, and forward catalog filters from the search_products tool call.
func TestFrontendBrowserJWTBuyerCommerceReadFlow(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	fake, trade := newTestTrade(t)
	// buyerSubjectFromToken needs a decodable sub claim; literal "eyJ.valid.sig"
	// cannot be parsed by the commerce layer, so use a JWT-shaped buyer token.
	token := testBuyerJWT("buyer-1")
	h.jwtVerifier = newFrontendJWTVerifier(token, "buyer-1")
	h.commerceBaseURL = trade.URL
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", "search_products", `{"query":"模型A","shop_id":7,"kind":"NONE","sort":"price_asc","limit":10,"offset":0}`),
		contentMsg("为您推荐商品 101：模型A，售价 19.90 元。"),
	}}

	w, out := postFrontendChat(t, h, map[string]any{"message": "推荐模型A商品"}, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	reply, _ := out["reply"].(string)
	if !strings.Contains(reply, "101") {
		t.Fatalf("reply = %q, want recommended product", reply)
	}
	for _, hidden := range []string{"trace", "telemetry"} {
		if _, present := out[hidden]; present {
			t.Fatalf("browser response exposes %s: %s", hidden, w.Body.String())
		}
	}
	assertFrontendNoPending(t, out, w.Body.String())

	fake.mu.Lock()
	authHeaders := append([]string(nil), fake.authHeaders...)
	queries := make([]map[string]string, len(fake.catalogQueries))
	for i, q := range fake.catalogQueries {
		copied := make(map[string]string, len(q))
		for k, v := range q {
			copied[k] = v
		}
		queries[i] = copied
	}
	fake.mu.Unlock()
	if len(authHeaders) == 0 {
		t.Fatal("trade received no request")
	}
	for _, auth := range authHeaders {
		if auth != "Bearer "+token {
			t.Fatalf("trade Authorization = %q, want buyer JWT bearer", auth)
		}
	}
	if len(queries) != 1 {
		t.Fatalf("catalog queries = %v, want 1 search request", queries)
	}
	for key, want := range map[string]string{
		"q": "模型A", "shopId": "7", "kind": "NONE", "sort": "price_asc", "limit": "10",
	} {
		if got := queries[0][key]; got != want {
			t.Fatalf("catalog query %s = %q, want %q (query=%v)", key, got, want, queries[0])
		}
	}
	// The reader omits offset when it is zero, which trade treats as 0.
	if got, present := queries[0]["offset"]; present && got != "0" {
		t.Fatalf("catalog query offset = %q, want 0 or omitted", got)
	}
}

// Fails if a plain browser buyer is offered no public knowledge tool, is
// blocked from executing it, or receives citations/process diagnostics.
func TestFrontendBrowserJWTPlainBuyerCanSearchKnowledge(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	h.tb.SetKnowledge(testPlatformKnowledge(t))
	token := testBuyerJWT("buyer-1")
	h.jwtVerifier = newFrontendJWTVerifier(token, "buyer-1")
	llm := &frontendKnowledgeToolLLM{}
	h.llm = llm

	w, out := postFrontendChat(t, h, map[string]any{"message": "优惠券怎么用"}, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	reply, _ := out["reply"].(string)
	if reply != "优惠券规则见。" {
		t.Fatalf("reply = %q, want result with citation stripped for browser user", reply)
	}
	for _, hidden := range []string{"trace", "telemetry"} {
		if _, present := out[hidden]; present {
			t.Fatalf("browser response exposes %s: %s", hidden, w.Body.String())
		}
	}
	llm.mu.Lock()
	calls, tools, sawResult := llm.calls, llm.tools, llm.sawResult
	llm.mu.Unlock()
	if calls != 2 || !tools[platformKnowledgeToolName] || !sawResult {
		t.Fatalf("llm calls=%d tools=%v sawResult=%v, want offered and executed knowledge tool", calls, tools, sawResult)
	}
	for _, name := range []string{"get_balance", "recharge"} {
		if tools[name] {
			t.Fatalf("plain buyer tools must not include %s: %v", name, tools)
		}
	}

	// Fails if browser users see citations or process fields while the admin
	// page is supposed to keep them.
	adminH, _, _, adminDone := newAgentHandler(t)
	defer adminDone()
	adminH.tb.SetKnowledge(testPlatformKnowledge(t))
	adminH.internalToken = "test-internal"
	adminH.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", platformKnowledgeToolName, `{"query":"优惠券怎么用"}`),
		contentMsg("优惠券规则见 [KB-016]。"),
	}}
	aw, aout := postFrontendChat(t, adminH, map[string]any{"message": "优惠券怎么用"}, map[string]string{
		"X-Agent-Internal": "test-internal",
		"X-Agent-Tenant":   "42",
	})
	if aw.Code != http.StatusOK {
		t.Fatalf("admin status = %d, body = %s", aw.Code, aw.Body.String())
	}
	areply, _ := aout["reply"].(string)
	if !strings.Contains(areply, "[KB-016]") {
		t.Fatalf("admin reply = %q, want retained citation", areply)
	}
	atrace, _ := aout["trace"].([]any)
	if len(atrace) != 1 {
		t.Fatalf("admin trace = %v, want one knowledge tool item", aout["trace"])
	}
	if _, ok := aout["telemetry"].(map[string]any); !ok {
		t.Fatalf("admin response missing telemetry: %s", aw.Body.String())
	}
}

func newFrontendWorkspaceAdminServer(t *testing.T) *httptest.Server {
	t.Helper()
	accessBySubject := map[string]store.WorkspaceAccess{
		"buyer-1": {
			WorkspaceID: 7, Kind: store.WorkspaceKindOrganization, Role: store.WorkspaceRoleOwner,
			CanManageMembers: true, CanManageKeys: true, CanUseAI: true, CanViewBilling: true, CanViewUsage: true,
		},
		"dev-1": {
			WorkspaceID: 7, Kind: store.WorkspaceKindOrganization, Role: store.WorkspaceRoleDeveloper,
			CanManageKeys: true, CanUseAI: true, CanViewUsage: true,
		},
		"viewer-1": {
			WorkspaceID: 7, Kind: store.WorkspaceKindOrganization, Role: store.WorkspaceRoleBillingViewer,
			CanViewBilling: true, CanViewUsage: true,
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ai/workspaces/7/access", func(w http.ResponseWriter, r *http.Request) {
		access, ok := accessBySubject[r.Header.Get("X-Market-Subject")]
		w.Header().Set("Content-Type", "application/json")
		if !ok {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "无权访问该工作空间"})
			return
		}
		_ = json.NewEncoder(w).Encode(access)
	})
	mux.HandleFunc("/ai/workspaces/8/access", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "工作空间不存在"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// Fails if workspace role gating exposes billing tools to the wrong role,
// bypasses membership checks, or leaks workspace tools to a plain buyer.
func TestFrontendBrowserJWTWorkspaceRoleGatingAndToolset(t *testing.T) {
	st, db, rdb, done := newAgentStore(t)
	defer done()
	adminSrv := newFrontendWorkspaceAdminServer(t)
	_, trade := newTestTrade(t)
	h := &Handler{
		tb:              NewToolbox(NewAdminClientWithToken(adminSrv.URL, "")),
		st:              st,
		rdb:             rdb,
		log:             slog.New(slog.NewTextHandler(io.Discard, nil)),
		commerceBaseURL: trade.URL,
		jwtVerifier: &fakeFrontendJWTVerifier{subjects: map[string]string{
			"eyJ.valid.sig":      "buyer-1",
			"eyJ.valid.dev":      "dev-1",
			"eyJ.valid.viewer":   "viewer-1",
			"eyJ.valid.outsider": "outsider-1",
		}},
	}

	t.Run("owner gets billing read write tools", func(t *testing.T) {
		llm := &frontendRecordingLLM{reply: "好的，已收到。"}
		h.llm = llm
		w, out := postFrontendChat(t, h, map[string]any{"message": "查余额"}, map[string]string{
			"Authorization":        "Bearer eyJ.valid.sig",
			"X-Agent-Workspace-ID": "7",
		})
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		calls, tools := llm.snapshot()
		if calls != 1 {
			t.Fatalf("llm calls = %d, want 1", calls)
		}
		for _, name := range []string{"get_balance", "recharge"} {
			if !tools[name] {
				t.Fatalf("owner tools missing %s: %v", name, tools)
			}
		}
		for _, name := range []string{"search_products", "add_to_cart"} {
			if tools[name] {
				t.Fatalf("workspace tools must not include commerce tool %s: %v", name, tools)
			}
		}
		sessionID, _ := out["session_id"].(string)
		if sessionID == "" {
			t.Fatalf("session_id missing: %s", w.Body.String())
		}
		var row store.AgentSession
		if err := db.Where("session_id = ?", sessionID).First(&row).Error; err != nil {
			t.Fatalf("query agent_sessions: %v", err)
		}
		if row.TenantID != 7 || row.ActorSubjectID != "buyer-1" {
			t.Fatalf("session row tenant_id=%d actor=%q, want 7/buyer-1", row.TenantID, row.ActorSubjectID)
		}
	})

	t.Run("developer gets read tools only", func(t *testing.T) {
		llm := &frontendRecordingLLM{reply: "好的，已收到。"}
		h.llm = llm
		w, out := postFrontendChat(t, h, map[string]any{"message": "查余额"}, map[string]string{
			"Authorization":        "Bearer eyJ.valid.dev",
			"X-Agent-Workspace-ID": "7",
		})
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		calls, tools := llm.snapshot()
		if calls != 1 {
			t.Fatalf("llm calls = %d, want 1", calls)
		}
		if !tools["get_balance"] {
			t.Fatalf("developer tools missing get_balance: %v", tools)
		}
		for _, name := range []string{"recharge", "search_products", "add_to_cart"} {
			if tools[name] {
				t.Fatalf("developer tools must not include %s: %v", name, tools)
			}
		}
		_ = out
	})

	t.Run("billing viewer is forbidden before llm", func(t *testing.T) {
		llm := &frontendRecordingLLM{reply: "不应被调用"}
		h.llm = llm
		w, out := postFrontendChat(t, h, map[string]any{"message": "查余额"}, map[string]string{
			"Authorization":        "Bearer eyJ.valid.viewer",
			"X-Agent-Workspace-ID": "7",
		})
		if w.Code != http.StatusForbidden {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		if out["error"] != "当前工作空间角色不能使用 AI" {
			t.Fatalf("error = %v, want role refusal", out["error"])
		}
		calls, _ := llm.snapshot()
		if calls != 0 {
			t.Fatalf("llm calls = %d, want 0", calls)
		}
	})

	t.Run("non-member workspace is forbidden", func(t *testing.T) {
		llm := &frontendRecordingLLM{reply: "不应被调用"}
		h.llm = llm
		w, out := postFrontendChat(t, h, map[string]any{"message": "查余额"}, map[string]string{
			"Authorization":        "Bearer eyJ.valid.outsider",
			"X-Agent-Workspace-ID": "7",
		})
		if w.Code != http.StatusForbidden {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		if out["error"] != "工作空间不可用或无权访问" {
			t.Fatalf("error = %v, want workspace refusal", out["error"])
		}
		calls, _ := llm.snapshot()
		if calls != 0 {
			t.Fatalf("llm calls = %d, want 0", calls)
		}
	})

	t.Run("unknown workspace 404 maps to forbidden", func(t *testing.T) {
		llm := &frontendRecordingLLM{reply: "不应被调用"}
		h.llm = llm
		w, out := postFrontendChat(t, h, map[string]any{"message": "查余额"}, map[string]string{
			"Authorization":        "Bearer eyJ.valid.sig",
			"X-Agent-Workspace-ID": "8",
		})
		if w.Code != http.StatusForbidden {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		if out["error"] != "工作空间不可用或无权访问" {
			t.Fatalf("error = %v, want workspace refusal", out["error"])
		}
		calls, _ := llm.snapshot()
		if calls != 0 {
			t.Fatalf("llm calls = %d, want 0", calls)
		}
	})

	t.Run("plain buyer gets commerce tools only", func(t *testing.T) {
		llm := &frontendRecordingLLM{reply: "好的，已收到。"}
		h.llm = llm
		w, out := postFrontendChat(t, h, map[string]any{"message": "推荐商品"}, map[string]string{
			"Authorization": "Bearer eyJ.valid.sig",
		})
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		calls, tools := llm.snapshot()
		if calls != 1 {
			t.Fatalf("llm calls = %d, want 1", calls)
		}
		for _, name := range []string{"search_products", "add_to_cart"} {
			if !tools[name] {
				t.Fatalf("buyer tools missing %s: %v", name, tools)
			}
		}
		for _, name := range []string{"get_balance", "recharge"} {
			if tools[name] {
				t.Fatalf("buyer tools must not include %s: %v", name, tools)
			}
		}
		if out["reply"] != "好的，已收到。" {
			t.Fatalf("reply = %v", out["reply"])
		}
	})
}

// Fails if browser JWT add_to_cart preview, confirmation, or replay breaks the
// public pending_action contract or executes the cart write more than once.
func TestFrontendBrowserJWTAddToCartPreviewConfirmReplay(t *testing.T) {
	h, fake, token, done := newFrontendCommerceHandler(t)
	defer done()

	w, out := postFrontendChat(t, h, map[string]any{"message": "把商品101加两件到购物车"}, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body = %s", w.Code, w.Body.String())
	}
	if out["pending_confirm"] != true || out["pending_tool"] != "add_to_cart" {
		t.Fatalf("preview pending fields = %v", out)
	}
	action, ok := out["pending_action"].(map[string]any)
	if !ok || action == nil {
		t.Fatalf("pending_action = %v, want object", out["pending_action"])
	}
	if len(action) != 4 {
		t.Fatalf("pending_action keys = %v, want exactly tool/args/preview/expires_at", action)
	}
	for _, key := range []string{"tool", "args", "preview", "expires_at"} {
		if _, present := action[key]; !present {
			t.Fatalf("pending_action missing %s: %v", key, action)
		}
	}
	if action["tool"] != "add_to_cart" {
		t.Fatalf("pending_action.tool = %v, want add_to_cart", action["tool"])
	}
	args, _ := action["args"].(map[string]any)
	if args["product_id"] != float64(101) || args["quantity"] != float64(2) || args["cart_version"] != float64(4) {
		t.Fatalf("pending_action.args = %v, want product_id=101 quantity=2 cart_version=4", args)
	}
	preview, _ := action["preview"].(string)
	if !strings.Contains(preview, "101") {
		t.Fatalf("pending_action.preview = %q, want product id", preview)
	}
	expiresRaw, _ := action["expires_at"].(string)
	expiresAt, err := time.Parse(time.RFC3339, expiresRaw)
	if err != nil {
		t.Fatalf("pending_action.expires_at = %q: %v", expiresRaw, err)
	}
	now := time.Now()
	if !expiresAt.After(now) || expiresAt.After(now.Add(6*time.Minute)) {
		t.Fatalf("pending_action.expires_at = %v, want in the future within 6m (now=%v)", expiresAt, now)
	}
	rawPreview := w.Body.String()
	for _, leak := range []string{"commerce_token", "idem_key", "tenant_id"} {
		if strings.Contains(rawPreview, leak) {
			t.Fatalf("preview response leaked %q: %s", leak, rawPreview)
		}
	}
	sessionID, _ := out["session_id"].(string)
	if sessionID == "" {
		t.Fatalf("session_id missing: %s", rawPreview)
	}

	w, out = postFrontendChat(t, h, map[string]any{"session_id": sessionID, "message": "确认"}, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("confirm status = %d, body = %s", w.Code, w.Body.String())
	}
	assertFrontendNoPending(t, out, w.Body.String())
	reply, _ := out["reply"].(string)
	if !strings.Contains(reply, "已加入购物车") {
		t.Fatalf("confirm reply = %q, want 已加入购物车", reply)
	}
	fake.mu.Lock()
	cartBodies := append([]map[string]any(nil), fake.cartBodies...)
	authHeaders := append([]string(nil), fake.authHeaders...)
	fake.mu.Unlock()
	if len(cartBodies) != 1 || cartBodies[0]["quantity"] != float64(2) || cartBodies[0]["productId"] != float64(101) {
		t.Fatalf("cart bodies = %v, want one line productId=101 quantity=2", cartBodies)
	}
	if len(authHeaders) == 0 {
		t.Fatal("trade received no request during preview/confirm")
	}
	for _, auth := range authHeaders {
		if auth != "Bearer "+token {
			t.Fatalf("trade Authorization = %q, want buyer JWT bearer", auth)
		}
	}

	w, out = postFrontendChat(t, h, map[string]any{"session_id": sessionID, "message": "确认"}, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("replay status = %d, body = %s", w.Code, w.Body.String())
	}
	assertFrontendNoPending(t, out, w.Body.String())
	reply, _ = out["reply"].(string)
	if !strings.Contains(reply, "当前没有待确认操作") {
		t.Fatalf("replay reply = %q, want 当前没有待确认操作", reply)
	}
	if got := frontendCartWriteCount(fake); got != 1 {
		t.Fatalf("cart writes = %d, want 1", got)
	}
}

// Fails if server-side expiry of a stored commerce preview can still execute
// a cart write or leaves reusable pending state behind.
func TestFrontendBrowserJWTExpiredPendingCannotConfirm(t *testing.T) {
	h, fake, token, done := newFrontendCommerceHandler(t)
	defer done()

	w, out := postFrontendChat(t, h, map[string]any{"message": "把商品101加两件到购物车"}, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body = %s", w.Code, w.Body.String())
	}
	if out["pending_confirm"] != true {
		t.Fatalf("preview pending_confirm = %v, want true", out["pending_confirm"])
	}
	sessionID, _ := out["session_id"].(string)
	if sessionID == "" {
		t.Fatalf("session_id missing: %s", w.Body.String())
	}

	ctx := context.Background()
	key := sessionKey(sessionID)
	raw, err := h.rdb.Get(ctx, key).Result()
	if err != nil {
		t.Fatalf("read session %s: %v", key, err)
	}
	var stored map[string]any
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatalf("decode session %s: %v", key, err)
	}
	pending, ok := stored["pending_action"].(map[string]any)
	if !ok || pending == nil {
		t.Fatalf("stored session pending_action = %v, want object: %s", stored["pending_action"], raw)
	}
	pending["expires_at"] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	updated, err := json.Marshal(stored)
	if err != nil {
		t.Fatalf("encode session: %v", err)
	}
	if err := h.rdb.Set(ctx, key, updated, sessionTTL).Err(); err != nil {
		t.Fatalf("write session %s: %v", key, err)
	}

	w, out = postFrontendChat(t, h, map[string]any{"session_id": sessionID, "message": "确认"}, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("expired confirm status = %d, body = %s", w.Code, w.Body.String())
	}
	assertFrontendNoPending(t, out, w.Body.String())
	reply, _ := out["reply"].(string)
	if !strings.Contains(reply, "过期") || !strings.Contains(reply, "没有做任何改动") {
		t.Fatalf("expired confirm reply = %q, want 过期 and 没有做任何改动", reply)
	}
	if got := frontendCartWriteCount(fake); got != 0 {
		t.Fatalf("cart writes after expiry = %d, want 0", got)
	}

	w, out = postFrontendChat(t, h, map[string]any{"session_id": sessionID, "message": "确认"}, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("second confirm status = %d, body = %s", w.Code, w.Body.String())
	}
	assertFrontendNoPending(t, out, w.Body.String())
	reply, _ = out["reply"].(string)
	if !strings.Contains(reply, "当前没有待确认操作") {
		t.Fatalf("second confirm reply = %q, want 当前没有待确认操作", reply)
	}
	if got := frontendCartWriteCount(fake); got != 0 {
		t.Fatalf("cart writes after second confirm = %d, want 0", got)
	}
}

// Fails if a Billing authorization outage is reported as a membership refusal:
// the frontend retries 503 but shows a forbidden state for 403.
func TestFrontendBrowserJWTWorkspaceAuthorizationUnavailableIs503(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"billing server error", http.StatusInternalServerError, `{"error":"db down"}`},
		{"billing unauthorized", http.StatusUnauthorized, `{"error":"invalid control token"}`},
		{"billing invalid response", http.StatusOK, `not-json`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adminSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer adminSrv.Close()
			h := &Handler{
				tb:          NewToolbox(NewAdminClientWithToken(adminSrv.URL, "")),
				log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
				jwtVerifier: newFrontendJWTVerifier("eyJ.valid.sig", "buyer-1"),
			}
			w, out := postFrontendChat(t, h, map[string]any{"message": "查余额"}, map[string]string{
				"Authorization":        "Bearer eyJ.valid.sig",
				"X-Agent-Workspace-ID": "7",
			})
			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
			}
			if out["error"] != "workspace authorization unavailable" {
				t.Fatalf("error = %v, want workspace authorization unavailable", out["error"])
			}
		})
	}

	t.Run("billing unreachable", func(t *testing.T) {
		adminSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		adminSrv.Close()
		h := &Handler{
			tb:          NewToolbox(NewAdminClientWithToken(adminSrv.URL, "")),
			log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
			jwtVerifier: newFrontendJWTVerifier("eyJ.valid.sig", "buyer-1"),
		}
		w, out := postFrontendChat(t, h, map[string]any{"message": "查余额"}, map[string]string{
			"Authorization":        "Bearer eyJ.valid.sig",
			"X-Agent-Workspace-ID": "7",
		})
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		if out["error"] != "workspace authorization unavailable" {
			t.Fatalf("error = %v, want workspace authorization unavailable", out["error"])
		}
	})
}

// Fails if browser JWT error responses leak diagnostics or omit session state
// needed to recover from a 500.
func TestFrontendBrowserJWTErrorsOmitDiagnosticsAndKeepSession(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	token := testBuyerJWT("buyer-1")
	h.jwtVerifier = newFrontendJWTVerifier(token, "buyer-1")
	h.llm = &frontendRecordingLLM{reply: "ok"}

	t.Run("empty message error has no telemetry", func(t *testing.T) {
		w, out := postFrontendChat(t, h, map[string]any{"message": "   "}, map[string]string{
			"Authorization": "Bearer " + token,
		})
		if w.Code != http.StatusBadRequest || out["error"] != "message 不能为空" {
			t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
		}
		for _, hidden := range []string{"trace", "telemetry"} {
			if _, present := out[hidden]; present {
				t.Fatalf("browser error exposes %s: %s", hidden, w.Body.String())
			}
		}
	})

	t.Run("malformed json error has no telemetry", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/chat", strings.NewReader("{"))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v body=%s", err, w.Body.String())
		}
		if w.Code != http.StatusBadRequest || out["error"] != "bad json body" {
			t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
		}
		for _, hidden := range []string{"trace", "telemetry"} {
			if _, present := out[hidden]; present {
				t.Fatalf("browser error exposes %s: %s", hidden, w.Body.String())
			}
		}
	})

	t.Run("session read failure keeps session and pending fields", func(t *testing.T) {
		broken := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", DialTimeout: 50 * time.Millisecond, MaxRetries: 0})
		defer broken.Close()
		h.rdb = broken
		w, out := postFrontendChat(t, h, map[string]any{"session_id": "sid_err", "message": "你好"}, map[string]string{
			"Authorization": "Bearer " + token,
		})
		if w.Code != http.StatusInternalServerError || out["error"] != "session 读取失败" {
			t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
		}
		if out["session_id"] != "sid_err" {
			t.Fatalf("session_id = %v, want sid_err", out["session_id"])
		}
		for _, key := range []string{"pending_confirm", "pending_preview", "pending_tool", "pending_action"} {
			if _, present := out[key]; !present {
				t.Fatalf("500 body missing %s: %s", key, w.Body.String())
			}
		}
		for _, hidden := range []string{"trace", "telemetry"} {
			if _, present := out[hidden]; present {
				t.Fatalf("browser 500 exposes %s: %s", hidden, w.Body.String())
			}
		}
	})
}

func TestFrontendBrowserJWTAcceptsLowercaseBearerScheme(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	token := testBuyerJWT("buyer-1")
	h.jwtVerifier = newFrontendJWTVerifier(token, "buyer-1")
	h.llm = &frontendRecordingLLM{reply: "好的"}
	w, out := postFrontendChat(t, h, map[string]any{"message": "你好"}, map[string]string{
		"Authorization": "bearer " + token,
	})
	if w.Code != http.StatusOK || out["reply"] != "好的" {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
}

type failingChatLLM struct {
	err error
}

func (f failingChatLLM) Chat(context.Context, []Message, []Tool) (*Message, error) {
	return nil, f.err
}

// Fails if browser JWT 500 responses expose internal upstream/Redis errors in
// JSON or SSE bodies.
func TestFrontendBrowserJWTProcessErrorsAreRedacted(t *testing.T) {
	secret := "upstream http://llm.internal:8080/secret 401 token=top-secret"
	t.Run("json", func(t *testing.T) {
		h, _, _, done := newAgentHandler(t)
		defer done()
		token := testBuyerJWT("buyer-1")
		h.jwtVerifier = newFrontendJWTVerifier(token, "buyer-1")
		h.llm = failingChatLLM{err: errors.New(secret)}

		w, out := postFrontendChat(t, h, map[string]any{"message": "你好"}, map[string]string{
			"Authorization": "Bearer " + token,
		})
		if w.Code != http.StatusInternalServerError || out["error"] != "服务暂不可用，请稍后重试。" {
			t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
		}
		for _, leak := range []string{"llm.internal", "top-secret", "trace", "telemetry"} {
			if strings.Contains(w.Body.String(), leak) {
				t.Fatalf("browser 500 leaked %q: %s", leak, w.Body.String())
			}
		}
	})

	t.Run("sse", func(t *testing.T) {
		h, _, _, done := newAgentHandler(t)
		defer done()
		token := testBuyerJWT("buyer-1")
		h.jwtVerifier = newFrontendJWTVerifier(token, "buyer-1")
		h.llm = failingChatLLM{err: errors.New(secret)}

		raw, _ := json.Marshal(map[string]any{"message": "你好", "stream": true})
		req := httptest.NewRequest(http.MethodPost, "/chat", bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		body := w.Body.String()
		if !strings.Contains(body, "服务暂不可用，请稍后重试。") {
			t.Fatalf("SSE error body missing safe message: %s", body)
		}
		for _, leak := range []string{"llm.internal", "top-secret", "trace", "telemetry"} {
			if strings.Contains(body, leak) {
				t.Fatalf("browser SSE leaked %q: %s", leak, body)
			}
		}
	})
}

// Fails if a forged X-Agent-Internal header disables browser diagnostic
// stripping on pre-identity errors.
func TestForgedInternalHeaderDoesNotExposeBrowserTelemetry(t *testing.T) {
	h := &Handler{internalToken: "real-internal-secret"}
	token := testBuyerJWT("buyer-1")
	for _, header := range []string{"forged", "real-internal-secret"} {
		req := httptest.NewRequest(http.MethodPost, "/chat", strings.NewReader("{"))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Agent-Internal", header)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("header %q status = %d, body = %s", header, w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v body=%s", err, w.Body.String())
		}
		_, hasTelemetry := out["telemetry"]
		if header == "forged" && hasTelemetry {
			t.Fatalf("forged internal header exposed telemetry: %s", w.Body.String())
		}
		if header == "real-internal-secret" && !hasTelemetry {
			t.Fatalf("valid internal token lost admin telemetry: %s", w.Body.String())
		}
	}
}

// Fails if an oversized client session_id reaches MySQL/Redis and fails later
// as a 500 instead of returning 400 before storage.
func TestFrontendBrowserJWTSessionIDLengthIsValidated(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	token := testBuyerJWT("buyer-1")
	h.jwtVerifier = newFrontendJWTVerifier(token, "buyer-1")
	h.llm = &frontendRecordingLLM{reply: "ok"}

	w, out := postFrontendChat(t, h, map[string]any{
		"session_id": strings.Repeat("会", 65),
		"message":    "你好",
	}, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if w.Code != http.StatusBadRequest || out["error"] != "session_id 长度不能超过 64 个字符" {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	for _, hidden := range []string{"trace", "telemetry"} {
		if _, present := out[hidden]; present {
			t.Fatalf("browser error exposes %s: %s", hidden, w.Body.String())
		}
	}
}

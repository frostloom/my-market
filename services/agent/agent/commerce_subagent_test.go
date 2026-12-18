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
)

var testCommerceSkills = []struct {
	id    string
	local string
}{
	{"commerce.search_products", "search_products"},
	{"commerce.compare_products", "compare_products"},
	{"commerce.get_order", "get_order"},
	{"commerce.get_after_sale", "get_after_sale"},
	{"commerce.get_coupons", "get_coupons"},
}

func testCommerceInputSchema(local string) map[string]any {
	switch local {
	case "search_products":
		return map[string]any{
			"type": "object", "additionalProperties": false,
			"properties": map[string]any{
				"query":   map[string]any{"type": "string"},
				"shop_id": map[string]any{"type": "integer"},
				"limit":   map[string]any{"type": "integer"},
				"offset":  map[string]any{"type": "integer"},
			},
		}
	case "compare_products":
		return map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"product_ids"},
			"properties": map[string]any{
				"product_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
			},
		}
	case "get_order", "get_after_sale":
		return map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"order_id"},
			"properties": map[string]any{"order_id": map[string]any{"type": "string", "minLength": 1, "maxLength": 64}},
		}
	default:
		return map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{}}
	}
}

func testCommerceCard(baseURL string) a2a.AgentCard {
	skills := make([]a2a.Skill, 0, len(testCommerceSkills))
	for _, s := range testCommerceSkills {
		skills = append(skills, a2a.Skill{
			ID:                s.id,
			Name:              s.local,
			Description:       "只读查询：" + s.local,
			DisplayName:       "商城只读",
			RunningLabel:      "正在查询商城",
			InputSchema:       testCommerceInputSchema(s.local),
			OutputSchema:      map[string]any{"type": "object", "additionalProperties": false, "required": []string{"summary"}, "properties": map[string]any{"summary": map[string]any{"type": "string"}}},
			NeedsReasoning:    false,
			CancelPolicy:      "cancellable",
			ConfirmationLevel: 1,
			ReplacesLocalTool: s.local,
		})
	}
	return a2a.AgentCard{
		ProtocolVersion: a2a.ProtocolVersion,
		ID:              "commerce",
		Name:            "commerce",
		Description:     "商城只读子 Agent",
		Version:         "1.0.0",
		URL:             baseURL,
		Skills:          skills,
	}
}

type fakeCommerceSubagent struct {
	mu          sync.Mutex
	calls       int
	skill       string
	buyerToken  string
	input       string
	failSkill   string
	failMessage string
}

func (f *fakeCommerceSubagent) snapshot() (int, string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, f.skill, f.buyerToken
}

func (f *fakeCommerceSubagent) lastInput() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.input
}

func (f *fakeCommerceSubagent) setFailure(skill, message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failSkill = skill
	f.failMessage = message
}

func newTestCommerceSubagentServer(t *testing.T, rec *fakeCommerceSubagent) *httptest.Server {
	t.Helper()
	card := testCommerceCard("http://subagent.test/a2a/commerce")
	handlers := map[string]a2a.SkillHandler{}
	for _, s := range testCommerceSkills {
		skillID := s.id
		handlers[skillID] = func(ctx context.Context, req a2a.SkillRequest) (a2a.SkillResult, error) {
			token, _ := a2a.BuyerTokenFromContext(ctx)
			rec.mu.Lock()
			rec.calls++
			rec.skill = req.Skill
			rec.buyerToken = token
			rec.input = string(req.Input)
			fail := rec.failSkill == skillID
			failMessage := rec.failMessage
			rec.mu.Unlock()
			if fail {
				return a2a.SkillResult{
					State:         a2a.TaskFailed,
					StatusMessage: failMessage,
					Error:         &a2a.TaskError{Code: a2a.TaskErrorCodeUserFacing, Message: failMessage},
				}, nil
			}
			summary := "商城只读结果"
			if skillID == "commerce.get_coupons" {
				summary = "优惠券 11：满100减10（状态 AVAILABLE）"
			}
			data, _ := json.Marshal(map[string]string{"summary": summary})
			return a2a.SkillResult{
				State: a2a.TaskCompleted,
				Artifacts: []a2a.Artifact{{
					Name:     "commerce_result",
					MIMEType: "application/json",
					Data:     data,
				}},
			}, nil
		}
	}
	server, err := a2a.NewServer("commerce", card, a2a.NewMemoryTaskStore(), testA2AControlToken, testA2ASecret(), handlers)
	if err != nil {
		t.Fatalf("new a2a server: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/a2a/commerce", server.Handler())
	mux.Handle("/a2a/commerce/", server.Handler())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func registerCommerceSubagent(t *testing.T, baseURL string) *SubagentRegistry {
	t.Helper()
	registry := NewSubagentRegistry(testA2AControlToken, testA2ASecret())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := registry.Register(ctx, baseURL); err != nil {
		t.Fatalf("register commerce subagent: %v", err)
	}
	return registry
}

func TestCommerceReadSubagentReplacesLocalReadToolsOnlyWithBuyer(t *testing.T) {
	rec := &fakeCommerceSubagent{}
	ts := newTestCommerceSubagentServer(t, rec)
	registry := registerCommerceSubagent(t, ts.URL+"/a2a/commerce")
	for _, s := range testCommerceSkills {
		if !registry.HasLocalReplacement(s.local) {
			t.Fatalf("local tool %q not marked replaced", s.local)
		}
	}
	if len(registry.Tools()) != len(testCommerceSkills) {
		t.Fatalf("remote tools = %d, want %d", len(registry.Tools()), len(testCommerceSkills))
	}

	h := &Handler{}
	h.SetSubagents(true, registry)
	if tools := h.availableTools(context.Background()); len(tools) != 0 {
		t.Fatalf("remote commerce tools offered without buyer identity: %+v", tools)
	}

	token := testBuyerJWT("buyer-1")
	runtime, err := NewCommerceRuntime("http://trade.test", token)
	if err != nil {
		t.Fatalf("NewCommerceRuntime: %v", err)
	}
	ctx := WithCommerceRuntime(context.Background(), runtime)
	tools := h.availableTools(ctx)
	got := map[string]bool{}
	for _, tool := range tools {
		got[tool.Function.Name] = true
	}
	for _, s := range testCommerceSkills {
		if got[s.local] {
			t.Fatalf("replaced local read tool %q still offered", s.local)
		}
		remote := remoteSkillToolName("commerce", s.id)
		if !got[remote] {
			t.Fatalf("remote commerce tool %q not offered: %v", remote, got)
		}
	}
	for _, keep := range []string{commerceAddToCart, commerceRequestAfterSale} {
		if !got[keep] {
			t.Fatalf("commerce write tool %q lost when read tools were replaced", keep)
		}
	}
}

func TestCommerceSubagentChatForwardsBuyerBearerAndReturnsArtifact(t *testing.T) {
	h, _, db, done := newAgentHandler(t)
	defer done()
	rec := &fakeCommerceSubagent{}
	ts := newTestCommerceSubagentServer(t, rec)
	registry := registerCommerceSubagent(t, ts.URL+"/a2a/commerce")
	h.SetSubagents(true, registry)
	h.commerceBaseURL = "http://trade.invalid"
	const remoteTool = "subagent__commerce__commerce_get_coupons"
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", remoteTool, `{}`),
		contentMsg("您有一张满100减10优惠券。"),
	}}
	token := testBuyerJWT("buyer-1")
	w, out := postChatForTest(t, h, map[string]any{"message": "看看我的优惠券"}, token)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(out["reply"].(string), "优惠券") {
		t.Fatalf("reply = %v", out["reply"])
	}
	calls, skill, gotToken := rec.snapshot()
	if calls != 1 || skill != "commerce.get_coupons" || gotToken != token {
		t.Fatalf("subagent calls=%d skill=%q token=%q, want one call with buyer bearer", calls, skill, gotToken)
	}
	trace, _ := out["trace"].([]any)
	if len(trace) != 1 || trace[0].(map[string]any)["tool"] != remoteTool {
		t.Fatalf("trace = %v", trace)
	}
	if got := countAudit(t, db, "session_id = ? AND tool = ? AND outcome = ?", out["session_id"], remoteTool, "success"); got != 1 {
		t.Fatalf("success audit rows = %d, want 1", got)
	}
}

func TestCommerceSubagentChatWithoutBuyerBlocksRemoteTool(t *testing.T) {
	h, _, db, done := newAgentHandler(t)
	defer done()
	rec := &fakeCommerceSubagent{}
	ts := newTestCommerceSubagentServer(t, rec)
	registry := registerCommerceSubagent(t, ts.URL+"/a2a/commerce")
	h.SetSubagents(true, registry)
	h.commerceBaseURL = "http://trade.invalid"
	const remoteTool = "subagent__commerce__commerce_get_coupons"
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", remoteTool, `{}`),
		contentMsg("请登录商城买家后重试。"),
	}}
	w, out := postChatForTest(t, h, map[string]any{"message": "看看我的优惠券"}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", w.Code, w.Body.String())
	}
	if calls, _, _ := rec.snapshot(); calls != 0 {
		t.Fatalf("commerce subagent called %d times without buyer identity", calls)
	}
	trace, _ := out["trace"].([]any)
	if len(trace) != 1 {
		t.Fatalf("trace = %v, want one blocked tool item", out["trace"])
	}
	item := trace[0].(map[string]any)
	if item["outcome"] != "failure" || !strings.Contains(fmt.Sprint(item["result"]), "错误") {
		t.Fatalf("blocked trace item = %v", item)
	}
	if got := countAudit(t, db, "session_id = ? AND tool = ? AND outcome = ?", out["session_id"], remoteTool, "failure"); got != 1 {
		t.Fatalf("failure audit rows = %d, want 1", got)
	}
}

func TestCommerceSubagentChatSurfacesUserFacingFailureToModel(t *testing.T) {
	h, _, db, done := newAgentHandler(t)
	defer done()
	rec := &fakeCommerceSubagent{}
	rec.setFailure("commerce.get_order", "没有找到对应的商城记录。")
	ts := newTestCommerceSubagentServer(t, rec)
	registry := registerCommerceSubagent(t, ts.URL+"/a2a/commerce")
	h.SetSubagents(true, registry)
	h.commerceBaseURL = "http://trade.invalid"
	const remoteTool = "subagent__commerce__commerce_get_order"
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", remoteTool, `{"order_id":"404"}`),
		contentMsg("没有找到这笔订单，请核对订单号后再试。"),
	}}
	w, out := postChatForTest(t, h, map[string]any{"message": "查订单 404"}, testBuyerJWT("buyer-1"))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(out["reply"].(string), "核对订单号") {
		t.Fatalf("reply = %v, want model response after user-facing tool failure", out["reply"])
	}
	calls, _, _ := rec.snapshot()
	if calls != 1 {
		t.Fatalf("subagent calls = %d, want 1", calls)
	}
	trace, _ := out["trace"].([]any)
	if len(trace) != 1 {
		t.Fatalf("trace = %v, want one tool item", out["trace"])
	}
	item := trace[0].(map[string]any)
	if item["outcome"] != "failure" || !strings.Contains(fmt.Sprint(item["result"]), "没有找到对应的商城记录。") {
		t.Fatalf("trace item = %v, want user-facing failure surfaced as tool result", item)
	}
	if got := countAudit(t, db, "session_id = ? AND tool = ? AND outcome = ?", out["session_id"], remoteTool, "failure"); got != 1 {
		t.Fatalf("failure audit rows = %d, want 1", got)
	}
}

func TestCommerceSubagentNormalizesNumericStringArguments(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	rec := &fakeCommerceSubagent{}
	ts := newTestCommerceSubagentServer(t, rec)
	registry := registerCommerceSubagent(t, ts.URL+"/a2a/commerce")
	h.SetSubagents(true, registry)
	h.commerceBaseURL = "http://trade.invalid"
	const remoteTool = "subagent__commerce__commerce_compare_products"
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", remoteTool, `{"product_ids":["101","102"]}`),
		contentMsg("比较完成。"),
	}}
	w, _ := postChatForTest(t, h, map[string]any{"message": "比较 101 和 102"}, testBuyerJWT("buyer-1"))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", w.Code, w.Body.String())
	}
	if calls, _, _ := rec.snapshot(); calls != 1 {
		t.Fatalf("subagent calls = %d, want 1", calls)
	}
	if got := rec.lastInput(); got != `{"product_ids":[101,102]}` {
		t.Fatalf("subagent input = %s, want numeric ids", got)
	}
}

func TestCommerceSubagentRejectsNonNumericStringArguments(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	rec := &fakeCommerceSubagent{}
	ts := newTestCommerceSubagentServer(t, rec)
	registry := registerCommerceSubagent(t, ts.URL+"/a2a/commerce")
	h.SetSubagents(true, registry)
	h.commerceBaseURL = "http://trade.invalid"
	const remoteTool = "subagent__commerce__commerce_compare_products"
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", remoteTool, `{"product_ids":["abc"]}`),
		contentMsg("请提供数字商品 ID。"),
	}}
	w, out := postChatForTest(t, h, map[string]any{"message": "比较 abc"}, testBuyerJWT("buyer-1"))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", w.Code, w.Body.String())
	}
	if calls, _, _ := rec.snapshot(); calls != 0 {
		t.Fatalf("subagent calls = %d, want 0", calls)
	}
	trace, _ := out["trace"].([]any)
	if len(trace) != 1 || trace[0].(map[string]any)["result"] != subagentInvalidParamsReply {
		t.Fatalf("trace = %v, want invalid params failure", out["trace"])
	}
}

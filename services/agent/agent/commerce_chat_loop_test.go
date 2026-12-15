package agent

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func postChatForTest(t *testing.T, h *Handler, body map[string]any, buyerToken string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/chat", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-test-key-1")
	if buyerToken != "" {
		req.Header.Set(BuyerAuthorizationHeader, "Bearer "+buyerToken)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w, out
}

// Fails if the chat loop does not execute a commerce read tool with the buyer
// header's bearer rather than the tenant API key.
func TestAgentChatCommerceReadTool(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	fake, trade := newTestTrade(t)
	h.commerceBaseURL = trade.URL
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", "get_coupons", `{}`),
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
	trace, _ := out["trace"].([]any)
	if len(trace) != 1 || trace[0].(map[string]any)["tool"] != "get_coupons" {
		t.Fatalf("trace = %v", trace)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.authHeaders) == 0 || fake.authHeaders[0] != "Bearer "+token {
		t.Fatalf("trade auth headers = %v, want buyer bearer", fake.authHeaders)
	}
}

// Fails if a commerce write preview is not parked in session state with its
// confirmation token, or if replying "确认" does not execute it once.
func TestAgentChatCommerceWritePreviewAndConfirm(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	fake, trade := newTestTrade(t)
	h.commerceBaseURL = trade.URL
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", "add_to_cart", `{"product_id":101,"quantity":2}`),
	}}
	token := testBuyerJWT("buyer-1")
	w, out := postChatForTest(t, h, map[string]any{"message": "把商品101加两件到购物车"}, token)
	if w.Code != http.StatusOK {
		t.Fatalf("preview status %d body=%s", w.Code, w.Body.String())
	}
	if out["pending_confirm"] != true || out["pending_tool"] != "add_to_cart" {
		t.Fatalf("preview response = %v", out)
	}
	if !strings.Contains(out["pending_preview"].(string), "101") {
		t.Fatalf("preview text = %v", out["pending_preview"])
	}
	sessionID, _ := out["session_id"].(string)

	w, out = postChatForTest(t, h, map[string]any{"session_id": sessionID, "message": "确认"}, token)
	if w.Code != http.StatusOK {
		t.Fatalf("confirm status %d body=%s", w.Code, w.Body.String())
	}
	if out["pending_confirm"] != false {
		t.Fatalf("confirm response = %v", out)
	}
	if !strings.Contains(out["reply"].(string), "已加入购物车") {
		t.Fatalf("confirm reply = %v", out["reply"])
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.cartBodies) != 1 || fake.cartBodies[0]["quantity"] != float64(2) {
		t.Fatalf("cart bodies = %v", fake.cartBodies)
	}
}

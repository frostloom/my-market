package agent

import (
	"net/http"
	"testing"

	"github.com/frostloom/my-market/libs/go/authcontext"
)

func TestOpenAuthChatsWithoutCredentialAsLocalUser(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	h.SetOpenAuth(true)
	h.llm = &scriptedLLM{steps: []*Message{contentMsg("你好")}}

	w, out := postFrontendChat(t, h, map[string]any{"message": "你好"}, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if reply, _ := out["reply"].(string); reply != "你好" {
		t.Fatalf("reply = %q, want 你好", reply)
	}
}

func TestOpenCommerceRuntimeUsesLocalBuyer(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	fake, trade := newTestTrade(t)
	h.SetOpenAuth(true)
	h.commerceBaseURL = trade.URL
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", "search_products", `{"query":"模型A"}`),
		contentMsg("找到了模型A。"),
	}}
	w, _ := postFrontendChat(t, h, map[string]any{"message": "推荐模型A"}, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	fake.mu.Lock()
	authHeaders := append([]string(nil), fake.authHeaders...)
	fake.mu.Unlock()
	if len(authHeaders) == 0 {
		t.Fatal("trade received no commerce request")
	}
	for _, got := range authHeaders {
		if got != "Bearer "+authcontext.LocalSubjectID {
			t.Fatalf("trade Authorization = %q, want local buyer bearer", got)
		}
	}
}

package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/frostloom/my-market/services/billing/store"
)

func TestBrowserChatArchivesMessagesWithCitationsRemoved(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	token := testBuyerJWT("buyer-1")
	h.jwtVerifier = newFrontendJWTVerifier(token, "buyer-1")
	h.llm = &scriptedLLM{steps: []*Message{contentMsg("优惠券规则见 [KB-016]。")}}

	w, out := postFrontendChat(t, h, map[string]any{"message": "优惠券怎么用"}, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if w.Code != 200 {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	sid, _ := out["session_id"].(string)
	if sid == "" {
		t.Fatalf("missing session id: %s", w.Body.String())
	}
	page, err := h.st.ListSubjectMessageHistory(context.Background(), "buyer-1", store.MessageHistoryQuery{SessionID: sid})
	if err != nil {
		t.Fatalf("ListSubjectMessageHistory: %v", err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("archived items = %d, want 2: %+v", len(page.Items), page.Items)
	}
	if page.Items[0].Role != store.MessageRoleAssistant || page.Items[1].Role != store.MessageRoleUser {
		t.Fatalf("roles = %s, %s; want newest assistant then user", page.Items[0].Role, page.Items[1].Role)
	}
	if strings.Contains(page.Items[0].Content, "KB-") || page.Items[0].Content != "优惠券规则见。" {
		t.Fatalf("assistant archive = %q, want sanitized reply", page.Items[0].Content)
	}
	if page.Items[1].Content != "优惠券怎么用" || page.Items[0].SessionID != sid {
		t.Fatalf("archived user/session = %+v", page.Items)
	}
	if page.Items[0].WorkspaceID != 0 || page.Items[0].ActorSubjectID != "buyer-1" {
		t.Fatalf("archived scope = %+v", page.Items[0])
	}
}

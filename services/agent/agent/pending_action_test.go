package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Fails if the public pending_action view leaks binding secrets or drops the
// expiry/args the frontend needs.
func TestPendingActionViewIsPublicAndSafe(t *testing.T) {
	expires := time.Date(2026, 12, 16, 8, 0, 0, 0, time.FixedZone("CST", 8*3600))
	p := &pendingAction{
		Tool:          commerceAddToCart,
		Args:          map[string]any{"product_id": int64(101), "quantity": int64(2)},
		Preview:       "将把商品 101 的数量增加 2。",
		IdemKey:       "secret-idem-key",
		TenantID:      42,
		CommerceToken: "secret-confirmation-token",
		ExpiresAt:     &expires,
	}
	view := pendingActionView(p)
	if view["tool"] != commerceAddToCart || view["preview"] != p.Preview {
		t.Fatalf("view = %v", view)
	}
	if view["expires_at"] != "2026-12-16T00:00:00Z" {
		t.Fatalf("expires_at = %v, want UTC RFC3339", view["expires_at"])
	}
	raw, _ := json.Marshal(view)
	for _, leak := range []string{"secret-idem-key", "secret-confirmation-token", "tenant_id", "idem_key", "commerce_token"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("pending_action leaked %q: %s", leak, raw)
		}
	}

	if pendingActionView(nil) != nil {
		t.Fatal("no pending action must map to nil")
	}
	billing := pendingActionView(&pendingAction{
		Tool: "recharge", Args: map[string]any{"amount_money": 100}, Preview: "充值 100 元",
		IdemKey: "idem-billing", TenantID: 42,
	})
	if _, has := billing["expires_at"]; has {
		t.Fatalf("billing pending_action has expires_at: %v", billing)
	}
	raw, _ = json.Marshal(billing)
	if strings.Contains(string(raw), "idem-billing") || strings.Contains(string(raw), `"tenant_id"`) {
		t.Fatalf("billing pending_action leaked internal fields: %s", raw)
	}
}

// Fails if the shared response envelope drops legacy fields or does not emit
// pending_action (including JSON null) for both success and error responses.
func TestChatResponseBodyIncludesPendingActionAndLegacyFields(t *testing.T) {
	stats := &TurnTelemetry{}
	expires := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	ses := &session{PendingAction: &pendingAction{
		Tool: commerceAddToCart, Args: map[string]any{"product_id": 101}, Preview: "预览",
		IdemKey: "idem-secret", TenantID: 42, CommerceToken: "token-secret", ExpiresAt: &expires,
	}}
	body := chatResponseBody(stats, "sid-1", ses, map[string]any{"reply": "请确认", "trace": []traceItem(nil)})
	raw, _ := json.Marshal(body)
	for _, leak := range []string{"idem-secret", "token-secret", `"tenant_id"`} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("response leaked %q: %s", leak, raw)
		}
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded["pending_confirm"] != true || decoded["pending_tool"] != commerceAddToCart || decoded["pending_preview"] != "预览" {
		t.Fatalf("legacy fields = %v", decoded)
	}
	action, ok := decoded["pending_action"].(map[string]any)
	if !ok || action["tool"] != commerceAddToCart || action["expires_at"] != "2026-12-16T08:00:00Z" {
		t.Fatalf("pending_action = %v", decoded["pending_action"])
	}

	empty := chatResponseBody(stats, "sid-2", &session{}, map[string]any{"error": "boom", "trace": []traceItem(nil)})
	raw, _ = json.Marshal(empty)
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if decoded["pending_confirm"] != false || decoded["pending_tool"] != "" || decoded["pending_preview"] != "" {
		t.Fatalf("error legacy fields = %v", decoded)
	}
	if v, present := decoded["pending_action"]; !present || v != nil {
		t.Fatalf("error pending_action = %v (present=%v), want JSON null", v, present)
	}
}

func newPendingTestHandler(t *testing.T) (*Handler, *fakeTradeServer, *CommerceRuntime) {
	t.Helper()
	fake, trade := newTestTrade(t)
	h := &Handler{commerceBaseURL: trade.URL}
	runtime, err := NewCommerceRuntime(trade.URL, testBuyerJWT("buyer-1"))
	if err != nil {
		t.Fatalf("NewCommerceRuntime: %v", err)
	}
	return h, fake, runtime
}

// Fails if a commerce write preview does not persist the token's expiry or a
// billing write preview invents one.
func TestPreviewPendingActionExpiryByToolFamily(t *testing.T) {
	h, _, runtime := newPendingTestHandler(t)
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", "add_to_cart", `{"product_id":101,"quantity":2}`),
	}}
	ctx := WithCommerceRuntime(context.Background(), runtime)
	ses := &session{}
	reply, _, err := h.process(ctx, "sid-commerce-preview", 42, "把商品101加两件到购物车", ses)
	if err != nil {
		t.Fatalf("process commerce preview: %v", err)
	}
	if ses.PendingAction == nil || ses.PendingAction.CommerceToken == "" {
		t.Fatalf("commerce pending = %+v", ses.PendingAction)
	}
	if ses.PendingAction.ExpiresAt == nil || !ses.PendingAction.ExpiresAt.After(time.Now()) {
		t.Fatalf("commerce pending expires_at = %v, want future expiry", ses.PendingAction.ExpiresAt)
	}
	if !strings.Contains(reply, "确认") {
		t.Fatalf("preview reply = %q", reply)
	}
	raw, _ := json.Marshal(chatResponseBody(&TurnTelemetry{}, "sid-commerce-preview", ses, map[string]any{"reply": reply}))
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	action, _ := decoded["pending_action"].(map[string]any)
	if action == nil || action["expires_at"] == nil {
		t.Fatalf("commerce response pending_action = %v, want expires_at", decoded["pending_action"])
	}

	billing := &Handler{tb: confirmationFixtureToolbox(NewAdminClient("http://127.0.0.1:1"))}
	billing.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", "recharge", `{"amount_money":100}`),
	}}
	billingSession := &session{}
	if _, _, err := billing.process(context.Background(), "sid-billing-preview", 42, "帮我充值100元", billingSession); err != nil {
		t.Fatalf("process billing preview: %v", err)
	}
	if billingSession.PendingAction == nil {
		t.Fatal("billing preview did not park a pending action")
	}
	if billingSession.PendingAction.ExpiresAt != nil {
		t.Fatalf("billing pending expires_at = %v, want nil", billingSession.PendingAction.ExpiresAt)
	}
	raw, _ = json.Marshal(chatResponseBody(&TurnTelemetry{}, "sid-billing-preview", billingSession, map[string]any{"reply": "ok"}))
	var billingDecoded map[string]any
	_ = json.Unmarshal(raw, &billingDecoded)
	action, _ = billingDecoded["pending_action"].(map[string]any)
	if action == nil {
		t.Fatalf("billing pending_action missing: %s", raw)
	}
	if _, has := action["expires_at"]; has {
		t.Fatalf("billing pending_action has expires_at: %v", action)
	}
}

// Fails if an expired commerce preview can still be confirmed/repeatedly acted
// on, leaves pending state behind, or asks the user to retry the same preview
// instead of re-submitting.
func TestExpiredPendingCannotConfirmOrCancel(t *testing.T) {
	for _, tc := range []struct {
		name    string
		message string
	}{
		{"confirm", "确认"},
		{"cancel", "取消"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, fake, runtime := newPendingTestHandler(t)
			h.llm = &scriptedLLM{steps: []*Message{
				toolCallMsg("call_1", "add_to_cart", `{"product_id":101,"quantity":2}`),
			}}
			ctx := WithCommerceRuntime(context.Background(), runtime)
			ses := &session{}
			if _, _, err := h.process(ctx, "sid-expired-"+tc.name, 42, "把商品101加两件到购物车", ses); err != nil {
				t.Fatalf("preview: %v", err)
			}
			past := time.Now().Add(-time.Second)
			ses.PendingAction.ExpiresAt = &past
			h.llm = &scriptedLLM{} // expired reply must not call the model

			reply, trace, err := h.process(ctx, "sid-expired-"+tc.name, 42, tc.message, ses)
			if err != nil {
				t.Fatalf("process expired %s: %v", tc.name, err)
			}
			if len(trace) != 0 {
				t.Fatalf("expired %s returned trace: %+v", tc.name, trace)
			}
			if !strings.Contains(reply, "过期") || !strings.Contains(reply, "没有做任何改动") || !strings.Contains(reply, "重新提交") {
				t.Fatalf("expired reply = %q", reply)
			}
			if ses.PendingAction != nil {
				t.Fatalf("expired pending not cleared: %+v", ses.PendingAction)
			}
			if len(ses.History) == 0 || ses.History[len(ses.History)-1].Content != reply {
				t.Fatalf("expiry reply not appended to history: %+v", ses.History)
			}
			fake.mu.Lock()
			for _, path := range fake.paths {
				if path == "/api/cart/lines" {
					fake.mu.Unlock()
					t.Fatalf("expired %s executed a cart write", tc.name)
				}
			}
			fake.mu.Unlock()
			raw, _ := json.Marshal(chatResponseBody(&TurnTelemetry{}, "sid-expired-"+tc.name, ses, map[string]any{"reply": reply}))
			var decoded map[string]any
			_ = json.Unmarshal(raw, &decoded)
			if decoded["pending_confirm"] != false || decoded["pending_action"] != nil {
				t.Fatalf("expired response pending fields = %s", raw)
			}
		})
	}
}

// Fails if an expired pending action survives a normal (non-confirm) turn and
// keeps injecting a stale pending reminder into later dialogue.
func TestExpiredPendingClearsOnNormalDialogue(t *testing.T) {
	h := &Handler{}
	h.llm = &scriptedLLM{steps: []*Message{contentMsg("您好，请问需要什么帮助？")}}
	past := time.Now().Add(-time.Second)
	ses := &session{
		PendingAction: &pendingAction{
			Tool: commerceAddToCart, Args: map[string]any{"product_id": 101}, Preview: "旧预览",
			CommerceToken: "old-token", ExpiresAt: &past,
		},
	}
	reply, _, err := h.process(context.Background(), "sid-expired-normal", 42, "你好", ses)
	if err != nil {
		t.Fatalf("process: %v", err)
	}
	if reply != "您好，请问需要什么帮助？" {
		t.Fatalf("reply = %q", reply)
	}
	if ses.PendingAction != nil {
		t.Fatalf("expired pending survived normal dialogue: %+v", ses.PendingAction)
	}
}

// Fails if a live (unexpired) pending action can no longer be confirmed or
// cancelled after adding the expiry contract.
func TestLivePendingStillConfirmsAndCancels(t *testing.T) {
	t.Run("confirm", func(t *testing.T) {
		h, fake, runtime := newPendingTestHandler(t)
		h.llm = &scriptedLLM{steps: []*Message{
			toolCallMsg("call_1", "add_to_cart", `{"product_id":101,"quantity":2}`),
		}}
		ctx := WithCommerceRuntime(context.Background(), runtime)
		ses := &session{}
		if _, _, err := h.process(ctx, "sid-live-confirm", 42, "把商品101加两件到购物车", ses); err != nil {
			t.Fatalf("preview: %v", err)
		}
		h.llm = &scriptedLLM{}
		reply, trace, err := h.process(ctx, "sid-live-confirm", 42, "确认", ses)
		if err != nil {
			t.Fatalf("confirm: %v", err)
		}
		if !strings.Contains(reply, "已加入购物车") {
			t.Fatalf("confirm reply = %q", reply)
		}
		if len(trace) != 1 || !trace[0].Confirmed || trace[0].Tool != commerceAddToCart {
			t.Fatalf("confirm trace = %+v", trace)
		}
		if ses.PendingAction != nil {
			t.Fatalf("confirm left pending: %+v", ses.PendingAction)
		}
		fake.mu.Lock()
		bodies := append([]map[string]any(nil), fake.cartBodies...)
		fake.mu.Unlock()
		if len(bodies) != 1 || bodies[0]["productId"] != float64(101) || bodies[0]["quantity"] != float64(2) {
			t.Fatalf("cart bodies = %v", bodies)
		}
	})
	t.Run("cancel", func(t *testing.T) {
		h, fake, runtime := newPendingTestHandler(t)
		h.llm = &scriptedLLM{steps: []*Message{
			toolCallMsg("call_1", "add_to_cart", `{"product_id":101,"quantity":2}`),
		}}
		ctx := WithCommerceRuntime(context.Background(), runtime)
		ses := &session{}
		if _, _, err := h.process(ctx, "sid-live-cancel", 42, "把商品101加两件到购物车", ses); err != nil {
			t.Fatalf("preview: %v", err)
		}
		h.llm = &scriptedLLM{}
		reply, trace, err := h.process(ctx, "sid-live-cancel", 42, "取消", ses)
		if err != nil {
			t.Fatalf("cancel: %v", err)
		}
		if !strings.Contains(reply, "已取消") || len(trace) != 0 {
			t.Fatalf("cancel reply=%q trace=%+v", reply, trace)
		}
		if ses.PendingAction != nil {
			t.Fatalf("cancel left pending: %+v", ses.PendingAction)
		}
		fake.mu.Lock()
		bodies := len(fake.cartBodies)
		fake.mu.Unlock()
		if bodies != 0 {
			t.Fatalf("cancel executed %d cart writes", bodies)
		}
	})
}

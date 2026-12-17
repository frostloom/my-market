package agent

import (
	"context"
	"math"
	"strings"
	"testing"
)

// Fails if fractional or out-of-range numeric arguments are silently truncated
// while the pending preview displays the original value.
func TestArgIntRejectsFractionalAndOutOfRange(t *testing.T) {
	for name, value := range map[string]any{
		"fraction": 10.99,
		"nan":      math.NaN(),
		"inf":      math.Inf(1),
		"too big":  1e20,
		"too low":  -1e20,
	} {
		if _, err := argInt(map[string]any{"amount_money": value}, "amount_money"); err == nil {
			t.Fatalf("%s value %v was accepted", name, value)
		}
	}
	for _, value := range []any{float64(10), int64(10), int(10)} {
		if got, err := argInt(map[string]any{"amount_money": value}, "amount_money"); err != nil || got != 10 {
			t.Fatalf("value %v = %d, err=%v, want 10", value, got, err)
		}
	}
}

// Fails if a commerce-enabled buyer turn is refused by the billing-only
// off-topic message, or if JEV is not offered commerce intent choices.
func TestCommerceTurnIsNotRefusedByBillingOffTopicGuard(t *testing.T) {
	h := &Handler{routingMode: RoutingJevSelective}
	verdict := jevVerdict{Available: true, OffTopic: true, OffTopicConf: .99}

	reply, handled := h.refuseOffTopic(context.Background(), "sid-billing", 42, nil, verdict)
	if !handled || !strings.Contains(reply, "余额") {
		t.Fatalf("billing-only turn = %q handled=%v, want off-topic refusal", reply, handled)
	}

	runtime, err := NewCommerceRuntime("http://127.0.0.1:1", testBuyerJWT("buyer-1"))
	if err != nil {
		t.Fatalf("NewCommerceRuntime: %v", err)
	}
	ctx := WithCommerceRuntime(context.Background(), runtime)
	if reply, handled := h.refuseOffTopic(ctx, "sid-commerce", 42, nil, verdict); handled || reply != "" {
		t.Fatalf("commerce turn was refused: %q", reply)
	}
	choices := intentChoicesFor(ctx)
	for _, name := range []string{"search_products", "get_order", "get_after_sale", "get_coupons", "add_to_cart", "request_after_sale"} {
		if choices[name] == "" {
			t.Fatalf("commerce intent %s missing from JEV choices: %v", name, choices)
		}
	}
	if intentChoicesFor(context.Background())["search_products"] != "" {
		t.Fatal("commerce intent leaked into billing-only choices")
	}
}

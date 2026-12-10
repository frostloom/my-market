package observability

import (
	"context"
	"strings"
	"testing"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// Fails if the commerce tool layer's real span path stops redacting. The
// helper above is only evidence about the code that runs if the code that runs
// calls it: this test drives an Operation the way the tool layer does and reads
// the exported span, so a change that records the command's fields directly —
// or stops calling Commerce — fails here.
func TestCommerceToolSpanCarriesOnlyAllowlistedIdentifiers(t *testing.T) {
	server, capture := receiver(t)
	defer server.Close()
	cfg := enabled(server.URL)
	cfg.CaptureContent = true
	o, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, turn := o.StartTurn(context.Background(), "model")
	turn.BindIdentity(7, "sid")
	_, op := Start(ctx, "tool.commerce.cart_change", "tool")
	// The field map is what a real tool call carries: an allowlisted id, and
	// values that must never reach Langfuse whatever key they arrive under.
	op.Commerce("cart_change", "confirmed", map[string]string{
		"order_id":     "order-7",
		"amount_cents": "129900",
		"address":      "北京市朝阳区某路 1 号 3 单元 501",
		"message":      "我明天要出差，能不能晚点送？",
		"shop_id":      "13800000000",
	})
	op.End(nil)
	turn.End(200, Summary{})
	if err := o.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	capture.mu.Lock()
	defer capture.mu.Unlock()
	var span *tracepb.Span
	for _, candidate := range capture.spans {
		if candidate.Name == "tool.commerce.cart_change" {
			span = candidate
		}
	}
	if span == nil {
		t.Fatalf("the commerce span was not exported: %d spans", len(capture.spans))
	}
	got := attrs(span)
	if got["langfuse.observation.metadata.tool"] != "cart_change" {
		t.Fatalf("the tool name was not recorded: %+v", got)
	}
	if got["langfuse.observation.metadata.confirmation"] != "confirmed" {
		t.Fatalf("the confirmation state was not recorded: %+v", got)
	}
	if got["langfuse.observation.metadata.order_id"] != "order-7" {
		t.Fatalf("the stable order reference was not recorded: %+v", got)
	}
	for key, value := range got {
		for _, forbidden := range []string{"129900", "朝阳区", "出差", "amount_cents", "address", "message", "13800000000"} {
			if strings.Contains(key, forbidden) || strings.Contains(value, forbidden) {
				t.Fatalf("the exported span carries %q: %s=%q", forbidden, key, value)
			}
		}
	}
}

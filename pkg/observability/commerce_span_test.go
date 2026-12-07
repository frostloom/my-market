// commerce_span 的隐私契约测试（Plan 4 Task 6）。
//
// 商城工具链的 span 会进入 Langfuse。Langfuse 是外部可见的追踪面，所以这个
// span 默认最小化：工具名、确认结果（是否已确认）和追踪关联可以记录；支付
// 金额、地址、优惠券码、会话原文、token 一律不得出现。
//
// 每个测试写明会让它失败的实现改动。
package observability_test

import (
	"strings"
	"testing"

	"github.com/frostloom/my-market/pkg/observability"
)

// Fails if a payment amount or a full address reaches the span. A trace with
// them is a second copy of personal data outside the systems that own it.
func TestCommerceSpanRedactsPaymentFields(t *testing.T) {
	attributes := observability.CommerceToolAttributes(
		"cart_change",
		"confirmed",
		map[string]string{
			"order_id":     "order-7",
			"amount_cents": "129900",
			"address":      "北京市朝阳区某路 1 号 3 单元 501",
			"coupon_code":  "SECRET-CODE-123",
			"message":      "我明天要出差，能不能晚点送？",
		},
	)

	joined := strings.Join(attributes, "\n")
	for _, forbidden := range []string{"129900", "朝阳区", "SECRET-CODE-123", "出差"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("the span carries %q: %s", forbidden, joined)
		}
	}
	if !strings.Contains(joined, "order-7") {
		t.Fatalf("the span dropped the stable order reference: %s", joined)
	}
}

// Fails if the confirmation state is not recorded. "confirmed" is what tells a
// reviewer whether a write happened, and it is not personal data.
func TestCommerceSpanRecordsTheConfirmationState(t *testing.T) {
	attributes := observability.CommerceToolAttributes("cart_change", "confirmed", nil)
	joined := strings.Join(attributes, "\n")
	if !strings.Contains(joined, "confirmed") {
		t.Fatalf("the span does not record the confirmation state: %s", joined)
	}
	if !strings.Contains(joined, "cart_change") {
		t.Fatalf("the span does not record the tool: %s", joined)
	}
}

// Fails if an allowlisted key can be used as a carrier. A field named order_id
// whose value is an address must still be redacted: the value is checked, not
// only the key name.
func TestCommerceSpanRedactsByValueNotOnlyByKey(t *testing.T) {
	attributes := observability.CommerceToolAttributes("get_order", "read", map[string]string{
		"order_id": "北京市朝阳区某路 1 号",
	})
	joined := strings.Join(attributes, "\n")
	if strings.Contains(joined, "朝阳区") {
		t.Fatalf("an allowlisted key carried an address: %s", joined)
	}
}

// Fails if an arbitrary key is passed through. The allowlist is closed: a new
// field is not recorded until someone decides it is safe, because the default
// for analytics on personal data must be "not collected".
func TestCommerceSpanDropsUnknownKeys(t *testing.T) {
	attributes := observability.CommerceToolAttributes("get_order", "read", map[string]string{
		"free_text": "anything at all",
		"order_id":  "order-7",
	})
	joined := strings.Join(attributes, "\n")
	if strings.Contains(joined, "anything at all") {
		t.Fatalf("an unknown key was recorded: %s", joined)
	}
}

// Fails if a tool name carrying free text is recorded as-is. The name comes
// from the model's tool call; it must be a short identifier or nothing.
func TestCommerceSpanReplacesAFreeTextToolName(t *testing.T) {
	attributes := observability.CommerceToolAttributes("cart_change 请把地址改成朝阳区", "confirmed", nil)
	joined := strings.Join(attributes, "\n")
	if strings.Contains(joined, "朝阳区") {
		t.Fatalf("the tool name carried free text: %s", joined)
	}
	if !strings.Contains(joined, "tool=unknown") {
		t.Fatalf("a free-text tool name was not replaced: %s", joined)
	}
}

// Fails if an unrecognised confirmation state is recorded verbatim. The state
// is a closed set; anything else is "unknown", not a channel for text.
func TestCommerceSpanClosesTheConfirmationState(t *testing.T) {
	attributes := observability.CommerceToolAttributes("cart_change", "用户说地址是朝阳区", nil)
	joined := strings.Join(attributes, "\n")
	if strings.Contains(joined, "朝阳区") {
		t.Fatalf("the state carried free text: %s", joined)
	}
	if !strings.Contains(joined, "confirmation=unknown") {
		t.Fatalf("an unrecognised state was not closed: %s", joined)
	}
}

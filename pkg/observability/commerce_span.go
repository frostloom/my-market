package observability

import (
	"context"
	"sort"
	"strings"

	"go.opentelemetry.io/otel/attribute"
)

// commerceAllowlist is the closed set of commerce tool attributes that may
// appear in a Langfuse span.
//
// The default is "not collected": a new field is dropped until someone decides
// it is safe. Langfuse is an external trace surface, and a free-text field
// added casually becomes a second copy of personal data outside the systems
// that own it.
var commerceAllowlist = map[string]struct{}{
	"order_id":    {},
	"checkout_id": {},
	"product_id":  {},
	"shop_id":     {},
	"coupon_id":   {},
	"request_id":  {},
}

// CommerceToolAttributes returns the redacted attribute pairs for one commerce
// tool call, as `key=value` strings.
//
// Two rules apply:
//   - the key must be allowlisted;
//   - the value must not look like contact, payment, address or free text.
//
// The second rule matters because a field named order_id can carry an address;
// checking only the key name would let a well-named field leak a value the
// denylist exists to protect.
func CommerceToolAttributes(tool, confirmation string, fields map[string]string) []string {
	out := []string{"tool=" + safeToolName(tool), "confirmation=" + safeState(confirmation)}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if _, allowed := commerceAllowlist[key]; !allowed {
			continue
		}
		value := strings.TrimSpace(fields[key])
		if !isSafeIdentifier(value) {
			continue
		}
		out = append(out, key+"="+value)
	}
	return out
}

// safeToolName keeps the tool name a short identifier so it cannot smuggle
// free text into the attribute set.
func safeToolName(name string) string {
	if isSafeIdentifier(name) {
		return name
	}
	return "unknown"
}

// safeState keeps the confirmation state to the three values a reviewer needs.
func safeState(state string) string {
	switch state {
	case "read", "pending", "confirmed", "rejected":
		return state
	default:
		return "unknown"
	}
}

// isSafeIdentifier reports whether value is a short, opaque identifier: no
// spaces, no CJK or other non-ASCII letters, no '@', no long digit runs (phone
// or card numbers), and within the length of a real ID.
//
// It is deliberately strict. A false negative drops one useful attribute; a
// false positive writes someone's address into a trace backend.
func isSafeIdentifier(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	digits := 0
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '-', r == '_', r == '.', r == ':':
			digits = 0
		case r >= '0' && r <= '9':
			digits++
			if digits >= 11 {
				return false // a phone number or a card fragment
			}
		default:
			// Anything else — space, '@', CJK, punctuation — is not an opaque
			// identifier. Free text and addresses always contain some of it.
			return false
		}
	}
	return true
}

// CommerceToolSpan starts a span for one commerce tool call and returns it for
// the caller to end.
//
// It is a thin wrapper over Start so the commerce tool layer records the same
// redacted attributes everywhere; the span exists even when no turn is active
// (Start returns a nil operation, which the callers tolerate).
func CommerceToolSpan(ctx context.Context, tool, confirmation string) (*Operation, func(error)) {
	_, op := Start(ctx, "commerce.tool."+safeToolName(tool), "tool")
	if op != nil {
		op.Phase("commerce")
	}
	return op, func(err error) {
		if op != nil {
			op.End(err)
		}
	}
}

// Commerce records one commerce tool call's redacted attributes on the span.
//
// <p>The pairs come from CommerceToolAttributes, so this is the only way a
// commerce attribute reaches a trace: a caller cannot hand the span a raw
// field map. Without this method the redaction contract above guarded a
// helper nothing called, while the real tool spans recorded their whole input
// map through Operation.Input — redacted by the general mask list, but not by
// the closed allowlist this file exists to enforce.
func (o *Operation) Commerce(tool, confirmation string, fields map[string]string) {
	if o == nil {
		return
	}
	values := make([]attribute.KeyValue, 0, len(fields)+2)
	for _, pair := range CommerceToolAttributes(tool, confirmation, fields) {
		key, value, _ := strings.Cut(pair, "=")
		values = append(values, meta(key, value))
	}
	o.span.SetAttributes(values...)
}

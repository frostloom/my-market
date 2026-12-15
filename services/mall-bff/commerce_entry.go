package main

import (
	"fmt"
	"strings"
)

const (
	commerceEntryJava = "java"
	commerceEntryGo   = "go"
)

// parseCommerceEntry applies the cutover default and rejects unknown values.
// An empty deployment value means Java. Go remains available as the explicit
// one-switch rollback, but can no longer be selected accidentally by omission.
func parseCommerceEntry(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	switch value {
	case "":
		return commerceEntryJava, nil
	case commerceEntryJava, commerceEntryGo:
		return value, nil
	default:
		return "", fmt.Errorf("COMMERCE_ENTRY must be %q or %q (empty defaults to %q), got %q",
			commerceEntryJava, commerceEntryGo, commerceEntryJava, raw)
	}
}

// normalizeCommerceEntry keeps library callers fail-closed too. The process
// entry validates the value and exits on anything except java/go; anything
// malformed that reaches NewApp is treated as Java rather than legacy.
func normalizeCommerceEntry(raw string) string {
	value, err := parseCommerceEntry(raw)
	if err != nil {
		return commerceEntryJava
	}
	return value
}

package compose_test

import (
	"os"
	"strings"
	"testing"
)

// The Java purchase is not complete until Trade can call Go Billing. Missing
// either half of this pair silently leaves the fulfillment worker dark: checkout
// succeeds, but CREDIT and subscription lines never reach the wallet.
func TestTradeServiceWiresBillingFulfillmentByDefault(t *testing.T) {
	raw, err := os.ReadFile("docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	trade := section(t, string(raw), "trade-service")
	if !strings.Contains(trade, "BILLING_TARGET: ${BILLING_TARGET:-billing:9101}") {
		t.Error("trade-service must default BILLING_TARGET to billing:9101")
	}
	if !strings.Contains(trade, "BILLING_CONTROL_TOKEN: ${BILLING_CONTROL_TOKEN:-${CONTROL_PLANE_TOKEN}}") {
		t.Error("trade-service must default BILLING_CONTROL_TOKEN to the shared control-plane token")
	}
}

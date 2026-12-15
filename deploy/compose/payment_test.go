package compose_test

import (
	"strings"
	"testing"
)

func TestTradePaymentChannelDefaultsToCallbackOnlyAndHasExplicitHTTPConfiguration(t *testing.T) {
	trade := section(t, readCompose(t), "trade-service")
	for _, declaration := range []string{
		"COMMERCE_PAYMENT_CHANNEL: ${COMMERCE_PAYMENT_CHANNEL:-none}",
		"COMMERCE_PAYMENT_HTTP_ENDPOINT: ${COMMERCE_PAYMENT_HTTP_ENDPOINT:-}",
		"COMMERCE_PAYMENT_HTTP_SECRET: ${COMMERCE_PAYMENT_HTTP_SECRET:-}",
		"COMMERCE_PAYMENT_HTTP_TIMEOUT_SECONDS: ${COMMERCE_PAYMENT_HTTP_TIMEOUT_SECONDS:-5}",
	} {
		if !strings.Contains(trade, declaration) {
			t.Errorf("trade-service must declare %s", declaration)
		}
	}
}

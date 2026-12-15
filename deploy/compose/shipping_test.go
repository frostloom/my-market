package compose_test

import (
	"strings"
	"testing"
)

func TestTradeShippingCarrierDefaultsOffAndHasAnExplicitHTTPConfiguration(t *testing.T) {
	trade := section(t, readCompose(t), "trade-service")
	for _, declaration := range []string{
		"COMMERCE_SHIPPING_CHANNEL: ${COMMERCE_SHIPPING_CHANNEL:-none}",
		"COMMERCE_SHIPPING_HTTP_ENDPOINT: ${COMMERCE_SHIPPING_HTTP_ENDPOINT:-}",
		"COMMERCE_SHIPPING_HTTP_SECRET: ${COMMERCE_SHIPPING_HTTP_SECRET:-}",
		"COMMERCE_SHIPPING_HTTP_TIMEOUT_SECONDS: ${COMMERCE_SHIPPING_HTTP_TIMEOUT_SECONDS:-5}",
	} {
		if !strings.Contains(trade, declaration) {
			t.Errorf("trade-service must declare %s", declaration)
		}
	}
}

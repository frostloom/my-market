package compose_test

import (
	"os"
	"strings"
	"testing"
)

func TestAgentCommerceToolsPointAtTradeService(t *testing.T) {
	agent := section(t, compose(t), "agent")
	if !strings.Contains(agent, "COMMERCE_TRADE_URL: ${COMMERCE_TRADE_URL:-http://trade-service:8080}") {
		t.Fatal("agent does not default COMMERCE_TRADE_URL to trade-service; buyer commerce tools stay disabled")
	}
	example, err := os.ReadFile(".env.example")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(example), "\nCOMMERCE_TRADE_URL=http://trade-service:8080\n") {
		t.Fatal(".env.example does not enable COMMERCE_TRADE_URL for the local stack")
	}
}

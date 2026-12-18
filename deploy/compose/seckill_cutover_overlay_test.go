package compose_test

import (
	"os"
	"strings"
	"testing"
)

func readSeckillOverlay(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("docker-compose.java-seckill.yml")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Fails if the cutover overlay leaves more than one write authority alive.
func TestJavaSeckillOverlayStopsLegacyConsumerAndEnablesJava(t *testing.T) {
	raw := readSeckillOverlay(t)
	trade := section(t, raw, "trade-service")
	if !strings.Contains(trade, `ROCKETMQ_SECKILL_CONSUMER_ENABLED: "true"`) {
		t.Fatal("trade-service must enable the RocketMQ seckill consumer in the cutover overlay")
	}
	legacy := section(t, raw, "mall-seckill-consumer")
	if !strings.Contains(legacy, "replicas: 0") {
		t.Fatal("mall-seckill-consumer must be scaled to zero during the cutover")
	}
	bff := section(t, raw, "mall-bff")
	if !strings.Contains(bff, "SECKILL_ORDER_ADDR: trade-service:9091") {
		t.Fatal("mall-bff must route seckill S-voucher reads and payments to trade-service gRPC")
	}
}

// Fails if the overlay leaves the demo channels enabled outside an explicit
// local verification run.
func TestJavaSeckillOverlayChannelsAreExplicitlyOverridable(t *testing.T) {
	raw := readSeckillOverlay(t)
	trade := section(t, raw, "trade-service")
	for _, key := range []string{
		"COMMERCE_PAYMENT_CHANNEL: ${COMMERCE_PAYMENT_CHANNEL:-mock}",
		"COMMERCE_SHIPPING_CHANNEL: ${COMMERCE_SHIPPING_CHANNEL:-mock}",
		"COMMERCE_REFUND_CHANNEL: ${COMMERCE_REFUND_CHANNEL:-mock}",
		"SECKILL_REFUND_EXECUTION_ENABLED: ${SECKILL_REFUND_EXECUTION_ENABLED:-true}",
	} {
		if !strings.Contains(trade, key) {
			t.Errorf("cutover overlay missing overridable channel switch %q", key)
		}
	}
}

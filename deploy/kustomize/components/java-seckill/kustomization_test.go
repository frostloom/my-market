package javaseckill_test

import (
	"os"
	"strings"
	"testing"
)

func TestComponentEnablesTradeSeckillConsumerAndBffRouting(t *testing.T) {
	raw, err := os.ReadFile("kustomization.yaml")
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, want := range []string{
		"name: commerce-config",
		"path: /data/ROCKETMQ_SECKILL_CONSUMER_ENABLED",
		`value: "true"`,
		"path: /data/SECKILL_ORDER_ADDR",
		`value: "trade-service:9091"`,
		"name: mall-seckill-consumer",
		"$patch: delete",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("component missing %q", want)
		}
	}
}

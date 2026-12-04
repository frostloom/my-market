package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func seckillSamples(t *testing.T) []*dto.Metric {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == "mall_seckill_stage_duration_seconds" {
			return f.Metric
		}
	}
	return nil
}

func TestSeckillStageBoundedRegistryAndHandler(t *testing.T) {
	valid := map[string][]string{
		"bff/auth":              {"cache_hit", "cache_miss", "rejected", "error"},
		"bff/basic_limiter":     {"ok", "rejected", "error"},
		"bff/seckill_limiter":   {"ok", "rejected", "error"},
		"bff/combined_limiter":  {"ok", "rejected", "error"},
		"bff/grpc_buy":          {"ok", "rejected", "error"},
		"seckill/reserve":       {"ok", "rejected", "error"},
		"seckill/kafka_publish": {"ok", "error"},
		"seckill/buy_total":     {"ok", "rejected", "error"},
	}
	for pair, outcomes := range valid {
		parts := strings.Split(pair, "/")
		for _, outcome := range outcomes {
			ObserveSeckillStage(parts[0], parts[1], outcome, 30*time.Millisecond)
		}
	}
	// Reject identities and even otherwise valid labels in the wrong stage.
	for _, v := range [][3]string{
		{"tenant-920901", "reserve", "ok"}, {"bff", "/buy/41", "ok"},
		{"bff", "auth", "token-secret"}, {"bff", "reserve", "ok"},
		{"seckill", "auth", "cache_hit"}, {"bff", "auth", "ok"},
		{"seckill", "reserve", "cache_miss"}, {"seckill", "kafka_publish", "rejected"},
		{"bff", "grpc_buy", "context deadline exceeded"}, {"", "", ""},
		{"bff", "combined_limiter", "basic_denied"}, {"seckill", "combined_limiter", "ok"},
	} {
		ObserveSeckillStage(v[0], v[1], v[2], time.Second)
	}
	ObserveSeckillStage("bff", "auth", "cache_hit", -time.Second)
	samples := seckillSamples(t)
	if len(samples) != 24 {
		t.Fatalf("children=%d, want fixed maximum 24", len(samples))
	}
	bounds := []float64{.001, .002, .005, .01, .02, .03, .05, .075, .1, .125, .15, .2, .3, .5, 1}
	for _, m := range samples {
		labels := map[string]string{}
		for _, l := range m.Label {
			labels[l.GetName()] = l.GetValue()
		}
		if len(labels) != 3 || len(valid[labels["service"]+"/"+labels["stage"]]) == 0 {
			t.Fatalf("unexpected labels: %v", labels)
		}
		h := m.GetHistogram()
		if h.GetSampleCount() != 1 || h.GetSampleSum() != .03 || len(h.Bucket) != len(bounds) {
			t.Fatalf("invalid observation: %v", h)
		}
		for i, b := range h.Bucket {
			want := uint64(0)
			if bounds[i] >= .03 {
				want = 1
			}
			if b.GetUpperBound() != bounds[i] || b.GetCumulativeCount() != want {
				t.Fatalf("bucket=%v, want bound=%g count=%d", b, bounds[i], want)
			}
		}
	}
	rr := httptest.NewRecorder()
	Handler().ServeHTTP(rr, httptest.NewRequest("GET", "/metrics", nil))
	for _, fragment := range []string{
		`# TYPE mall_seckill_stage_duration_seconds histogram`,
		`mall_seckill_stage_duration_seconds_bucket{outcome="cache_hit",service="bff",stage="auth",le="0.03"} 1`,
		`mall_seckill_stage_duration_seconds_bucket{outcome="ok",service="seckill",stage="reserve",le="+Inf"} 1`,
		`mall_seckill_stage_duration_seconds_count{outcome="error",service="seckill",stage="kafka_publish"} 1`,
	} {
		if rr.Code != 200 || !strings.Contains(rr.Body.String(), fragment) {
			t.Fatalf("missing handler output %q (status %d)", fragment, rr.Code)
		}
	}
	for _, secret := range []string{"tenant-920901", "/buy/41", "token-secret", "context deadline exceeded"} {
		if strings.Contains(rr.Body.String(), secret) {
			t.Fatalf("identity/error label leaked: %q", secret)
		}
	}
}

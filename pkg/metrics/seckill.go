package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Registered once per process, like the other aggregate metrics in this package.
var seckillStageDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name:    "mall_seckill_stage_duration_seconds",
	Help:    "Time spent in bounded BFF and seckill buy stages; publish errors may have committed",
	Buckets: []float64{.001, .002, .005, .01, .02, .03, .05, .075, .1, .125, .15, .2, .3, .5, 1},
}, []string{"service", "stage", "outcome"})

// ObserveSeckillStage accepts only fixed, non-identifying combinations (24
// histogram children maximum). Auth success distinguishes cache hit/miss;
// rejected/error cover failed auth. Limiter observations cover Redis Run only,
// including fail-open errors. combined_limiter records one actual Run duration,
// not two artificial split durations; error takes precedence over rejection if
// one limiter fails open while the other denies. Stages are not additive:
// buy_total includes reserve
// and publish, and grpc_buy includes the remote Buy. No request identity is used.
func ObserveSeckillStage(service, stage, outcome string, duration time.Duration) {
	if duration < 0 {
		return
	}
	switch service {
	case "bff":
		switch stage {
		case "auth":
			if outcome != "cache_hit" && outcome != "cache_miss" && outcome != "rejected" && outcome != "error" {
				return
			}
		case "basic_limiter", "seckill_limiter", "combined_limiter", "grpc_buy":
			if !seckillOutcome(outcome) {
				return
			}
		default:
			return
		}
	case "seckill":
		switch stage {
		case "reserve", "buy_total":
			if !seckillOutcome(outcome) {
				return
			}
		case "kafka_publish":
			if outcome != "ok" && outcome != "error" {
				return
			}
		default:
			return
		}
	default:
		return
	}
	seckillStageDuration.WithLabelValues(service, stage, outcome).Observe(duration.Seconds())
}

func seckillOutcome(outcome string) bool {
	return outcome == "ok" || outcome == "rejected" || outcome == "error"
}

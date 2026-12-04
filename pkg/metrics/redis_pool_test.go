package metrics

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/redis/go-redis/v9"
)

func TestBFFRedisPoolCollectorLiveSnapshotTypesAndFixedCardinality(t *testing.T) {
	snapshot := redis.PoolStats{WaitCount: 7, WaitDurationNs: 1_250_000_000, Timeouts: 2, TotalConns: 6, IdleConns: 4, Hits: 11, Misses: 3}
	reads := 0
	collector := newBFFRedisPoolCollector(func() *redis.PoolStats {
		reads++
		s := snapshot
		return &s
	}, 20)
	registry := prometheus.NewPedanticRegistry()
	if err := registry.Register(collector); err != nil {
		t.Fatal(err)
	}
	first := gatherBFFRedisPool(t, registry)
	if reads != 1 {
		t.Fatalf("read %d snapshots for one scrape", reads)
	}
	checks := map[string]struct {
		kind  dto.MetricType
		value float64
	}{
		"mall_bff_redis_pool_wait_total":                  {dto.MetricType_COUNTER, 7},
		"mall_bff_redis_pool_wait_duration_seconds_total": {dto.MetricType_COUNTER, 1.25},
		"mall_bff_redis_pool_timeouts_total":              {dto.MetricType_COUNTER, 2},
		"mall_bff_redis_pool_connections":                 {dto.MetricType_GAUGE, 6},
		"mall_bff_redis_pool_idle_connections":            {dto.MetricType_GAUGE, 4},
		"mall_bff_redis_pool_hits_total":                  {dto.MetricType_COUNTER, 11},
		"mall_bff_redis_pool_misses_total":                {dto.MetricType_COUNTER, 3},
		"mall_bff_redis_pool_configured_size":             {dto.MetricType_GAUGE, 20},
	}
	for name, want := range checks {
		f := first[name]
		if f == nil || f.GetType() != want.kind || redisPoolMetricValue(f) != want.value {
			t.Fatalf("%s got=%v want kind=%v value=%v", name, f, want.kind, want.value)
		}
	}
	// The collector reads current cumulative values, never re-adds a snapshot.
	snapshot.WaitCount += 3
	snapshot.WaitDurationNs += 750_000_000
	snapshot.Timeouts++
	snapshot.TotalConns = 5
	snapshot.IdleConns = 2
	snapshot.Hits += 4
	snapshot.Misses += 2
	second := gatherBFFRedisPool(t, registry)
	if reads != 2 || redisPoolMetricValue(second["mall_bff_redis_pool_wait_total"])-redisPoolMetricValue(first["mall_bff_redis_pool_wait_total"]) != 3 ||
		redisPoolMetricValue(second["mall_bff_redis_pool_wait_duration_seconds_total"])-redisPoolMetricValue(first["mall_bff_redis_pool_wait_duration_seconds_total"]) != .75 {
		t.Fatal("live cumulative delta or nanoseconds-to-seconds conversion lost")
	}
	if redisPoolMetricValue(second["mall_bff_redis_pool_connections"]) != 5 || redisPoolMetricValue(second["mall_bff_redis_pool_idle_connections"]) != 2 {
		t.Fatal("connection gauges did not follow the snapshot")
	}
	third := gatherBFFRedisPool(t, registry)
	if redisPoolMetricValue(third["mall_bff_redis_pool_wait_duration_seconds_total"]) != 2 {
		t.Fatal("repeated scrape incremented cumulative wait")
	}
	if err := registry.Register(newBFFRedisPoolCollector(func() *redis.PoolStats { return &snapshot }, 99)); err == nil {
		t.Fatal("duplicate collector unexpectedly registered")
	} else {
		var already prometheus.AlreadyRegisteredError
		if !errors.As(err, &already) {
			t.Fatalf("duplicate registration error=%v", err)
		}
	}
}

func TestRegisterBFFRedisPoolUsesDefaultRegistryWithoutClientMutation(t *testing.T) {
	if err := RegisterBFFRedisPool(nil); err == nil {
		t.Fatal("nil client accepted")
	}
	registry := prometheus.NewPedanticRegistry()
	original := prometheus.DefaultRegisterer
	prometheus.DefaultRegisterer = registry
	t.Cleanup(func() { prometheus.DefaultRegisterer = original })
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", PoolSize: 3, ContextTimeoutEnabled: true})
	t.Cleanup(func() { _ = client.Close() })
	options := *client.Options()
	if err := RegisterBFFRedisPool(client); err != nil {
		t.Fatal(err)
	}
	f := gatherBFFRedisPool(t, registry)
	if client.Options().PoolSize != options.PoolSize || client.Options().ContextTimeoutEnabled != options.ContextTimeoutEnabled || client.Options().MaxRetries != options.MaxRetries {
		t.Fatal("collector changed Redis options")
	}
	if redisPoolMetricValue(f["mall_bff_redis_pool_configured_size"]) != 3 || redisPoolMetricValue(f["mall_bff_redis_pool_wait_total"]) != 0 {
		t.Fatal("registered client snapshot was not collected")
	}
	if err := RegisterBFFRedisPool(client); err == nil {
		t.Fatal("repeat registration must return an error rather than panic or duplicate")
	}
}

func TestRedisPoolCollectorsCoexistWithOneSnapshotPerService(t *testing.T) {
	registry := prometheus.NewPedanticRegistry()
	reads := map[string]*atomic.Int32{"bff": {}, "seckill": {}}
	for _, service := range []string{"bff", "seckill"} {
		service := service
		prefix := "mall_" + service + "_redis_pool_"
		collector := newRedisPoolCollector(func() *redis.PoolStats {
			reads[service].Add(1)
			return &redis.PoolStats{WaitCount: 3, WaitDurationNs: 1_500_000_000, Timeouts: 2, TotalConns: 4, IdleConns: 1, Hits: 9, Misses: 4}
		}, 16, prefix, service)
		if err := registry.Register(collector); err != nil {
			t.Fatal(err)
		}
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if len(families) != 16 || reads["bff"].Load() != 1 || reads["seckill"].Load() != 1 {
		t.Fatalf("families=%d snapshot reads bff=%d seckill=%d", len(families), reads["bff"].Load(), reads["seckill"].Load())
	}
	for _, family := range families {
		service := "bff"
		if strings.HasPrefix(family.GetName(), "mall_seckill_redis_pool_") {
			service = "seckill"
		}
		if !strings.HasPrefix(family.GetName(), "mall_"+service+"_redis_pool_") || len(family.Metric) != 1 || len(family.Metric[0].Label) != 1 || family.Metric[0].Label[0].GetName() != "service" || family.Metric[0].Label[0].GetValue() != service {
			t.Fatalf("unexpected metric/cardinality: %v", family)
		}
		if strings.HasSuffix(family.GetName(), "wait_duration_seconds_total") && (family.GetType() != dto.MetricType_COUNTER || redisPoolMetricValue(family) != 1.5) {
			t.Fatal("seckill/BFF duration conversion or type changed", family)
		}
	}
}

type redisPoolQueryHook struct{ calls atomic.Int32 }

func (h *redisPoolQueryHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		h.calls.Add(1)
		return next(ctx, network, addr)
	}
}
func (h *redisPoolQueryHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		h.calls.Add(1)
		return next(ctx, cmd)
	}
}
func (h *redisPoolQueryHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		h.calls.Add(1)
		return next(ctx, cmds)
	}
}

func TestRegisterBothRedisPoolsDoesNotQueryOrMutateClients(t *testing.T) {
	if err := RegisterSeckillRedisPool(nil); err == nil {
		t.Fatal("nil seckill client accepted")
	}
	registry := prometheus.NewPedanticRegistry()
	original := prometheus.DefaultRegisterer
	prometheus.DefaultRegisterer = registry
	t.Cleanup(func() { prometheus.DefaultRegisterer = original })
	for _, service := range []string{"bff", "seckill"} {
		client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", PoolSize: 3, ContextTimeoutEnabled: true})
		t.Cleanup(func() { _ = client.Close() })
		hook := &redisPoolQueryHook{}
		client.AddHook(hook)
		options := *client.Options()
		register := RegisterBFFRedisPool
		if service == "seckill" {
			register = RegisterSeckillRedisPool
		}
		if err := register(client); err != nil {
			t.Fatal(err)
		}
		if _, err := registry.Gather(); err != nil {
			t.Fatal(err)
		}
		if hook.calls.Load() != 0 || client.PoolStats().TotalConns != 0 {
			t.Fatal("registration/scrape queried Redis", service, hook.calls.Load())
		}
		if client.Options().PoolSize != options.PoolSize || client.Options().ContextTimeoutEnabled != options.ContextTimeoutEnabled || client.Options().MaxRetries != options.MaxRetries {
			t.Fatal("collector mutated client", service)
		}
		if err := register(client); err == nil {
			t.Fatal("duplicate collector accepted", service)
		}
	}
	families, err := registry.Gather()
	if err != nil || len(families) != 16 {
		t.Fatalf("dual registration families=%d error=%v", len(families), err)
	}
}

func gatherBFFRedisPool(t *testing.T, registry *prometheus.Registry) map[string]*dto.MetricFamily {
	t.Helper()
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if len(families) != 8 {
		t.Fatalf("fixed metric families=%d want=8", len(families))
	}
	out := make(map[string]*dto.MetricFamily, len(families))
	for _, f := range families {
		if len(f.Metric) != 1 || len(f.Metric[0].Label) != 1 || f.Metric[0].Label[0].GetName() != "service" || f.Metric[0].Label[0].GetValue() != "bff" {
			t.Fatalf("unexpected identity labels/cardinality: %v", f)
		}
		out[f.GetName()] = f
	}
	return out
}

func redisPoolMetricValue(f *dto.MetricFamily) float64 {
	if f.GetType() == dto.MetricType_COUNTER {
		return f.Metric[0].GetCounter().GetValue()
	}
	return f.Metric[0].GetGauge().GetValue()
}

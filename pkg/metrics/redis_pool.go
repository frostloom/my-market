package metrics

import (
	"errors"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
)

// RegisterBFFRedisPool registers one collector for the BFF's existing Redis
// client. It does not issue Redis commands or alter the client, hooks or pool.
// The caller retains ownership of the client and should register before serving.
func RegisterBFFRedisPool(client *redis.Client) error {
	if client == nil {
		return errors.New("BFF Redis pool metrics require a client")
	}
	return prometheus.DefaultRegisterer.Register(newBFFRedisPoolCollector(client.PoolStats, client.Options().PoolSize))
}

// RegisterSeckillRedisPool observes the seckill API's existing pool without
// issuing Redis commands or changing client options, hooks or ownership.
func RegisterSeckillRedisPool(client *redis.Client) error {
	if client == nil {
		return errors.New("seckill Redis pool metrics require a client")
	}
	return prometheus.DefaultRegisterer.Register(newRedisPoolCollector(client.PoolStats, client.Options().PoolSize, "mall_seckill_redis_pool_", "seckill"))
}

type redisPoolCollector struct {
	stats    func() *redis.PoolStats
	poolSize int
	descs    [8]*prometheus.Desc
}

func newBFFRedisPoolCollector(stats func() *redis.PoolStats, poolSize int) *redisPoolCollector {
	return newRedisPoolCollector(stats, poolSize, "mall_bff_redis_pool_", "bff")
}

// Prefix and service are fixed by the two registration wrappers, not derived
// from request identities, addresses, credentials or process environment.
func newRedisPoolCollector(stats func() *redis.PoolStats, poolSize int, prefix, service string) *redisPoolCollector {
	c := &redisPoolCollector{stats: stats, poolSize: poolSize}
	metrics := [8]struct{ name, help string }{
		{"wait_total", "Cumulative connection acquisition waits reported by the Redis client pool"},
		{"wait_duration_seconds_total", "Cumulative connection acquisition wait duration reported by the Redis client pool, in seconds"},
		{"timeouts_total", "Cumulative connection wait timeouts reported by the Redis client pool"},
		{"connections", "Current total connections reported by the Redis client pool"},
		{"idle_connections", "Current idle connections reported by the Redis client pool"},
		{"hits_total", "Cumulative free connection hits reported by the Redis client pool"},
		{"misses_total", "Cumulative free connection misses reported by the Redis client pool"},
		{"configured_size", "Configured base Redis connection pool size; not an active connection ceiling"},
	}
	for i, m := range metrics {
		c.descs[i] = prometheus.NewDesc(prefix+m.name, m.help, nil, prometheus.Labels{"service": service})
	}
	return c
}

func (c *redisPoolCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, desc := range c.descs {
		ch <- desc
	}
}

func (c *redisPoolCollector) Collect(ch chan<- prometheus.Metric) {
	// Read a single live PoolStats snapshot per scrape, not eight separate reads.
	// These are the library's aggregate cumulative counters, not a per-request
	// timing decomposition. Underlying uint32 counters retain their wrap behavior.
	s := c.stats()
	values := [8]float64{
		float64(s.WaitCount), float64(s.WaitDurationNs) / 1e9,
		float64(s.Timeouts), float64(s.TotalConns), float64(s.IdleConns),
		float64(s.Hits), float64(s.Misses), float64(c.poolSize),
	}
	types := [8]prometheus.ValueType{
		prometheus.CounterValue, prometheus.CounterValue, prometheus.CounterValue,
		prometheus.GaugeValue, prometheus.GaugeValue,
		prometheus.CounterValue, prometheus.CounterValue, prometheus.GaugeValue,
	}
	for i, value := range values {
		ch <- prometheus.MustNewConstMetric(c.descs[i], types[i], value)
	}
}

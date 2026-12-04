package main

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	defaultBFFRedisPoolSize = 512
	defaultBFFRedisMinIdle  = 64
	maxBFFRedisPoolSize     = 2048
)

type bffRedisPoolConfig struct {
	size    int
	minIdle int
}

func (c bffRedisPoolConfig) validate() error {
	if c.size < 1 || c.size > maxBFFRedisPoolSize || c.minIdle < 0 || c.minIdle > c.size {
		return errors.New("invalid BFF Redis pool configuration")
	}
	return nil
}

// Values are independent overrides: lowering size below the default idle target
// requires setting the idle target too. Invalid values never silently fall back.
func bffRedisPoolConfigFromEnv(lookup func(string) (string, bool)) (bffRedisPoolConfig, error) {
	c := bffRedisPoolConfig{size: defaultBFFRedisPoolSize, minIdle: defaultBFFRedisMinIdle}
	for _, field := range []struct {
		key string
		dst *int
	}{
		{"BFF_REDIS_POOL_SIZE", &c.size},
		{"BFF_REDIS_MIN_IDLE_CONNS", &c.minIdle},
	} {
		raw, present := lookup(field.key)
		if !present {
			continue
		}
		if raw == "" {
			return bffRedisPoolConfig{}, errors.New("invalid BFF Redis pool configuration")
		}
		for _, ch := range raw {
			if ch < '0' || ch > '9' {
				return bffRedisPoolConfig{}, errors.New("invalid BFF Redis pool configuration")
			}
		}
		n, err := strconv.Atoi(raw)
		if err != nil {
			return bffRedisPoolConfig{}, errors.New("invalid BFF Redis pool configuration")
		}
		*field.dst = n
	}
	if err := c.validate(); err != nil {
		return bffRedisPoolConfig{}, err
	}
	return c, nil
}

// Keep the test wrapper deterministic and independent of process environment.
func newBFFRedisClient(addr string) *redis.Client {
	client, _ := newBFFRedisClientWithConfig(addr, bffRedisPoolConfig{defaultBFFRedisPoolSize, defaultBFFRedisMinIdle})
	return client
}

func newBFFRedisClientWithConfig(addr string, cfg bffRedisPoolConfig) (*redis.Client, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return redis.NewClient(&redis.Options{
		Addr:                  addr,
		ContextTimeoutEnabled: true,
		PoolSize:              cfg.size,
		MinIdleConns:          cfg.minIdle,
		MaxIdleConns:          cfg.size,
		MaxActiveConns:        cfg.size,
	}), nil
}

// Prewarm distinct leased connections before serving, never by slowing a buy.
// Conn borrows lazily; each first Ping forces acquisition, and its lease is held
// until all Ping attempts finish. Errors/cancellation still release every lease.
// Socket deadlines require the construction option; never mutate injected clients.
func warmBFFRedisPool(ctx context.Context, client *redis.Client) error {
	if client == nil {
		return errors.New("BFF Redis pool warmup requires a client")
	}
	o := client.Options()
	if !o.ContextTimeoutEnabled || o.PoolSize < 1 || o.PoolSize > maxBFFRedisPoolSize || o.MaxActiveConns != o.PoolSize || o.MaxIdleConns != o.PoolSize {
		return errors.New("BFF Redis pool warmup requires a bounded configured client")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	// Initialize the parent before deriving concurrent Conn clients. In pinned
	// go-redis, Conn shares Options but has its own option lock; initial automatic
	// maintenance-notification fallback must settle on the parent first.
	if err := client.Ping(ctx).Err(); err != nil {
		return errors.Join(errors.New("BFF Redis pool warmup failed"), ctx.Err())
	}
	leases := make([]*redis.Conn, o.PoolSize)
	failures := make([]error, o.PoolSize)
	var ready sync.WaitGroup
	ready.Add(o.PoolSize)
	for i := range leases {
		go func(i int) {
			defer ready.Done()
			leases[i] = client.Conn()
			failures[i] = leases[i].Ping(ctx).Err()
		}(i)
	}
	ready.Wait()
	var failed, releaseFailed bool
	for i, lease := range leases {
		failed = failed || failures[i] != nil
		if lease != nil {
			closeErr := lease.Close()
			releaseFailed = releaseFailed || closeErr != nil
		}
	}
	var result error
	if failed {
		result = errors.New("BFF Redis pool warmup failed")
	}
	if releaseFailed {
		result = errors.Join(result, errors.New("BFF Redis pool warmup release failed"))
	}
	if err := ctx.Err(); err != nil {
		result = errors.Join(result, err)
	}
	return result
}

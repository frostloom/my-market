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
	defaultSeckillRedisPoolSize = 512
	defaultSeckillRedisMinIdle  = 64
	maxSeckillRedisPoolSize     = 2048
)

type seckillRedisPoolConfig struct {
	size    int
	minIdle int
}

func (c seckillRedisPoolConfig) validate() error {
	if c.size < 1 || c.size > maxSeckillRedisPoolSize || c.minIdle < 0 || c.minIdle > c.size {
		return errors.New("invalid seckill Redis pool configuration")
	}
	return nil
}

// Overrides are independent; absent idle remains64 even if size is lowered.
// Empty, signed, whitespace, overflow or out-of-range values do not fall back.
func seckillRedisPoolConfigFromEnv(lookup func(string) (string, bool)) (seckillRedisPoolConfig, error) {
	c := seckillRedisPoolConfig{size: defaultSeckillRedisPoolSize, minIdle: defaultSeckillRedisMinIdle}
	for _, field := range []struct {
		key string
		dst *int
	}{
		{"SECKILL_REDIS_POOL_SIZE", &c.size},
		{"SECKILL_REDIS_MIN_IDLE_CONNS", &c.minIdle},
	} {
		raw, present := lookup(field.key)
		if !present {
			continue
		}
		if raw == "" {
			return seckillRedisPoolConfig{}, errors.New("invalid seckill Redis pool configuration")
		}
		for _, ch := range raw {
			if ch < '0' || ch > '9' {
				return seckillRedisPoolConfig{}, errors.New("invalid seckill Redis pool configuration")
			}
		}
		n, err := strconv.Atoi(raw)
		if err != nil {
			return seckillRedisPoolConfig{}, errors.New("invalid seckill Redis pool configuration")
		}
		*field.dst = n
	}
	if err := c.validate(); err != nil {
		return seckillRedisPoolConfig{}, err
	}
	return c, nil
}

func newSeckillRedisClient(addr, password string, cfg seckillRedisPoolConfig) (*redis.Client, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return redis.NewClient(&redis.Options{
		Addr:                  addr,
		Password:              password,
		DialTimeout:           2 * time.Second,
		ReadTimeout:           2 * time.Second,
		WriteTimeout:          2 * time.Second,
		MaxRetries:            -1,
		ContextTimeoutEnabled: true,
		PoolSize:              cfg.size,
		MinIdleConns:          cfg.minIdle,
		MaxIdleConns:          cfg.size,
		MaxActiveConns:        cfg.size,
	}), nil
}

// Prewarm distinct sticky leases before listening, never by slowing a buy.
// A Conn borrows lazily: Ping forces acquisition and the lease stays held until
// every Ping finishes. Partial failure/cancellation still releases all leases.
func warmSeckillRedisPool(ctx context.Context, client *redis.Client) error {
	if client == nil {
		return errors.New("seckill Redis pool warmup requires a client")
	}
	o := client.Options()
	if !o.ContextTimeoutEnabled || o.PoolSize < 1 || o.PoolSize > maxSeckillRedisPoolSize || o.MaxActiveConns != o.PoolSize || o.MaxIdleConns != o.PoolSize {
		return errors.New("seckill Redis pool warmup requires a bounded configured client")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	// Conn shares Options but owns a separate option lock in pinned go-redis.
	// Settle initial maintenance-notification fallback on the parent before fanout.
	if err := client.Ping(ctx).Err(); err != nil {
		return errors.Join(errors.New("seckill Redis pool warmup failed"), ctx.Err())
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
			releaseFailed = lease.Close() != nil || releaseFailed
		}
	}
	var result error
	if failed {
		result = errors.New("seckill Redis pool warmup failed")
	}
	if releaseFailed {
		result = errors.Join(result, errors.New("seckill Redis pool warmup release failed"))
	}
	return errors.Join(result, ctx.Err())
}

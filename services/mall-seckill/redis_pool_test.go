package main

import (
	"context"
	"errors"
	"net"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func seckillPoolOptionsFingerprint(o *redis.Options) any {
	return struct {
		addr, password                       string
		pool, idle, minIdle, active, retries int
		context                              bool
		dial, read, write, poolTimeout       time.Duration
	}{o.Addr, o.Password, o.PoolSize, o.MaxIdleConns, o.MinIdleConns, o.MaxActiveConns, o.MaxRetries, o.ContextTimeoutEnabled, o.DialTimeout, o.ReadTimeout, o.WriteTimeout, o.PoolTimeout}
}

func TestSeckillRedisPoolConfigStrictBounds(t *testing.T) {
	lookup := func(values map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := values[k]; return v, ok }
	}
	defaults, err := seckillRedisPoolConfigFromEnv(lookup(nil))
	if err != nil || defaults != (seckillRedisPoolConfig{size: 512, minIdle: 64}) {
		t.Fatal(defaults, err)
	}
	for _, tc := range []struct {
		name   string
		values map[string]string
		want   seckillRedisPoolConfig
	}{
		{"zero_idle", map[string]string{"SECKILL_REDIS_MIN_IDLE_CONNS": "0"}, seckillRedisPoolConfig{512, 0}},
		{"small", map[string]string{"SECKILL_REDIS_POOL_SIZE": "1", "SECKILL_REDIS_MIN_IDLE_CONNS": "1"}, seckillRedisPoolConfig{1, 1}},
		{"upper", map[string]string{"SECKILL_REDIS_POOL_SIZE": "2048", "SECKILL_REDIS_MIN_IDLE_CONNS": "2048"}, seckillRedisPoolConfig{2048, 2048}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := seckillRedisPoolConfigFromEnv(lookup(tc.values))
			if err != nil || got != tc.want {
				t.Fatal(got, err)
			}
		})
	}
	for _, key := range []string{"SECKILL_REDIS_POOL_SIZE", "SECKILL_REDIS_MIN_IDLE_CONNS"} {
		for _, value := range []string{"", "-1", "+2", " 2", "2 ", "1.5", "SECRET", "999999999999999999999999", "2049"} {
			t.Run(key+"/"+value, func(t *testing.T) {
				_, err := seckillRedisPoolConfigFromEnv(lookup(map[string]string{key: value}))
				if err == nil || strings.Contains(err.Error(), "SECRET") {
					t.Fatal("invalid value not rejected safely", err)
				}
			})
		}
	}
	for _, values := range []map[string]string{
		{"SECKILL_REDIS_POOL_SIZE": "0"},
		{"SECKILL_REDIS_POOL_SIZE": "32"}, // absent idle remains64, no silent clamp
		{"SECKILL_REDIS_POOL_SIZE": "64", "SECKILL_REDIS_MIN_IDLE_CONNS": "65"},
	} {
		if _, err := seckillRedisPoolConfigFromEnv(lookup(values)); err == nil {
			t.Fatal("invalid relationship accepted")
		}
	}
}

func TestSeckillRedisPoolInvalidConfigPrecedesDependencies(t *testing.T) {
	t.Setenv("SECKILL_REDIS_POOL_SIZE", "SECRET")
	t.Setenv("MARKET_MYSQL_DSN", "")
	if err := run(); err == nil || err.Error() != "invalid seckill Redis pool configuration" {
		t.Fatal("pool configuration did not reject before dependency setup", err)
	}
}

func TestSeckillRedisPoolConstructorPreservesOptionsAndCaps(t *testing.T) {
	for _, cfg := range []seckillRedisPoolConfig{{0, 0}, {2049, 0}, {1, -1}, {1, 2}} {
		if c, err := newSeckillRedisClient("127.0.0.1:1", "SECRET", cfg); err == nil || c != nil {
			t.Fatal("invalid configuration constructed client", cfg)
		}
	}
	c, err := newSeckillRedisClient("127.0.0.1:1", "SECRET", seckillRedisPoolConfig{3, 0})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	o := c.Options()
	if o.Addr != "127.0.0.1:1" || o.Password != "SECRET" || o.PoolSize != 3 || o.MaxActiveConns != 3 || o.MaxIdleConns != 3 || o.MinIdleConns != 0 || !o.ContextTimeoutEnabled ||
		o.MaxRetries != 0 || o.DialTimeout != 2*time.Second || o.ReadTimeout != 2*time.Second || o.WriteTimeout != 2*time.Second {
		t.Fatal("pool constructor changed existing options")
	}
}

func TestWarmSeckillRedisPoolDistinctConnectionsReusableAndCapped(t *testing.T) {
	mr := miniredis.RunT(t)
	c, err := newSeckillRedisClient(mr.Addr(), "", seckillRedisPoolConfig{4, 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	options := seckillPoolOptionsFingerprint(c.Options())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := warmSeckillRedisPool(ctx, c); err != nil {
		t.Fatal(err)
	}
	s := c.PoolStats()
	if s.TotalConns != 4 || s.IdleConns != 4 || !reflect.DeepEqual(options, seckillPoolOptionsFingerprint(c.Options())) {
		t.Fatal("warmup did not retain distinct ready connections or changed options", s)
	}
	beforeMisses := s.Misses
	leased := make([]*redis.Conn, 4)
	for i := range leased {
		leased[i] = c.Conn()
		defer leased[i].Close()
		if err := leased[i].Ping(ctx).Err(); err != nil {
			t.Fatal(err)
		}
	}
	short, cancelShort := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancelShort()
	if err := c.Ping(short).Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("MaxActiveConns did not cap held pool", err)
	}
	if s := c.PoolStats(); s.TotalConns != 4 || s.Misses != beforeMisses {
		t.Fatal("pool grew beyond cap or warm connections redialed", s)
	}
	for _, conn := range leased {
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Ping(ctx).Err(); err != nil {
		t.Fatal("released connections not reusable", err)
	}
	if s := c.PoolStats(); s.TotalConns != 4 || s.IdleConns != 4 {
		t.Fatal("leased connections not returned", s)
	}
}

type seckillWarmFailureHook struct{ seen atomic.Int32 }

func (*seckillWarmFailureHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h *seckillWarmFailureHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "ping" && h.seen.Add(1) == 2 {
			return errors.New("injected failure")
		}
		return next(ctx, cmd)
	}
}
func (*seckillWarmFailureHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func TestWarmSeckillRedisPoolFailureReleasesAllLeases(t *testing.T) {
	mr := miniredis.RunT(t)
	c, err := newSeckillRedisClient(mr.Addr(), "", seckillRedisPoolConfig{3, 0})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	c.AddHook(&seckillWarmFailureHook{})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := warmSeckillRedisPool(ctx, c); err == nil {
		t.Fatal("partial failure passed")
	}
	if s := c.PoolStats(); s.IdleConns != s.TotalConns || s.PendingRequests != 0 {
		t.Fatal("failure leaked leases", s)
	}
	if err := warmSeckillRedisPool(ctx, c); err != nil {
		t.Fatal("failed warmup prevented reuse", err)
	}
	if s := c.PoolStats(); s.TotalConns != 3 || s.IdleConns != 3 {
		t.Fatal(s)
	}
}

func TestWarmSeckillRedisPoolCancellationBoundsSocketAndReleases(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	c, err := newSeckillRedisClient(listener.Addr().String(), "", seckillRedisPoolConfig{3, 0})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := warmSeckillRedisPool(ctx, c); err == nil {
		t.Fatal("stalled network warmup passed")
	}
	if time.Since(start) > time.Second {
		t.Fatal("warmup ignored context socket deadline")
	}
	if s := c.PoolStats(); s.PendingRequests != 0 || s.IdleConns != s.TotalConns {
		t.Fatal("cancellation leaked leases", s)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	cancel2()
	if err := warmSeckillRedisPool(ctx2, c); !errors.Is(err, context.Canceled) {
		t.Fatal("pre-cancel ignored", err)
	}
}

func TestWarmSeckillRedisPoolRejectsInvalidClientWithoutMutation(t *testing.T) {
	if err := warmSeckillRedisPool(context.Background(), nil); err == nil {
		t.Fatal("nil accepted")
	}
	c := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", PoolSize: 2})
	t.Cleanup(func() { _ = c.Close() })
	o := seckillPoolOptionsFingerprint(c.Options())
	if err := warmSeckillRedisPool(context.Background(), c); err == nil {
		t.Fatal("unbounded socket client accepted")
	}
	if !reflect.DeepEqual(o, seckillPoolOptionsFingerprint(c.Options())) || c.PoolStats().TotalConns != 0 {
		t.Fatal("invalid client mutated")
	}
}

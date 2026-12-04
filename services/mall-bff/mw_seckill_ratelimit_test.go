package main

import (
	"context"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"
)

func tokenBucketRequest(rdb *redis.Client) int {
	gin.SetMode(gin.ReleaseMode)
	e := gin.New()
	e.Use(errShape(slog.Default()))
	e.Use(func(c *gin.Context) { c.Set(ctxKeyTenant, uint64(920901)) })
	e.POST("/", seckillRateLimitMiddleware(rdb, 5, 10), func(c *gin.Context) { c.Status(202) })
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest("POST", "/", nil))
	return w.Code
}
func TestSeckillRateLimitIsTokenBucket(t *testing.T) {
	mr := miniredis.RunT(t)
	now := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	mr.SetTime(now)
	r := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer r.Close()
	for i := 0; i < 5; i++ {
		if got := tokenBucketRequest(r); got != 202 {
			t.Fatal(got)
		}
	}
	if got := tokenBucketRequest(r); got != 429 {
		t.Fatal(got)
	}
	mr.FastForward(6 * time.Second)
	mr.SetTime(now.Add(6 * time.Second))
	if got := tokenBucketRequest(r); got != 202 {
		t.Fatal(got)
	}
	if got := tokenBucketRequest(r); got != 429 {
		t.Fatal(got)
	}
	if mr.TTL("seckill:tb:{920901}") <= 0 {
		t.Fatal("missing expiry")
	}
}
func TestSeckillRateLimitRefillCapsAndTenantIsolation(t *testing.T) {
	mr := miniredis.RunT(t)
	now := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	mr.SetTime(now)
	r := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer r.Close()
	for i := 0; i < 5; i++ {
		tokenBucketRequest(r)
	}
	mr.SetTime(now.Add(time.Hour))
	for i := 0; i < 5; i++ {
		if tokenBucketRequest(r) != 202 {
			t.Fatal("refill not capped correctly")
		}
	}
	if tokenBucketRequest(r) != 429 {
		t.Fatal("refill exceeded capacity")
	}
	if n := r.HLen(context.Background(), "seckill:tb:{920902}").Val(); n != 0 {
		t.Fatal("wrong tenant affected")
	}
}

func TestSeckillRateLimitFailOpenOnRedisError(t *testing.T) {
	r := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	r.Close()
	if got := tokenBucketRequest(r); got != 202 {
		t.Fatal(got)
	}
	if got := tokenBucketRequest(nil); got != 202 {
		t.Fatal(got)
	}
}
func TestSeckillRateLimitMalformedStateObservable(t *testing.T) {
	mr := miniredis.RunT(t)
	r := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer r.Close()
	r.Set(context.Background(), "seckill:tb:{920901}", "bad", 0)
	if got := tokenBucketRequest(r); got != 202 {
		t.Fatal(got)
	}
	v, _ := mr.Get("seckill:tb:{920901}")
	if v != "bad" {
		t.Fatal("state corruption hidden")
	}
}

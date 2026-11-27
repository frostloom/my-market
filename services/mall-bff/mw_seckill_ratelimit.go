package main

import (
	"context"
	"fmt"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"log/slog"
	"time"
)

// Redis TIME is authoritative; TTL lasts long enough to refill an empty bucket.
// Wrong types/malformed state raise a Lua error and remain observable in logs.
var seckillBucket = redis.NewScript(`
local clock = redis.call('TIME')
local now = tonumber(clock[1])*1000 + math.floor(tonumber(clock[2])/1000)
local cap, refill = tonumber(ARGV[1]), tonumber(ARGV[2])
local state = redis.call('HMGET', KEYS[1], 'tokens', 'time')
local tokens, last = cap, now
if state[1] or state[2] then
 tokens, last = tonumber(state[1]), tonumber(state[2])
 if not tokens or not last or tokens < 0 or tokens > cap then
  return redis.error_reply('invalid seckill token bucket state')
 end
end
tokens = math.min(cap, tokens + math.max(0, now-last)*refill/60000)
local allowed = 0
if tokens >= 1 then tokens = tokens-1; allowed = 1 end
redis.call('HSET', KEYS[1], 'tokens', tokens, 'time', math.max(now,last))
redis.call('PEXPIRE', KEYS[1], math.ceil(cap*60000/refill)+60000)
return allowed
`)

func seckillRateLimitMiddleware(rdb *redis.Client, capacity int, refillPerMin int) gin.HandlerFunc {
	return func(c *gin.Context) {
		if rdb == nil {
			c.Next()
			return
		}
		if capacity <= 0 || refillPerMin <= 0 {
			slog.Error("invalid seckill bucket configuration")
			c.Next()
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		allowed, err := seckillBucket.Run(ctx, rdb, []string{fmt.Sprintf("seckill:tb:{%d}", tenantID(c))}, capacity, refillPerMin).Int()
		if err != nil {
			slog.Warn("seckill token bucket fail-open", "tenant", tenantID(c), "err", err)
			c.Next()
			return
		}
		if allowed == 0 {
			abortWith(c, mallerr.E(mallerr.CodeSeckillRateLimited, true, "抢购过于频繁，请稍后重试"))
			return
		}
		c.Next()
	}
}

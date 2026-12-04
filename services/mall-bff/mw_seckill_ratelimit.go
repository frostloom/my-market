package main

import (
	"context"
	"fmt"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/metrics"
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

// combinedSeckillLimiter preserves the sequential accounting contract in one
// Redis operation. Return {decision (0=allow, 1=basic deny, 2=seckill deny),
// basic error, seckill error}; errors fail open independently, never mask a
// healthy limiter's denial. pcall(INCR) validates Redis' exact int64 grammar and
// overflow before mutation; bucket state/math are validated before HSET because
// Lua errors do not roll back writes. Existing corrupt keys are not repaired.
var combinedSeckillLimiter = redis.NewScript(`
local function finite(n)
 return n and n == n and n ~= math.huge and n ~= -math.huge
end
if #KEYS ~= 2 or #ARGV ~= 3 then return {0, 1, 1} end
local limit, cap, refill = tonumber(ARGV[1]), tonumber(ARGV[2]), tonumber(ARGV[3])
if not finite(limit) or limit <= 0 or limit ~= math.floor(limit) or
   not finite(cap) or cap <= 0 or not finite(refill) or refill <= 0 then
 return {0, 1, 1}
end
local ttl = math.ceil(cap*60000/refill)+60000
if not finite(ttl) or ttl > 9007199254740991 then return {0, 1, 1} end
local basic_error = 0
local n = redis.pcall('INCR', KEYS[1])
if type(n) == 'table' and n.err then
 basic_error = 1
elseif n < 0 then
 basic_error = 1
else
 if n == 1 then
  local expiry = redis.pcall('PEXPIRE', KEYS[1], 60000)
  if expiry ~= 1 then basic_error = 1 end
 end
 if basic_error == 0 and n > limit then return {1, 0, 0} end
end
local clock = redis.pcall('TIME')
if clock.err then return {0, basic_error, 1} end
local seconds, micros = tonumber(clock[1]), tonumber(clock[2])
if not finite(seconds) or not finite(micros) then return {0, basic_error, 1} end
local now = seconds*1000 + math.floor(micros/1000)
local state = redis.pcall('HMGET', KEYS[2], 'tokens', 'time')
if state.err then return {0, basic_error, 1} end
local tokens, last = cap, now
if state[1] or state[2] then
 tokens, last = tonumber(state[1]), tonumber(state[2])
 if not finite(tokens) or not finite(last) or tokens < 0 or tokens > cap then
  return {0, basic_error, 1}
 end
end
tokens = math.min(cap, tokens + math.max(0, now-last)*refill/60000)
local stamp = math.max(now,last)
if not finite(tokens) or not finite(stamp) then return {0, basic_error, 1} end
local decision = 2
if tokens >= 1 then tokens = tokens-1; decision = 0 end
local write = redis.pcall('HSET', KEYS[2], 'tokens', tokens, 'time', stamp)
if type(write) == 'table' and write.err then return {0, basic_error, 1} end
local expiry = redis.pcall('PEXPIRE', KEYS[2], ttl)
if expiry ~= 1 then return {0, basic_error, 1} end
return {decision, basic_error, 0}
`)

// Use the original client so preexisting instrumentation/policy hooks run once.
// The request context is bounded below; honoring it for socket deadlines requires
// ContextTimeoutEnabled at client construction (as in newBFFRedisClient). Injected
// default-options clients retain their own socket timeout policy; do not mutate
// their Options or use WithTimeout, which drops hooks in the pinned go-redis.
func combinedSeckillRateLimitMiddleware(rdb *redis.Client, limit, capacity, refillPerMin int, log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		if rdb == nil {
			c.Next()
			return
		}
		key, ok := tenantRateLimitKey(c)
		if !ok {
			c.Next()
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		start := time.Now()
		result, err := combinedSeckillLimiter.Run(ctx, rdb, []string{
			"mall:rl:tenant:" + key, "seckill:tb:{" + key + "}",
		}, limit, capacity, refillPerMin).Slice()
		duration := time.Since(start)
		decision, basicError, seckillError := int64(0), int64(1), int64(1)
		if err == nil && len(result) == 3 {
			d, dOK := result[0].(int64)
			b, bOK := result[1].(int64)
			s, sOK := result[2].(int64)
			if dOK && bOK && sOK && d >= 0 && d <= 2 && b >= 0 && b <= 1 && s >= 0 && s <= 1 {
				decision, basicError, seckillError = d, b, s
			}
		}
		outcome := "ok"
		if err != nil || basicError != 0 || seckillError != 0 {
			outcome = "error"
		} else if decision != 0 {
			outcome = "rejected"
		}
		metrics.ObserveSeckillStage("bff", "combined_limiter", outcome, duration)
		if basicError != 0 {
			log.Warn("combined basic limiter fail-open", "err", err)
		}
		if seckillError != 0 {
			log.Warn("combined seckill limiter fail-open", "err", err)
		}
		switch decision {
		case 1:
			abortWith(c, mallerr.E(mallerr.CodeRateLimited, false, "请求过于频繁，请稍后重试"))
		case 2:
			abortWith(c, mallerr.E(mallerr.CodeSeckillRateLimited, true, "抢购过于频繁，请稍后重试"))
		default:
			c.Next()
		}
	}
}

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
		start := time.Now()
		allowed, err := seckillBucket.Run(ctx, rdb, []string{fmt.Sprintf("seckill:tb:{%d}", tenantID(c))}, capacity, refillPerMin).Int()
		duration := time.Since(start)
		outcome := "ok"
		if err != nil {
			outcome = "error"
		} else if allowed == 0 {
			outcome = "rejected"
		}
		metrics.ObserveSeckillStage("bff", "seckill_limiter", outcome, duration)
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

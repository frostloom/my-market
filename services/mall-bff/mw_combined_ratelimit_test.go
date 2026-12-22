package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/frostloom/my-market/gen/go/commerce"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"
)

const combinedBasicKey = "mall:rl:tenant:920901"
const combinedBucketKey = "seckill:tb:{920901}"

// Counts every application command, not just script calls: no hidden GET/TIME.
type combinedHook struct {
	commands []string
	inspect  func(context.Context) error
}

func (h *combinedHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h *combinedHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h *combinedHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		// HELLO is part of go-redis connection setup; background pool filling
		// can interleave it with application commands on larger pools.
		if cmd.Name() != "hello" {
			h.commands = append(h.commands, cmd.Name())
			if h.inspect != nil {
				if err := h.inspect(ctx); err != nil {
					return err
				}
			}
		}
		return next(ctx, cmd)
	}
}
func combinedFixture(t *testing.T) (*miniredis.Miniredis, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	mr.SetTime(time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC))
	r := redis.NewClient(&redis.Options{Addr: mr.Addr(), ContextTimeoutEnabled: true})
	t.Cleanup(func() { _ = r.Close() })
	return mr, r
}
func combinedRequest(r *redis.Client, limit int, log *slog.Logger, ctx context.Context) *httptest.ResponseRecorder {
	e := gin.New()
	e.Use(errShape(log), func(c *gin.Context) { c.Set(ctxKeyTenant, uint64(920901)) })
	e.POST("/", combinedSeckillRateLimitMiddleware(r, limit, 5, 10, log), func(c *gin.Context) { c.Status(202) })
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest("POST", "/", nil).WithContext(ctx))
	return w
}
func combinedError(t *testing.T, w *httptest.ResponseRecorder, code, message string) {
	t.Helper()
	var body struct {
		Code      string `json:"code"`
		Error     string `json:"error"`
		Retryable bool   `json:"retryable"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != 429 || body.Code != code || body.Error != message || !body.Retryable || w.Header().Get("Retry-After") != "" {
		t.Fatalf("changed retry/error contract: %d %s headers=%v", w.Code, w.Body.String(), w.Header())
	}
}
func TestCombinedBurstRefillAccountingAndTTL(t *testing.T) {
	mr, r := combinedFixture(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if w := combinedRequest(r, 120, slog.Default(), ctx); w.Code != 202 {
			t.Fatal(w.Body.String())
		}
	}
	combinedError(t, combinedRequest(r, 120, slog.Default(), ctx), "MALL_40004", "抢购过于频繁，请稍后重试")
	if v, _ := mr.Get(combinedBasicKey); v != "6" {
		t.Fatal("seckill denial must consume basic", v)
	}
	if mr.TTL(combinedBasicKey) != time.Minute || mr.TTL(combinedBucketKey) != 90*time.Second {
		t.Fatal("initial TTL contract changed")
	}
	mr.FastForward(6 * time.Second)
	mr.SetTime(time.Date(2026, 11, 28, 0, 0, 6, 0, time.UTC))
	if combinedRequest(r, 120, slog.Default(), ctx).Code != 202 {
		t.Fatal("one token must refill at 6s")
	}
	combinedError(t, combinedRequest(r, 120, slog.Default(), ctx), "MALL_40004", "抢购过于频繁，请稍后重试")
	if mr.TTL(combinedBasicKey) != 54*time.Second || mr.TTL(combinedBucketKey) != 90*time.Second {
		t.Fatal("basic TTL refreshed or bucket TTL changed")
	}
	// A future last timestamp must not refill when Redis TIME moves backwards.
	mr.HSet(combinedBucketKey, "tokens", "0", "time", "1795824060000")
	combinedError(t, combinedRequest(r, 120, slog.Default(), ctx), "MALL_40004", "抢购过于频繁，请稍后重试")
	// An hour of Redis time refills to five, not an unlimited burst.
	mr.SetTime(time.Date(2026, 11, 28, 1, 0, 0, 0, time.UTC))
	for i := 0; i < 5; i++ {
		if combinedRequest(r, 120, slog.Default(), ctx).Code != 202 {
			t.Fatal("refill must cap at five")
		}
	}
	combinedError(t, combinedRequest(r, 120, slog.Default(), ctx), "MALL_40004", "抢购过于频繁，请稍后重试")
	mr.FastForward(time.Minute)
	if combinedRequest(r, 120, slog.Default(), ctx).Code != 429 {
		t.Fatal("empty bucket changed across basic expiry")
	}
	if v, _ := mr.Get(combinedBasicKey); v != "1" || mr.TTL(combinedBasicKey) != time.Minute {
		t.Fatal("first-only basic expiry/reset changed", v)
	}
}
func TestCombinedPrimaryDenialNeverTouchesBucket(t *testing.T) {
	for _, state := range []string{"absent", "valid", "corrupt"} {
		t.Run(state, func(t *testing.T) {
			mr, r := combinedFixture(t)
			_ = mr.Set(combinedBasicKey, "120")
			mr.SetTTL(combinedBasicKey, 17*time.Second)
			if state == "valid" {
				mr.HSet(combinedBucketKey, "tokens", "5", "time", "1795824000000")
			}
			if state == "corrupt" {
				_ = mr.Set(combinedBucketKey, "bad")
			}
			before := mr.Dump()
			combinedError(t, combinedRequest(r, 120, slog.Default(), context.Background()), "MALL_10006", "请求过于频繁，请稍后重试")
			if v, _ := mr.Get(combinedBasicKey); v != "121" {
				t.Fatal("primary must increment before denial", v)
			}
			if mr.TTL(combinedBasicKey) != 17*time.Second {
				t.Fatal("existing TTL changed")
			}
			_ = mr.Set(combinedBasicKey, "120")
			mr.SetTTL(combinedBasicKey, 17*time.Second)
			if mr.Dump() != before {
				t.Fatal("primary denial changed bucket")
			}
		})
	}
}
func TestCombinedIndependentCorruptionFailOpen(t *testing.T) {
	for _, basic := range []string{"valid", "wrongtype", "malformed", "overflow"} {
		for _, bucket := range []string{"valid", "wrongtype", "partial", "malformed", "nan", "infinite", "outofrange"} {
			t.Run(basic+"/"+bucket, func(t *testing.T) {
				mr, r := combinedFixture(t)
				switch basic {
				case "wrongtype":
					mr.HSet(combinedBasicKey, "x", "bad")
				case "malformed":
					_ = mr.Set(combinedBasicKey, "1.5")
				case "overflow":
					_ = mr.Set(combinedBasicKey, "9223372036854775807")
				}
				switch bucket {
				case "valid":
					mr.HSet(combinedBucketKey, "tokens", "0", "time", "1795824000000")
				case "wrongtype":
					_ = mr.Set(combinedBucketKey, "bad")
				case "partial":
					mr.HSet(combinedBucketKey, "tokens", "1")
				case "malformed":
					mr.HSet(combinedBucketKey, "tokens", "bad", "time", "1795824000000")
				case "nan":
					mr.HSet(combinedBucketKey, "tokens", "nan", "time", "1795824000000")
				case "infinite":
					mr.HSet(combinedBucketKey, "tokens", "0", "time", "inf")
				case "outofrange":
					mr.HSet(combinedBucketKey, "tokens", "6", "time", "1795824000000")
				}
				beforeDump := mr.Dump()
				var logs bytes.Buffer
				log := slog.New(slog.NewTextHandler(&logs, nil))
				outcome := "error"
				if basic == "valid" && bucket == "valid" {
					outcome = "rejected"
				}
				before := stageCount(t, "combined_limiter", outcome)
				w := combinedRequest(r, 120, log, context.Background())
				checkStageIncrement(t, "combined_limiter", outcome, before)
				if bucket == "valid" {
					combinedError(t, w, "MALL_40004", "抢购过于频繁，请稍后重试")
				} else if w.Code != 202 {
					t.Fatal(w.Code, w.Body.String())
				}
				if basic != "valid" && !strings.Contains(logs.String(), "basic limiter fail-open") {
					t.Fatal("basic failure not logged", logs.String())
				}
				if bucket != "valid" && !strings.Contains(logs.String(), "seckill limiter fail-open") {
					t.Fatal("bucket failure not logged", logs.String())
				}
				if basic == "valid" {
					if v, _ := mr.Get(combinedBasicKey); v != "1" {
						t.Fatal("bucket error lost basic accounting", v)
					}
					mr.Del(combinedBasicKey)
				}
				if bucket == "valid" {
					mr.SetTTL(combinedBucketKey, 0)
				}
				if mr.Dump() != beforeDump {
					t.Fatal("corrupt state mutated")
				}
			})
		}
	}
}
func TestCombinedInvalidInputsNoPartialWrites(t *testing.T) {
	for _, args := range [][]interface{}{{120, 0, 10}, {120, 5, "nan"}, {"bad", 5, 10}, {120, 5, "inf"}} {
		mr, r := combinedFixture(t)
		result, err := combinedSeckillLimiter.Run(context.Background(), r, []string{combinedBasicKey, combinedBucketKey}, args...).Slice()
		if err != nil || len(result) != 3 || result[0] != int64(0) || result[1] != int64(1) || result[2] != int64(1) || len(mr.Keys()) != 0 {
			t.Fatalf("invalid args mutated state: %v %v %v", result, err, mr.Keys())
		}
	}
}
func TestCombinedOneRoundtripAfterLoadAndSafeNoScriptFallback(t *testing.T) {
	_, r := combinedFixture(t)
	ctx := context.Background()
	if err := combinedSeckillLimiter.Load(ctx, r).Err(); err != nil {
		t.Fatal(err)
	}
	hook := &combinedHook{}
	r.AddHook(hook)
	beforeBasic, beforeBucket := stageCount(t, "basic_limiter", "ok"), stageCount(t, "seckill_limiter", "ok")
	before := stageCount(t, "combined_limiter", "ok")
	if combinedRequest(r, 120, slog.Default(), ctx).Code != 202 {
		t.Fatal("buy denied")
	}
	if !reflect.DeepEqual(hook.commands, []string{"evalsha"}) {
		t.Fatal("extra Redis roundtrip", hook.commands)
	}
	checkStageIncrement(t, "combined_limiter", "ok", before)
	if stageCount(t, "basic_limiter", "ok") != beforeBasic || stageCount(t, "seckill_limiter", "ok") != beforeBucket {
		t.Fatal("fake split-stage observations")
	}
	if err := r.ScriptFlush(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	hook.commands = nil
	if combinedRequest(r, 120, slog.Default(), ctx).Code != 202 || !reflect.DeepEqual(hook.commands, []string{"evalsha", "eval"}) {
		t.Fatal("NOSCRIPT fallback changed", hook.commands)
	}
}
func TestCombinedDefaultClientPreservesExistingHooks(t *testing.T) {
	mr := miniredis.RunT(t)
	r := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = r.Close() })
	ctx := context.Background()
	if err := r.Ping(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	options := *r.Options()
	hook := &combinedHook{}
	r.AddHook(hook)
	// Register the hook before middleware construction, as production tracing
	// or policy hooks would be registered on an injected default-options client.
	e := gin.New()
	e.Use(errShape(slog.Default()), func(c *gin.Context) { c.Set(ctxKeyTenant, uint64(920901)) })
	e.POST("/", combinedSeckillRateLimitMiddleware(r, 120, 5, 10, slog.Default()), func(c *gin.Context) { c.Status(202) })
	if err := combinedSeckillLimiter.Load(ctx, r).Err(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(hook.commands, []string{"script"}) {
		t.Fatal("preload dropped or duplicated parent hook", hook.commands)
	}
	request := func() {
		t.Helper()
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest("POST", "/", nil))
		if w.Code != 202 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	hook.commands = nil
	request()
	if !reflect.DeepEqual(hook.commands, []string{"evalsha"}) {
		t.Fatal("middleware dropped or duplicated parent hook", hook.commands)
	}
	if err := r.ScriptFlush(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	hook.commands = nil
	request()
	if !reflect.DeepEqual(hook.commands, []string{"evalsha", "eval"}) {
		t.Fatal("NOSCRIPT fallback dropped or duplicated parent hook", hook.commands)
	}
	if r.Options().ContextTimeoutEnabled != options.ContextTimeoutEnabled ||
		r.Options().ReadTimeout != options.ReadTimeout || r.Options().WriteTimeout != options.WriteTimeout ||
		r.Options().PoolTimeout != options.PoolTimeout || r.Options().PoolSize != options.PoolSize ||
		r.Options().MaxRetries != options.MaxRetries {
		t.Fatal("middleware mutated injected Redis options")
	}
}
func TestNewBFFRedisClientEnablesContextTimeoutBeforeUse(t *testing.T) {
	mr := miniredis.RunT(t)
	r := newBFFRedisClient(mr.Addr())
	t.Cleanup(func() { _ = r.Close() })
	defaults := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = defaults.Close() })
	options := r.Options()
	if options.Addr != mr.Addr() || !options.ContextTimeoutEnabled {
		t.Fatal("production Redis must honor context deadlines before any use")
	}
	if options.PoolSize != defaultBFFRedisPoolSize || options.MinIdleConns != defaultBFFRedisMinIdle ||
		options.MaxIdleConns != options.PoolSize || options.MaxActiveConns != options.PoolSize || options.MaxRetries != defaults.Options().MaxRetries ||
		options.ReadTimeout != defaults.Options().ReadTimeout || options.WriteTimeout != defaults.Options().WriteTimeout {
		t.Fatal("production pool sizing changed retry/socket timeout defaults")
	}
	hook := &combinedHook{}
	r.AddHook(hook)
	if err := r.Ping(context.Background()).Err(); err != nil {
		t.Fatal(err)
	}
	hook.commands = nil
	if err := combinedSeckillLimiter.Load(context.Background(), r).Err(); err != nil {
		t.Fatal(err)
	}
	if combinedRequest(r, 120, slog.Default(), context.Background()).Code != 202 ||
		!reflect.DeepEqual(hook.commands, []string{"script", "evalsha"}) {
		t.Fatal("production preload/buy must retain parent hooks once", hook.commands)
	}
}
func TestCombinedNilClosedCancelAndRequestBound(t *testing.T) {
	ctx := context.Background()
	if combinedRequest(nil, 120, slog.Default(), ctx).Code != 202 {
		t.Fatal("nil Redis fail-closed")
	}
	_, r := combinedFixture(t)
	type ctxKey struct{}
	hook := &combinedHook{inspect: func(c context.Context) error {
		d, ok := c.Deadline()
		if !ok || time.Until(d) > 2*time.Second || c.Value(ctxKey{}) != "kept" {
			t.Error("combined lost request bound/context")
		}
		return errors.New("injected Redis failure")
	}}
	r.AddHook(hook)
	before := stageCount(t, "combined_limiter", "error")
	if combinedRequest(r, 120, slog.Default(), context.WithValue(ctx, ctxKey{}, "kept")).Code != 202 {
		t.Fatal("Redis error fail-closed")
	}
	checkStageIncrement(t, "combined_limiter", "error", before)
	if !r.Options().ContextTimeoutEnabled {
		t.Fatal("changed Redis options")
	}
	cancelCtx, cancel := context.WithCancel(context.WithValue(ctx, ctxKey{}, "kept"))
	cancel()
	hook.inspect = func(c context.Context) error {
		if c.Err() != context.Canceled {
			t.Error("cancellation lost")
		}
		return c.Err()
	}
	if combinedRequest(r, 120, slog.Default(), cancelCtx).Code != 202 {
		t.Fatal("cancellation fail-closed")
	}
	hook.inspect = nil
	_ = r.Close()
	if combinedRequest(r, 120, slog.Default(), ctx).Code != 202 {
		t.Fatal("closed client fail-closed")
	}
}
func TestCombinedRouterDispatchAuthWarmupAndNoDoubleCount(t *testing.T) {
	mr, r := combinedFixture(t)
	fg := newFakeGateway(t)
	hook := &combinedHook{}
	r.AddHook(hook)
	goods := &stubGoods{listCategories: func(context.Context, *emptypb.Empty, ...grpc.CallOption) (*mallv1.ListCategoriesReply, error) {
		return &mallv1.ListCategoriesReply{}, nil
	}}
	a := NewApp(Config{GatewayBase: fg.srv.URL, CommerceEntry: "go"}, goods, nil, nil, nil, r, &stubSeckill{})
	token := fg.issue(t, 920901)
	// Category auth warmup still increments only the existing basic bucket.
	if w := seckillRequest(a, "GET", "/api/v1/categories", token); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if mr.Exists(combinedBucketKey) {
		t.Fatal("ordinary route consumed seckill bucket")
	}
	if err := combinedSeckillLimiter.Load(context.Background(), r).Err(); err != nil {
		t.Fatal(err)
	}
	hook.commands = nil
	if w := seckillRequest(a, "POST", "/api/v1/seckill/7/buy?ignored=1", token); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if v, _ := mr.Get(combinedBasicKey); v != "2" {
		t.Fatal("buy double-counted basic", v)
	}
	if !reflect.DeepEqual(hook.commands, []string{"evalsha"}) {
		t.Fatal("buy ran two limiters", hook.commands)
	}
	hook.commands = nil
	if w := seckillRequest(a, "POST", "/api/v1/seckill/7/buy", ""); w.Code != 401 || len(hook.commands) != 0 {
		t.Fatal("auth must precede dispatcher", w.Code, hook.commands)
	}
	// Explicit static FullPath+method match, not URL-prefix guessing.
	e := gin.New()
	e.Use(errShape(slog.Default()), func(c *gin.Context) { c.Set(ctxKeyTenant, uint64(920902)) }, authedRateLimitMiddleware(r, 120, slog.Default()))
	for _, p := range []struct{ method, path string }{{"GET", "/api/v1/seckill/:id/buy"}, {"POST", "/api/v1/seckill/:id/buy-extra"}, {"POST", "/api/v1/seckill/:id/buy/nested"}} {
		e.Handle(p.method, p.path, func(c *gin.Context) { c.Status(202) })
	}
	for _, p := range []struct{ method, path string }{{"GET", "/api/v1/seckill/7/buy"}, {"POST", "/api/v1/seckill/7/buy-extra"}, {"POST", "/api/v1/seckill/7/buy/nested"}} {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(p.method, p.path, nil))
		if w.Code != 202 {
			t.Fatal(w.Code)
		}
	}
	if mr.Exists("seckill:tb:{920902}") {
		t.Fatal("dispatcher prefix matched")
	}
}

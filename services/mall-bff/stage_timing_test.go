package main

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func stageCount(t *testing.T, stage, outcome string) uint64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != "mall_seckill_stage_duration_seconds" {
			continue
		}
		for _, m := range f.Metric {
			labels := map[string]string{}
			for _, l := range m.Label {
				labels[l.GetName()] = l.GetValue()
			}
			if len(labels) != 3 {
				t.Fatalf("unexpected labels %v", labels)
			}
			if labels["service"] == "bff" && labels["stage"] == stage && labels["outcome"] == outcome {
				return m.GetHistogram().GetSampleCount()
			}
		}
	}
	return 0
}

func checkStageIncrement(t *testing.T, stage, outcome string, before uint64) {
	t.Helper()
	if got := stageCount(t, stage, outcome); got != before+1 {
		t.Fatalf("%s/%s count=%d, want %d", stage, outcome, got, before+1)
	}
}

type timingTransport func(*http.Request) (*http.Response, error)

func (f timingTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestStageAuthPreNextAndBoundedFailures(t *testing.T) {
	const secret = "timing-only-private-session"
	type contextKey struct{}
	for _, tc := range []struct {
		name, outcome string
		status        int
		transportErr  error
		cache, cancel bool
		body          string
	}{
		{name: "hit", outcome: "cache_hit", status: 200, cache: true},
		{name: "miss", outcome: "cache_miss", status: 200, body: `{"id":7,"tenant_id":920901}`},
		{name: "revoked", outcome: "rejected", status: 401},
		{name: "malformed", outcome: "error", status: 200, body: `{"tenant_id":0}`},
		{name: "TLS", outcome: "error", status: 503, transportErr: tls.RecordHeaderError{Msg: "private-tls-detail"}},
		{name: "context", outcome: "error", status: 504, transportErr: context.Canceled, cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := stageCount(t, "auth", tc.outcome)
			sc := newSessionCache(time.Minute)
			if tc.cache {
				sc.set(secret, gatewayIdentity{UserID: 7, TenantID: 920901})
			}
			calls := 0
			gw := &gatewayClient{base: "https://auth.invalid", hc: &http.Client{Transport: timingTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Context().Value(contextKey{}) != "context-preserved" {
					t.Error("auth lost request context")
				}
				ck, err := r.Cookie("agw_user")
				if err != nil || ck.Value != secret || r.URL.Scheme != "https" {
					t.Error("auth transport changed")
				}
				if tc.cancel && r.Context().Err() != context.Canceled {
					t.Error("auth lost cancellation")
				}
				if tc.transportErr != nil {
					return nil, tc.transportErr
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body)), Header: make(http.Header)}, nil
			})}}
			e := gin.New()
			e.Use(errShape(slog.Default()), authMiddleware(slog.Default(), gw, sc))
			next := false
			e.GET("/private/:identity", func(c *gin.Context) {
				next = true
				// The observation must already exist when Next starts: timing
				// a deferred middleware return would include downstream work.
				checkStageIncrement(t, "auth", tc.outcome, before)
				if tenantID(c) != 920901 {
					t.Error("identity injection changed")
				}
				c.Status(200)
			})
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), contextKey{}, "context-preserved"))
			defer cancel()
			if tc.cancel {
				cancel()
			}
			r := httptest.NewRequest("GET", "/private/not-a-metric-label", nil).WithContext(ctx)
			r.Header.Set("Authorization", "Bearer "+secret)
			w := httptest.NewRecorder()
			e.ServeHTTP(w, r)
			checkStageIncrement(t, "auth", tc.outcome, before)
			if next != (tc.outcome == "cache_hit" || tc.outcome == "cache_miss") || (tc.cache && calls != 0) {
				t.Fatal("auth forwarding/cache behavior changed")
			}
			if tc.transportErr != nil && w.Code != tc.status {
				t.Fatalf("transport failure status=%d want=%d", w.Code, tc.status)
			}
		})
	}
	before := stageCount(t, "auth", "rejected")
	e := gin.New()
	e.Use(errShape(slog.Default()), authMiddleware(slog.Default(), nil, newSessionCache(time.Minute)))
	e.GET("/", func(c *gin.Context) { t.Error("missing auth forwarded") })
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	checkStageIncrement(t, "auth", "rejected", before)
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
}

func TestStageLimitersPreNextAndFailOpen(t *testing.T) {
	for _, stage := range []string{"basic_limiter", "seckill_limiter", "combined_limiter"} {
		t.Run(stage, func(t *testing.T) {
			mr := miniredis.RunT(t)
			rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
			defer rdb.Close()
			for i, outcome := range []string{"ok", "rejected", "error"} {
				if i == 2 {
					_ = rdb.Close()
				}
				before := stageCount(t, stage, outcome)
				e := gin.New()
				e.Use(errShape(slog.Default()), func(c *gin.Context) { c.Set(ctxKeyTenant, uint64(920901)) })
				mw := rateLimitMiddleware(rdb, "tenant", 1, tenantRateLimitKey, slog.Default())
				if stage == "seckill_limiter" {
					mw = seckillRateLimitMiddleware(rdb, 1, 1)
				} else if stage == "combined_limiter" {
					mw = combinedSeckillRateLimitMiddleware(rdb, 1, 1, 1, slog.Default())
				}
				next := false
				e.POST("/", mw, func(c *gin.Context) {
					next = true
					checkStageIncrement(t, stage, outcome, before)
					c.Status(202)
				})
				w := httptest.NewRecorder()
				e.ServeHTTP(w, httptest.NewRequest("POST", "/", nil))
				checkStageIncrement(t, stage, outcome, before)
				want := 202
				if outcome == "rejected" {
					want = 429
				}
				if w.Code != want || next != (outcome != "rejected") {
					t.Fatalf("limiter behavior changed: %d, next=%v", w.Code, next)
				}
			}
		})
	}
}

func TestStageGRPCBuyAndMetricsEndpoint(t *testing.T) {
	for _, tc := range []struct {
		outcome string
		err     error
		status  int
	}{
		{"ok", nil, 202},
		{"rejected", mallerr.ToGRPC(mallerr.E(mallerr.CodeSeckillSoldOut, false, "private-rejection-detail")), 409},
		{"rejected", status.Error(codes.ResourceExhausted, "private-limit-detail"), 429},
		{"error", status.Error(codes.Unavailable, "private-transport-detail"), 503},
		{"error", errors.New("private-unknown-detail"), 500},
	} {
		before := stageCount(t, "grpc_buy", tc.outcome)
		a, token := seckillTestApp(t, &stubSeckill{err: tc.err})
		w := seckillRequest(a, "POST", "/api/v1/seckill/7/buy", token)
		checkStageIncrement(t, "grpc_buy", tc.outcome, before)
		if w.Code != tc.status {
			t.Fatalf("buy status=%d want=%d", w.Code, tc.status)
		}
	}
	a, token := seckillTestApp(t, &stubSeckill{})
	before := stageCount(t, "grpc_buy", "ok")
	seckillRequest(a, "POST", "/api/v1/seckill/0/buy", token)
	if stageCount(t, "grpc_buy", "ok") != before {
		t.Fatal("invalid request timed as RPC")
	}
	w := seckillRequest(a, "GET", "/metrics", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "mall_seckill_stage_duration_seconds_bucket") {
		t.Fatalf("aggregate metrics not available without session: %d", w.Code)
	}
	for _, secret := range []string{token, "timing-only-private-session", "not-a-metric-label", "private-tls-detail", "private-transport-detail", "private-unknown-detail", "920901"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("metrics leaked identity/details %q", secret)
		}
	}
}

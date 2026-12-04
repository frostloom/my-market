package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/metrics"
	"github.com/go-sql-driver/mysql"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"strings"
)

func TestUnconfiguredControlTokenFailsBeforeExternalResources(t *testing.T) {
	t.Setenv("SECKILL_REDIS_POOL_SIZE", "512")
	t.Setenv("SECKILL_REDIS_MIN_IDLE_CONNS", "64")
	for _, secret := range []string{"", " ", " token", "token\n"} {
		t.Setenv("CONTROL_PLANE_TOKEN", secret)
		t.Setenv("MARKET_MYSQL_DSN", "not-a-valid-dsn")
		err := run()
		if err == nil || !strings.Contains(err.Error(), "CONTROL_PLANE_TOKEN") {
			t.Fatal("startup did not reject token before DSN", err)
		}
	}
}

func TestStageMetricsHealthMux(t *testing.T) {
	ready := newReadiness(health.NewServer())
	mux := healthMux(ready)
	metrics.ObserveSeckillStage("seckill", "buy_total", "ok", time.Millisecond)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `mall_seckill_stage_duration_seconds_count{outcome="ok",service="seckill",stage="buy_total"}`) {
		t.Fatalf("metrics unavailable while not ready: %d", w.Code)
	}
	for _, ok := range []bool{false, true} {
		ready.set(ok)
		w = httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		want := http.StatusServiceUnavailable
		if ok {
			want = http.StatusOK
		}
		if w.Code != want {
			t.Fatalf("readiness changed: %d want %d", w.Code, want)
		}
	}
}

func TestDependencyReadiness(t *testing.T) {
	good := func(context.Context) error { return nil }
	blocked := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	hs := health.NewServer()
	ready := newReadiness(hs)
	if rr := httptest.NewRecorder(); rr != nil {
		ready.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("initial health=%d", rr.Code)
		}
	}
	if err := checkDependencies(context.Background(), 20*time.Millisecond, good, good); err != nil {
		t.Fatal(err)
	}
	ready.set(true)
	rr := httptest.NewRecorder()
	ready.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("ready=%d", rr.Code)
	}
	start := time.Now()
	if err := checkDependencies(context.Background(), 20*time.Millisecond, good, blocked); err == nil {
		t.Fatal("blocked dep succeeded")
	}
	if time.Since(start) > time.Second {
		t.Fatal("unbounded check")
	}
	ready.set(false)
	response, err := hs.Check(context.Background(), &healthpb.HealthCheckRequest{Service: "mall.v1.SeckillService"})
	if err != nil || response.Status != healthpb.HealthCheckResponse_NOT_SERVING {
		t.Fatalf("grpc=%v %v", response, err)
	}
	if err := checkDependencies(context.Background(), 20*time.Millisecond, func(context.Context) error { return errors.New("down") }); err == nil {
		t.Fatal("unhealthy dep succeeded")
	}
}
func TestBoundedShutdownAndResourceClose(t *testing.T) {
	gs := grpc.NewServer()
	hs := health.NewServer()
	ready := newReadiness(hs)
	ready.set(true)
	httpSrv := &http.Server{}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := shutdownServers(ctx, gs, httpSrv); err != nil {
		t.Fatal(err)
	}
	blocked := make(chan struct{})
	finished := make(chan struct{})
	ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	err := closeResources(ctx2, func() error { <-blocked; return nil }, func() error { close(finished); return io.EOF })
	close(blocked)
	if err == nil {
		t.Fatal("close failures hidden")
	}
	select {
	case <-finished:
	default:
		t.Fatal("one blocked close prevented other closes")
	}
}

// TestTask9b1Fix1OpenListenersValidationBeforeBind proves a startup validation
// failure returns before any listener is bound: the injected listen func is never
// invoked, so an invalid managed schema/source can never reach a bound port.
func TestTask9b1Fix1OpenListenersValidationBeforeBind(t *testing.T) {
	listened := 0
	listen := func(string, string) (net.Listener, error) {
		listened++
		return nil, errors.New("unexpected bind")
	}
	// Validator fails: no Listen call, the validator error is returned.
	if _, _, err := openListeners(func() error { return errors.New("managed schema invalid") }, listen, ":9113", ":9114"); err == nil {
		t.Fatal("validation failure hidden")
	}
	if listened != 0 {
		t.Fatalf("listener bound despite validation failure: %d", listened)
	}
	// Validator passes: both listeners are bound in order and the second failure
	// closes the first.
	listened = 0
	closed := 0
	fake := &countingListener{onClose: func() { closed++ }}
	if _, _, err := openListeners(func() error { return nil }, func(_, _ string) (net.Listener, error) {
		listened++
		if listened == 2 {
			return nil, errors.New("second bind fails")
		}
		return fake, nil
	}, ":9113", ":9114"); err == nil {
		t.Fatal("second bind failure hidden")
	}
	if listened != 2 || closed != 1 {
		t.Fatalf("listened=%d closed=%d want 2/1", listened, closed)
	}
}

type countingListener struct{ onClose func() }

func (l *countingListener) Accept() (net.Conn, error) { return nil, errors.New("unused") }
func (l *countingListener) Close() error              { l.onClose(); return nil }
func (l *countingListener) Addr() net.Addr            { return &net.TCPAddr{} }

func TestBoundedDSN(t *testing.T) {
	dsn, err := boundedDSN("root:root@tcp(127.0.0.1:1)/market?timeout=30s&readTimeout=30s&writeTimeout=30s")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Timeout != 2*time.Second || cfg.ReadTimeout != 2*time.Second || cfg.WriteTimeout != 2*time.Second {
		t.Fatal("DSN timeouts not bounded")
	}
	if _, err := boundedDSN("malformed"); err == nil {
		t.Fatal("invalid DSN accepted")
	}
}

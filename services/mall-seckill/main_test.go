package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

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

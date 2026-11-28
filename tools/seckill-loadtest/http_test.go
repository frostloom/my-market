package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestBurstUsesPreloadedHTTP1ConnectionsAndCountsWire(t *testing.T) {
	const n = 12
	all := make(chan struct{})
	var got atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.Write([]byte("ok"))
			return
		}
		if r.Header.Get("Authorization") == "" {
			t.Error("missing actual bearer")
			w.WriteHeader(401)
			return
		}
		if got.Add(1) == n {
			close(all)
		}
		select {
		case <-all:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(409)
		fmt.Fprint(w, `{"code":"MALL_40002"}`)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pre, e := preload(ctx, srv.URL, n+2)
	if e != nil {
		t.Fatal(e)
	}
	if len(pre) != n+2 {
		t.Fatal(len(pre))
	}
	b := make([]Buyer, n)
	for i := range b {
		b[i] = Buyer{Tenant: uint64(i + 1), Token: fmt.Sprint(i)}
	}
	out, metrics, _, _ := burstMeasured(ctx, srv.URL, 7, b, n, pre)
	peak, wire := metrics.HTTPCallPeak, metrics.WireAttemptPeak
	if metrics.LogicalHTTPCalls != n || metrics.ConfiguredWorkers != n || metrics.ScheduledLogicalRequests != n || metrics.PreloadedHandOffs != n || metrics.UnusedPreloaded != 2 || metrics.Transport.Assignments != n || metrics.Transport.WriteAttempts != n || metrics.RequestsRetried != 0 {
		t.Fatalf("separated metrics=%+v", metrics)
	}
	if peak != n || wire != n || len(out) != n {
		t.Fatalf("peak=%d wire=%d results=%d", peak, wire, len(out))
	}
	for _, o := range out {
		if o.Status != 409 || o.Code != "MALL_40002" || o.NetworkError != "" || o.Tenant == 0 {
			t.Fatal(o)
		}
	}
}
func TestWarmAuthNeverBypassesSessionFailure(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }))
	defer s.Close()
	counts, err := warmAuthMeasured(context.Background(), s.URL, []Buyer{{Token: "invalid"}})
	if counts["401"] != 1 || err == nil {
		t.Fatalf("auth preparation omitted failure: %v %v", counts, err)
	}
	if warmAuth(context.Background(), s.URL, []Buyer{{Token: "invalid"}}) == nil {
		t.Fatal("invalid auth passed warmup")
	}
}
func TestBurstCountsNetworkFailure(t *testing.T) {
	ctx, c := context.WithTimeout(context.Background(), time.Second)
	defer c()
	out, _, _, _, _ := burst(ctx, "http://127.0.0.1:1", 7, []Buyer{{Token: "test"}}, 1, nil)
	if len(out) != 1 || out[0].NetworkError == "" {
		t.Fatal(out)
	}
}

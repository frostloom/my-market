package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWarmAuthMeasuredWrapperUsesDefaultTwenty(t *testing.T) {
	var active, peak atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		updatePeak(&peak, active.Add(1))
		defer active.Add(-1)
		time.Sleep(5 * time.Millisecond)
	}))
	defer srv.Close()
	buyers := make([]Buyer, 100)
	counts, err := warmAuthMeasured(context.Background(), srv.URL, buyers)
	if err != nil || counts["200"] != 100 || peak.Load() > 20 || peak.Load() < 1 {
		t.Fatalf("counts=%v peak=%d err=%v", counts, peak.Load(), err)
	}
}
func TestBurstStartHookUsesBarrierReleaseEpoch(t *testing.T) {
	var epoch time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(409)
		fmt.Fprint(w, `{"code":"MALL_40002"}`)
	}))
	defer srv.Close()
	before := time.Now()
	out, _, _, _ := burstMeasuredWithStart(context.Background(), srv.URL, 1, []Buyer{{Token: "actual"}}, 1, nil, func(at time.Time) { epoch = at })
	if epoch.Before(before) || epoch.IsZero() || out[0].StartMS < 0 {
		t.Fatal("hook not actual burst release")
	}
}

func TestAuthWarmupConfiguredPeakAndCompleteCounts(t *testing.T) {
	const concurrency = 3
	var active, peak atomic.Int64
	var mu sync.Mutex
	seen := map[string]int{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/categories" {
			t.Error("warmup bypassed BFF")
		}
		n := active.Add(1)
		updatePeak(&peak, n)
		defer active.Add(-1)
		mu.Lock()
		seen[r.Header.Get("Authorization")]++
		mu.Unlock()
		time.Sleep(2 * time.Millisecond)
		switch r.Header.Get("Authorization") {
		case "Bearer 0":
			w.WriteHeader(401)
		case "Bearer 1":
			w.WriteHeader(500)
		default:
			w.WriteHeader(200)
		}
	}))
	defer s.Close()
	b := make([]Buyer, 25)
	for i := range b {
		b[i].Token = fmt.Sprint(i)
	}
	result, err := warmAuthConfigured(context.Background(), s.URL, b, concurrency)
	if err == nil || peak.Load() > concurrency || peak.Load() != concurrency || result.Attempts != len(b) || result.NotStarted != 0 || result.Counts["401"] != 1 || result.Counts["500"] != 1 || result.Counts["200"] != 23 || result.EarliestSuccessfulRequestStart.IsZero() {
		t.Fatalf("result=%+v err=%v peak=%d", result, err, peak.Load())
	}
	for _, n := range seen {
		if n != 1 {
			t.Fatal("token attempted more than once")
		}
	}
	if len(seen) != len(b) {
		t.Fatal("token skipped")
	}
	tr := newAuthWarmupTransport(concurrency)
	if tr.MaxConnsPerHost != concurrency || tr.MaxIdleConns != concurrency || tr.MaxIdleConnsPerHost != concurrency {
		t.Fatal("transport mismatch")
	}
}
func TestAuthWarmupValidationAndCancelledScheduling(t *testing.T) {
	for _, n := range []int{-1, 0, 201} {
		if _, err := warmAuthConfigured(context.Background(), ":invalid", nil, n); err == nil {
			t.Fatal("invalid concurrency accepted")
		}
	}
	for _, n := range []int{1, 20, 200} {
		if err := validateAuthWarmupConcurrency(n); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r, err := warmAuthConfigured(ctx, "http://127.0.0.1:1", make([]Buyer, 100), 2)
	if err == nil || r.Attempts != 0 || r.NotStarted != 100 || r.Counts["not_started"] != 100 {
		t.Fatalf("result=%+v err=%v", r, err)
	}
}
func TestAuthWarmupCancellationStopsWorkers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-entered:
		default:
			close(entered)
		}
		<-r.Context().Done()
	}))
	defer s.Close()
	done := make(chan AuthWarmupResult, 1)
	go func() {
		r, err := warmAuthConfigured(ctx, s.URL, make([]Buyer, 100), 1)
		if err == nil {
			t.Error("cancellation ignored")
		}
		done <- r
	}()
	<-entered
	cancel()
	select {
	case r := <-done:
		if r.Attempts != 1 || r.NotStarted != 99 || r.Counts["network_error"] != 1 {
			t.Fatalf("cancelled=%+v", r)
		}
	case <-time.After(time.Second):
		t.Fatal("worker leaked")
	}
}

type warmupRoundTripper func(*http.Request) (*http.Response, error)

func (f warmupRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type failingWarmupBody struct {
	closed   bool
	closeErr error
}

func (*failingWarmupBody) Read([]byte) (int, error) { return 0, errors.New("read SECRET") }
func (b *failingWarmupBody) Close() error           { b.closed = true; return b.closeErr }
func TestAuthWarmupReadCloseAndNetworkErrors(t *testing.T) {
	for _, mode := range []string{"read", "close", "network"} {
		t.Run(mode, func(t *testing.T) {
			body := &failingWarmupBody{}
			hc := &http.Client{Transport: warmupRoundTripper(func(*http.Request) (*http.Response, error) {
				if mode == "network" {
					return nil, errors.New("SECRET network")
				}
				var reader io.ReadCloser = body
				if mode == "close" {
					reader = &warmupCloseBody{Reader: strings.NewReader("ok")}
				}
				return &http.Response{StatusCode: 200, Body: reader, Header: make(http.Header)}, nil
			})}
			r, err := measureAuthWarmup(context.Background(), hc, "http://example.invalid", []Buyer{{Token: "SECRET"}}, 1)
			if err == nil || strings.Contains(err.Error(), "SECRET") || r.Attempts != 1 || r.Errors != 1 || !r.EarliestSuccessfulRequestStart.IsZero() {
				t.Fatalf("result=%+v err=%v", r, err)
			}
			if mode != "network" && r.Counts["200"] != 1 {
				t.Fatal("HTTP status lost on body error")
			}
			if mode == "read" && !body.closed {
				t.Fatal("body left open")
			}
		})
	}
}

type warmupCloseBody struct{ io.Reader }

func (*warmupCloseBody) Close() error { return errors.New("close SECRET") }

func TestPreloadCancellationInterruptsRead(t *testing.T) {
	entered := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(entered); <-r.Context().Done() }))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := preload(ctx, srv.URL, 1); done <- err }()
	<-entered
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled preload passed")
		}
	case <-time.After(100 * time.Millisecond):
		t.Error("preload ignored cancellation while reading")
		srv.CloseClientConnections()
		<-done
	}
}

func TestBurstDrainFailureCannotPassDecodedSuccess(t *testing.T) {
	hc := &http.Client{Transport: warmupRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 202, Header: make(http.Header), Body: &burstDrainFailBody{}}, nil
	})}
	out := measureRequest(context.Background(), hc, "http://example.invalid/buy", Buyer{Token: "test"}, 0, time.Now(), &wireGauge{})
	if out.NetworkError == "" {
		t.Fatalf("drain failure ignored: %+v", out)
	}
}

type burstDrainFailBody struct{ sent bool }

func (b *burstDrainFailBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, `{"voucher":"test"}`), nil
	}
	return 0, io.ErrUnexpectedEOF
}
func (*burstDrainFailBody) Close() error { return nil }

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
func TestBurstImmediateResponsesConsumeOnePreloadedConnectionPerBuyer(t *testing.T) {
	const n = 24
	type connectionKey struct{}
	var mu sync.Mutex
	buys := map[net.Conn]int{}
	auth := map[string]int{}
	closed := make(chan struct{})
	var closes atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			fmt.Fprint(w, "ok")
			return
		}
		conn := r.Context().Value(connectionKey{}).(net.Conn)
		mu.Lock()
		buys[conn]++
		auth[r.Header.Get("Authorization")]++
		mu.Unlock()
		// Respond immediately: no hold-all-arrivals barrier or artificial delay.
		w.WriteHeader(409)
		fmt.Fprint(w, `{"code":"MALL_40002"}`)
	}))
	srv.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		return context.WithValue(ctx, connectionKey{}, conn)
	}
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed && closes.Add(1) == n {
			close(closed)
		}
	}
	srv.Start()
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pre, err := preload(ctx, srv.URL, n)
	if err != nil {
		t.Fatal(err)
	}
	buyers := make([]Buyer, n)
	for i := range buyers {
		buyers[i] = Buyer{Tenant: uint64(i + 1), Token: fmt.Sprint(i)}
	}
	// Fewer workers than buyers reliably exposes reuse after fast completions.
	out, m, _, _ := burstMeasured(ctx, srv.URL, 7, buyers, 2, pre)
	if m.PreloadedHandOffs != n || m.DialRequests != n || m.NewConnections != 0 || m.UnusedPreloaded != 0 || m.RequestsRetried != 0 || m.Transport.ReusedAssignments != 0 || m.Transport.Assignments != n || m.Transport.WriteAttempts != n || m.LogicalHTTPCalls != n || len(pre) != 0 {
		t.Fatalf("one-shot connection accounting=%+v remaining=%d", m, len(pre))
	}
	if m.WireAttemptPeak > 2 || m.HTTPCallPeak > 2 {
		t.Fatal("connection count must not fabricate overlapping calls", m)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(buys) != n || len(auth) != n {
		t.Fatalf("distinct connections=%d bearer identities=%d want=%d", len(buys), len(auth), n)
	}
	for conn, count := range buys {
		if count != 1 {
			t.Fatalf("connection %v handled %d buys", conn.RemoteAddr(), count)
		}
	}
	for _, o := range out {
		if !o.Started || o.Status != 409 || o.NetworkError != "" || auth["Bearer "+buyers[o.Buyer].Token] != 1 {
			t.Fatal(o)
		}
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("consumed preloaded sockets not closed", closes.Load())
	}
}

func TestPreparedHTTPCallDoesNotStartTransportOrWire(t *testing.T) {
	gauge := &wireGauge{}
	var calls, peak, invoked atomic.Int64
	hc := &http.Client{Transport: warmupRoundTripper(func(req *http.Request) (*http.Response, error) {
		invoked.Add(1)
		if req.Header.Get("Authorization") != "Bearer prepared" || req.Method != "POST" {
			t.Error("prepared request lost auth/method")
		}
		if calls.Load() != 1 {
			t.Error("HTTP call not measured around Do")
		}
		return &http.Response{StatusCode: 409, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":"MALL_40002"}`))}, nil
	})}
	p := prepareHTTPCall(context.Background(), "http://example.invalid/buy", Buyer{Tenant: 7, Token: "prepared"}, 3, gauge)
	if p.request == nil || p.metrics == nil || p.outcome.Started || invoked.Load() != 0 || gauge.peak.Load() != 0 {
		t.Fatal("preparation started measured work", p.outcome)
	}
	epoch := time.Now()
	o := measurePreparedHTTPCall(hc, p, epoch, &calls, &peak)
	if !o.Started || o.Buyer != 3 || o.Tenant != 7 || o.StartMS < 0 || o.NetworkError != "" || invoked.Load() != 1 || calls.Load() != 0 || peak.Load() != 1 || gauge.peak.Load() != 0 {
		t.Fatal("prepared call accounting", o)
	}
}

func TestBurstPreparationFailureAndCancellationDoNotStartAndClosePreload(t *testing.T) {
	for _, mode := range []string{"invalid_url", "cancel_at_release"} {
		t.Run(mode, func(t *testing.T) {
			const n = 3
			var posts, closes atomic.Int64
			closed := make(chan struct{})
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					posts.Add(1)
				}
				fmt.Fprint(w, "ok")
			}))
			srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateClosed && closes.Add(1) == n {
					close(closed)
				}
			}
			srv.Start()
			defer srv.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			pre, err := preload(ctx, srv.URL, n)
			if err != nil {
				t.Fatal(err)
			}
			base := srv.URL
			var onStart func(time.Time)
			if mode == "invalid_url" {
				base = "http://%"
			} else {
				onStart = func(time.Time) { cancel() }
			}
			out, m, _, spread := burstMeasuredWithStart(ctx, base, 7, make([]Buyer, n), n, pre, onStart)
			if m.LogicalHTTPCalls != 0 || m.HTTPCallPeak != 0 || m.WireAttemptPeak != 0 || m.DialRequests != 0 || m.PreloadedHandOffs != 0 || m.UnusedPreloaded != n || m.Transport.Assignments != 0 || posts.Load() != 0 || spread != 0 || len(pre) != 0 {
				t.Fatal("failed/cancelled preparation fabricated transport", m)
			}
			for _, o := range out {
				if o.Started || o.NetworkError == "" || o.LatencyMS != 0 {
					t.Fatal("failed preparation outcome", o)
				}
			}
			select {
			case <-closed:
			case <-time.After(time.Second):
				t.Fatal("unused sockets leaked", closes.Load())
			}
		})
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

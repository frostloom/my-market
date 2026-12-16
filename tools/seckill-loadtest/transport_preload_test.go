package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTransportPrewarmImmediateSameHealthBuyConnection(t *testing.T) {
	const n = 16
	type connKey struct{}
	var mu sync.Mutex
	health := map[net.Conn]int{}
	buys := map[net.Conn]int{}
	bearer := map[string]int{}
	var posts atomic.Int64
	closed := make(chan struct{})
	var closes atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn := r.Context().Value(connKey{}).(net.Conn)
		mu.Lock()
		if r.URL.Path == "/healthz" {
			health[conn]++
			mu.Unlock()
			fmt.Fprint(w, "ok")
			return
		}
		buys[conn]++
		bearer[r.Header.Get("Authorization")]++
		mu.Unlock()
		posts.Add(1)
		// Immediate response deliberately provides no wait-all-arrivals hold.
		w.WriteHeader(409)
		fmt.Fprint(w, `{"code":"MALL_40002"}`)
	}))
	srv.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, connKey{}, c) }
	srv.Config.ConnState = func(c net.Conn, state http.ConnState) {
		if state == http.StateClosed && closes.Add(1) == n {
			close(closed)
		}
	}
	srv.Start()
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p, err := prepareTransportPool(ctx, srv.URL, n)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	prep := p.snapshot()
	if prep.ConfiguredClients != n || prep.ReadyClients != n || prep.HealthAttempts != n || prep.HealthErrors != 0 || prep.PreparationDials != n || prep.PreparationConnections != n || prep.BurstDials != 0 || prep.BurstConnections != 0 || posts.Load() != 0 {
		t.Fatal(prep)
	}
	for _, c := range p.clients {
		tr := c.transport
		if tr.MaxConnsPerHost != 1 || tr.MaxIdleConnsPerHost != 1 || tr.DisableKeepAlives || !tr.DisableCompression || tr.ForceAttemptHTTP2 || tr.IdleConnTimeout != 0 || c.client.Timeout != 30*time.Second {
			t.Fatal("unexpected transport configuration")
		}
	}
	buyers := make([]Buyer, n)
	for i := range buyers {
		buyers[i] = Buyer{Tenant: uint64(i + 1), Token: fmt.Sprint(i)}
	}
	var epoch time.Time
	out, m, _, _ := burstTransportWarm(ctx, srv.URL, 7, buyers, 2, p, func(at time.Time) { epoch = at })
	if epoch.IsZero() || m.DialRequests != 0 || m.NewConnections != 0 || m.PreloadedHandOffs != 0 || m.RequestsRetried != 0 || m.Transport.ReusedAssignments != n || m.Transport.Assignments != n || m.Transport.WriteAttempts != n || m.TransportPrewarm == nil || m.TransportPrewarm.PreparationDials != n || m.TransportPrewarm.ReadyClients != n {
		t.Fatal(m)
	}
	if m.HTTPCallPeak > 2 || m.WireAttemptPeak > 2 {
		t.Fatal("prewarm fabricated simultaneous requests", m)
	}
	mu.Lock()
	if len(health) != n || len(buys) != n || len(bearer) != n {
		t.Fatal(len(health), len(buys), len(bearer))
	}
	for c, n := range buys {
		if n != 1 || health[c] != 1 {
			t.Fatal("health/buy socket identity changed")
		}
	}
	mu.Unlock()
	for _, o := range out {
		if !o.Started || o.Status != 409 || o.NetworkError != "" || len(o.Transport.Attempts) != 1 || o.Transport.Attempts[0].ConnectionRequested != true || o.StartMS < 0 {
			t.Fatal(o)
		}
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("clients were not closed", closes.Load())
	}
}

func TestTransportPrewarmFailureCancellationClosesEveryCreatedSocket(t *testing.T) {
	for _, mode := range []string{"status", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			const n = 8
			var mu sync.Mutex
			sockets := map[net.Conn]bool{}
			var posts atomic.Int64
			entered := make(chan struct{})
			var once sync.Once
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					posts.Add(1)
				}
				if mode == "status" {
					w.WriteHeader(503)
					fmt.Fprint(w, "unavailable")
					return
				}
				once.Do(func() { close(entered) })
				<-r.Context().Done()
			}))
			srv.Config.ConnState = func(c net.Conn, s http.ConnState) {
				mu.Lock()
				defer mu.Unlock()
				if s == http.StateNew {
					sockets[c] = true
				}
				if s == http.StateClosed {
					delete(sockets, c)
				}
			}
			srv.Start()
			defer srv.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "cancel" {
				go func() { <-entered; cancel() }()
			}
			p, err := prepareTransportPool(ctx, srv.URL, n)
			if err == nil || p == nil {
				t.Fatal("failed preparation passed")
			}
			p.close()
			s := p.snapshot()
			if s.ReadyClients == n || s.BurstDials != 0 || posts.Load() != 0 || s.HealthAttempts+s.NotStarted != n || s.ReadyClients+s.HealthErrors != s.HealthAttempts {
				t.Fatal(s)
			}
			deadline := time.Now().Add(time.Second)
			for {
				mu.Lock()
				left := len(sockets)
				mu.Unlock()
				if left == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("created/failed client socket leaked", left)
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
}

func TestTransportPrewarmCancelledBeforePreparationHasNoTransport(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p, err := prepareTransportPool(ctx, "http://127.0.0.1:1", 4)
	if err == nil || p == nil {
		t.Fatal("pre-cancelled preparation passed")
	}
	s := p.snapshot()
	if s.CreatedClients != 0 || s.HealthAttempts != 0 || s.NotStarted != 4 || s.PreparationDials != 0 || s.BurstDials != 0 {
		t.Fatal(s)
	}
}

func TestTransportPrewarmCancelledBarrierDoesNotCountHealthAsBuys(t *testing.T) {
	var posts atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			posts.Add(1)
		}
		fmt.Fprint(w, "ok")
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p, err := prepareTransportPool(ctx, srv.URL, 3)
	if err != nil {
		t.Fatal(err)
	}
	out, m, _, spread := burstTransportWarm(ctx, srv.URL, 7, make([]Buyer, 3), 3, p, func(time.Time) { cancel() })
	if m.LogicalHTTPCalls != 0 || m.HTTPCallPeak != 0 || m.WireAttemptPeak != 0 || m.Transport.Assignments != 0 || m.DialRequests != 0 || posts.Load() != 0 || spread != 0 {
		t.Fatal(m)
	}
	for _, o := range out {
		if o.Started || o.NetworkError == "" || o.LatencyMS != 0 {
			t.Fatal(o)
		}
	}
}

func TestTransportPrewarmRecordsActualBurstRedial(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			fmt.Fprint(w, "ok")
			return
		}
		w.WriteHeader(409)
		fmt.Fprint(w, `{"code":"MALL_40002"}`)
	}))
	defer srv.Close()
	p, err := prepareTransportPool(context.Background(), srv.URL, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	// Simulate idle expiry/removal. A new POST-phase socket must be recorded,
	// never reported as a prewarmed transport with zero burst dialing.
	p.clients[0].transport.CloseIdleConnections()
	out, m, _, _ := burstTransportWarm(context.Background(), srv.URL, 7, []Buyer{{Token: "one"}}, 1, p, nil)
	if out[0].Status != 409 || out[0].NetworkError != "" || m.DialRequests != 1 || m.NewConnections != 1 || m.Transport.ReusedAssignments != 0 || m.TransportPrewarm.PreparationDials != 1 || m.TransportPrewarm.BurstDials != 1 || m.TransportPrewarm.BurstConnections != 1 {
		t.Fatal(out, m)
	}
}

func TestTransportPrewarmRejectsNonpersistentHealthAndRedirect(t *testing.T) {
	for _, mode := range []string{"close", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if mode == "redirect" {
					http.Redirect(w, r, "/other", http.StatusFound)
					return
				}
				w.Header().Set("Connection", "close")
				fmt.Fprint(w, "ok")
			}))
			defer srv.Close()
			p, err := prepareTransportPool(context.Background(), srv.URL, 1)
			if err == nil || p == nil || p.snapshot().ReadyClients != 0 || calls.Load() != 1 {
				t.Fatal("nonpersistent/redirected health passed", err, calls.Load())
			}
		})
	}
}

func TestTransportPrewarmCLIRejectsWithoutPreloadBeforeResources(t *testing.T) {
	if os.Getenv("R4_TRANSPORT_CLI_TEST") == "1" {
		flag.CommandLine = flag.NewFlagSet("transport-test", flag.ExitOnError)
		os.Args = []string{"transport-test", "-transport-prewarm=true", "-preload=false"}
		os.Exit(run())
	}
	if validateTransportPrewarm(false, false) != nil || validateTransportPrewarm(true, true) != nil || validateTransportPrewarm(true, false) == nil {
		t.Fatal("option relationship")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestTransportPrewarmCLIRejectsWithoutPreloadBeforeResources$")
	cmd.Env = append(os.Environ(), "R4_TRANSPORT_CLI_TEST=1")
	out, err := cmd.CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 2 || !strings.Contains(string(out), "transport prewarm requires -preload=true") {
		t.Fatalf("output=%s exit=%v", out, err)
	}
	var decoded transportWarmStats
	if err := json.Unmarshal([]byte(`{"ready_clients":0,"health_errors":1}`), &decoded); err != nil || decoded.ReadyClients != 0 || decoded.HealthErrors != 1 {
		t.Fatal("failed counters lost")
	}
}

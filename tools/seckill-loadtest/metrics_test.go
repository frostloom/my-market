package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"sync/atomic"
	"testing"
	"time"
)

func TestAttemptLifecycleSeparatesReassignmentAndWrites(t *testing.T) {
	gauge := &wireGauge{}
	m := newRequestMetrics(gauge)
	tr := m.trace()
	tr.GetConn("host")
	tr.GotConn(httptrace.GotConnInfo{Reused: true})
	tr.WroteRequest(httptrace.WroteRequestInfo{})
	if gauge.current.Load() != 1 {
		t.Fatal("first wire attempt not active")
	}
	tr.GetConn("host") // retire failed attempt before its replacement
	if gauge.current.Load() != 0 {
		t.Fatal("retry double-counted old wire")
	}
	tr.GotConn(httptrace.GotConnInfo{})
	tr.WroteRequest(httptrace.WroteRequestInfo{})
	tr.GotFirstResponseByte()
	m.finish()
	s := m.snapshot()
	if s.ConnectionRequests != 2 || s.RetryConnectionRequests != 1 || s.Assignments != 2 || s.ReusedAssignments != 1 || s.WriteAttempts != 2 || s.SuccessfulWrites != 2 || s.Reassignments != 1 || s.AdditionalWriteAttempts != 1 || len(s.Attempts) != 2 || gauge.current.Load() != 0 || gauge.peak.Load() != 1 {
		t.Fatalf("%+v peak=%d", s, gauge.peak.Load())
	}
}

type failNextWriteConn struct {
	net.Conn
	fail atomic.Bool
}

func (c *failNextWriteConn) Write(p []byte) (int, error) {
	if c.fail.Swap(false) {
		return 0, io.ErrUnexpectedEOF
	}
	return c.Conn.Write(p)
}
func TestHTTPTransportRetryCountersPerLogicalRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			fmt.Fprint(w, "ok")
			return
		}
		w.WriteHeader(409)
		fmt.Fprint(w, `{"code":"MALL_40002"}`)
	}))
	defer srv.Close()
	var first *failNextWriteConn
	var dials atomic.Int64
	tr := &http.Transport{DialContext: func(ctx context.Context, n, a string) (net.Conn, error) {
		c, e := (&net.Dialer{}).DialContext(ctx, n, a)
		if e != nil {
			return nil, e
		}
		dials.Add(1)
		v := &failNextWriteConn{Conn: c}
		if first == nil {
			first = v
		}
		return v, nil
	}}
	defer tr.CloseIdleConnections()
	hc := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	r, e := hc.Get(srv.URL + "/healthz")
	if e != nil {
		t.Fatal(e)
	}
	io.Copy(io.Discard, r.Body)
	r.Body.Close()
	first.fail.Store(true)
	out := measureRequest(context.Background(), hc, srv.URL+"/buy", Buyer{Tenant: 1, Token: "test"}, 0, time.Now(), &wireGauge{})
	// Transport may report a successful buffered WroteRequest even when the
	// connection fails later. Count observed assignments/write attempts, not
	// inferred socket writes or delivery ACKs; synthetic hook tests pin errors.
	s := out.Transport
	if out.Status != 409 || out.NetworkError != "" || dials.Load() != 2 || s.Assignments != 2 || s.RetryConnectionRequests != 1 || s.ReusedAssignments != 1 || s.Reassignments != 1 || s.WriteAttempts != 2 || s.AdditionalWriteAttempts != 1 || s.SuccessfulWrites+s.WriteErrors != 2 {
		t.Fatalf("out=%+v trace=%+v dials=%d", out, s, dials.Load())
	}
}
func TestAttemptLifecycleCountsWriteErrorAndLateCallback(t *testing.T) {
	g := &wireGauge{}
	m := newRequestMetrics(g)
	tr := m.trace()
	tr.GetConn("host")
	tr.GotConn(httptrace.GotConnInfo{})
	tr.WroteRequest(httptrace.WroteRequestInfo{Err: io.ErrUnexpectedEOF})
	tr.GetConn("host")
	tr.GotConn(httptrace.GotConnInfo{})
	tr.GotFirstResponseByte()
	tr.WroteRequest(httptrace.WroteRequestInfo{})
	m.finish()
	s := m.snapshot()
	if s.WriteErrors != 1 || s.SuccessfulWrites != 1 || s.RetryConnectionRequests != 1 || g.current.Load() != 0 || g.peak.Load() != 0 {
		t.Fatalf("late write invented inflight: %+v peak=%d", s, g.peak.Load())
	}
}

func TestStartSpreadIgnoresUnstartedOutcomes(t *testing.T) {
	if v := startSpread([]Outcome{{StartMS: 0, Started: false}, {StartMS: 8, Started: true}, {StartMS: 11, Started: true}}); v != 3 {
		t.Fatal(v)
	}
	if v := startSpread([]Outcome{{Started: false}, {Started: true, StartMS: 0}}); v != 0 {
		t.Fatal(v)
	}
	if v := startSpread(nil); v != 0 {
		t.Fatal(v)
	}
}
func TestBurstCancelledHasZeroStartedSpreadAndAttempts(t *testing.T) {
	ctx, c := context.WithCancel(context.Background())
	c()
	out, m, _, spread := burstMeasured(ctx, "http://127.0.0.1:1", 1, []Buyer{{Tenant: 1}, {Tenant: 2}}, 2, nil)
	if spread != 0 || m.LogicalHTTPCalls != 0 || m.StartedWorkers != 0 || m.HTTPCallPeak != 0 || m.Transport.WriteAttempts != 0 {
		t.Fatalf("cancelled=%+v spread=%f", m, spread)
	}
	for _, o := range out {
		if o.Started || o.NetworkError == "" {
			t.Fatal(o)
		}
	}
}

func TestMetricsDoNotRelaxStrictConcurrencyGate(t *testing.T) {
	out := make([]Outcome, 10000)
	for i := range out {
		out[i] = Outcome{Status: 409, Code: "MALL_40002"}
		if i < 100 {
			out[i].Status = 202
			out[i].Code = ""
		}
	}
	r := summarize(out, 10000, 10000, 9978, time.Second, 30.598)
	if r.HTTPPass {
		t.Fatal("strict measured gate relaxed")
	}
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTraceOffsetsTrackRetriesAndCallbackReordering(t *testing.T) {
	base := time.Unix(100, 0)
	now := base
	g := &wireGauge{}
	m := newRequestMetrics(g)
	m.now = func() time.Time { return now }
	m.startCall(base)
	tr := m.trace()
	at := func(ms time.Duration, fn func()) { now = base.Add(ms * time.Millisecond); fn() }
	at(1, func() { tr.GetConn("host") })
	at(2, func() { tr.GotConn(httptrace.GotConnInfo{}) })
	at(3, func() { tr.GotConn(httptrace.GotConnInfo{Reused: true}) })
	at(4, func() { tr.WroteRequest(httptrace.WroteRequestInfo{Err: io.ErrUnexpectedEOF}) })
	at(5, func() { tr.GetConn("host") })
	at(6, func() { tr.GotConn(httptrace.GotConnInfo{}) })
	at(7, func() { tr.GotFirstResponseByte() })
	at(8, func() { tr.WroteRequest(httptrace.WroteRequestInfo{}) })
	at(9, func() { tr.WroteRequest(httptrace.WroteRequestInfo{}) })
	m.finish()
	s := m.snapshot()
	if len(s.Attempts) != 2 || s.RetryConnectionRequests != 1 || s.Assignments != 3 || s.WriteErrors != 1 || s.SuccessfulWrites != 2 || g.current.Load() != 0 || g.peak.Load() != 0 {
		t.Fatalf("trace timing changed lifecycle accounting: %+v", s)
	}
	first, retry := s.Attempts[0], s.Attempts[1]
	checkTraceOffset(t, first.GetConnMS, 1)
	checkTraceOffset(t, first.GotConnMS, 2) // first assignment, not overwritten
	if first.WroteRequestMS != nil || first.FirstResponseByteMS != nil {
		t.Fatal("failed write or absent first byte fabricated a timestamp", first)
	}
	checkTraceOffset(t, retry.GetConnMS, 5)
	checkTraceOffset(t, retry.GotConnMS, 6)
	checkTraceOffset(t, retry.FirstResponseByteMS, 7)
	checkTraceOffset(t, retry.WroteRequestMS, 8) // first successful write only
	if *retry.FirstResponseByteMS >= *retry.WroteRequestMS {
		t.Fatal("callback reordering was hidden")
	}
}

func TestTraceOffsetsRemainNullWithoutDoOrHooks(t *testing.T) {
	g := &wireGauge{}
	m := newRequestMetrics(g)
	tr := m.trace()
	tr.GetConn("host")
	tr.GotConn(httptrace.GotConnInfo{})
	tr.WroteRequest(httptrace.WroteRequestInfo{})
	tr.GotFirstResponseByte()
	m.finish()
	attempt := m.snapshot().Attempts[0]
	if attempt.GetConnMS != nil || attempt.GotConnMS != nil || attempt.WroteRequestMS != nil || attempt.FirstResponseByteMS != nil {
		t.Fatal("hooks without a Do start fabricated offsets", attempt)
	}
	noHooks := newRequestMetrics(&wireGauge{})
	noHooks.startCall(time.Now())
	if len(noHooks.snapshot().Attempts) != 0 {
		t.Fatal("Do start fabricated an attempt")
	}
	raw, err := json.Marshal(attempt)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"get_conn_ms", "got_conn_ms", "wrote_request_ms", "first_response_byte_ms"} {
		if value, exists := fields[key]; !exists || value != nil {
			t.Fatalf("missing timing must serialize as null: %s=%v", key, value)
		}
	}
}

func TestTraceOffsetsPreserveObservedZeroAndNegativeValues(t *testing.T) {
	base := time.Unix(100, 0)
	now := base
	m := newRequestMetrics(&wireGauge{})
	m.now = func() time.Time { return now }
	m.startCall(base)
	tr := m.trace()
	tr.GetConn("host")
	now = base.Add(-500 * time.Microsecond)
	tr.GotConn(httptrace.GotConnInfo{})
	a := m.snapshot().Attempts[0]
	checkTraceOffset(t, a.GetConnMS, 0)
	checkTraceOffset(t, a.GotConnMS, -.5) // retain clock/reordering evidence, never clamp
}

func TestMeasureHTTPCallStartsTraceOffsetsAtDo(t *testing.T) {
	m := newRequestMetrics(&wireGauge{})
	p := prepareHTTPCall(context.Background(), "http://example.invalid/buy", Buyer{Token: "test"}, 0, m.gauge)
	hc := &http.Client{Transport: warmupRoundTripper(func(req *http.Request) (*http.Response, error) {
		tr := httptrace.ContextClientTrace(req.Context())
		tr.GetConn("example.invalid")
		tr.GotConn(httptrace.GotConnInfo{})
		tr.WroteRequest(httptrace.WroteRequestInfo{})
		tr.GotFirstResponseByte()
		return &http.Response{StatusCode: 409, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":"MALL_40002"}`))}, nil
	})}
	o := measurePreparedHTTPCall(hc, p, time.Now(), nil, nil)
	if o.NetworkError != "" || len(o.Transport.Attempts) != 1 {
		t.Fatal(o)
	}
	a := o.Transport.Attempts[0]
	for _, offset := range []*float64{a.GetConnMS, a.GotConnMS, a.WroteRequestMS, a.FirstResponseByteMS} {
		if offset == nil || *offset < 0 || *offset > o.LatencyMS+.001 {
			t.Fatal("Do wiring missing or inconsistent", a, o.LatencyMS)
		}
	}
}

func checkTraceOffset(t *testing.T, got *float64, want float64) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("offset=%v want=%v", got, want)
	}
}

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

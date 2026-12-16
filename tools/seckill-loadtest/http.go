package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"sync"
	"sync/atomic"
	"time"
)

func fmtStatus(n int) string { return fmt.Sprint(n) }
func warmAuth(ctx context.Context, base string, b []Buyer) error {
	_, err := warmAuthMeasured(ctx, base, b)
	return err
}
func warmAuthMeasured(ctx context.Context, base string, b []Buyer) (map[string]int, error) {
	result, err := warmAuthConfigured(ctx, base, b, defaultAuthWarmupConcurrency)
	return result.Counts, err
}

// Preload actual HTTP/1.1 connections with health requests (not bare sockets,
// which would hit ReadHeaderTimeout). Hand all owned sockets to one transport.
func preload(ctx context.Context, base string, n int) (chan net.Conn, error) {
	u, e := url.Parse(base)
	if e != nil || u.Scheme != "http" {
		return nil, fmt.Errorf("preload requires http base")
	}
	conns := make(chan net.Conn, n)
	jobs := make(chan int)
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := net.Dialer{Timeout: 5 * time.Second}
			for range jobs {
				if ctx.Err() != nil {
					errs <- fmt.Errorf("preload cancelled")
					continue
				}
				c, e := d.DialContext(ctx, "tcp", u.Host)
				if e == nil {
					// Interrupt raw socket reads as well as DialContext on cancel;
					// wait for the callback before handing a socket to the burst.
					cancelled := make(chan struct{})
					stopClose := context.AfterFunc(ctx, func() { _ = c.Close(); close(cancelled) })
					e = c.SetDeadline(time.Now().Add(10 * time.Second))
					if e == nil {
						_, e = fmt.Fprintf(c, "GET /healthz HTTP/1.1\r\nHost: %s\r\n\r\n", u.Host)
					}
					if e == nil {
						var res *http.Response
						res, e = http.ReadResponse(bufio.NewReader(c), nil)
						if e == nil {
							_, e = io.Copy(io.Discard, res.Body)
							closeErr := res.Body.Close()
							if e == nil {
								e = closeErr
							}
							if res.StatusCode != 200 {
								e = fmt.Errorf("preload status %d", res.StatusCode)
							}
						}
					}
					if !stopClose() {
						<-cancelled
					}
					if e == nil {
						e = ctx.Err()
					}
					if e == nil {
						e = c.SetDeadline(time.Time{})
					}
				}
				if e != nil {
					if c != nil {
						c.Close()
					}
					errs <- e
				} else {
					conns <- c
				}
			}
		}()
	}
scheduling:
	for i := 0; i < n; i++ {
		if ctx.Err() != nil {
			break
		}
		select {
		case jobs <- i:
		case <-ctx.Done():
			break scheduling
		}
	}
	close(jobs)
	wg.Wait()
	close(errs)
	if len(errs) > 0 {
		for len(conns) > 0 {
			(<-conns).Close()
		}
		return nil, fmt.Errorf("TCP preload failed")
	}
	if ctx.Err() != nil || len(conns) != n {
		for len(conns) > 0 {
			(<-conns).Close()
		}
		return nil, fmt.Errorf("TCP preload cancelled or incomplete")
	}
	return conns, nil
}
func measureRequest(ctx context.Context, hc *http.Client, url string, b Buyer, i int, epoch time.Time, g *wireGauge) Outcome {
	return measureHTTPCall(ctx, hc, url, b, i, epoch, g, nil, nil)
}
func measureHTTPCall(ctx context.Context, hc *http.Client, url string, b Buyer, i int, epoch time.Time, g *wireGauge, calls, peak *atomic.Int64) Outcome {
	return measurePreparedHTTPCall(hc, prepareHTTPCall(ctx, url, b, i, g), epoch, calls, peak)
}

// Prepare allocation, trace wiring and headers before the burst release. Nothing
// here starts a transport attempt or increments an in-flight/wire measurement.
type preparedHTTPCall struct {
	request *http.Request
	metrics *requestMetrics
	outcome Outcome
}

func prepareHTTPCall(ctx context.Context, url string, b Buyer, i int, g *wireGauge) preparedHTTPCall {
	p := preparedHTTPCall{metrics: newRequestMetrics(g), outcome: Outcome{Buyer: i, Tenant: b.Tenant}}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, p.metrics.trace()), "POST", url, nil)
	if err != nil {
		p.outcome.NetworkError = "HTTP request construction failed"
		return p
	}
	req.Header.Set("Authorization", "Bearer "+b.Token)
	p.request = req
	return p
}

func measurePreparedHTTPCall(hc *http.Client, p preparedHTTPCall, epoch time.Time, calls, peak *atomic.Int64) Outcome {
	o, m := p.outcome, p.metrics
	if p.request == nil {
		return o
	}
	now := time.Now()
	o.Started = true
	o.StartMS = float64(now.Sub(epoch).Microseconds()) / 1000
	m.startCall(now)
	if calls != nil {
		updatePeak(peak, calls.Add(1))
	}
	res, err := hc.Do(p.request)
	if calls != nil {
		calls.Add(-1)
	}
	m.finish()
	if err != nil {
		o.NetworkError = "HTTP transport failed"
	} else {
		o.Status = res.StatusCode
		var v struct{ Code, Voucher string }
		err = json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&v)
		_, drainErr := io.Copy(io.Discard, res.Body)
		closeErr := res.Body.Close()
		o.Code = v.Code
		o.Voucher = v.Voucher
		switch {
		case err != nil:
			o.NetworkError = "response decode failed"
		case drainErr != nil:
			o.NetworkError = "response drain failed"
		case closeErr != nil:
			o.NetworkError = "response close failed"
		}
	}
	o.LatencyMS = float64(time.Since(now).Microseconds()) / 1000
	o.Transport = m.snapshot()
	return o
}

type BurstMetrics struct {
	ScheduledLogicalRequests int                 `json:"scheduled_logical_requests"`
	ConfiguredWorkers        int                 `json:"configured_workers"`
	StartedWorkers           int                 `json:"started_workers"`
	WorkerPeak               int64               `json:"admitted_worker_peak"`
	LogicalHTTPCalls         int                 `json:"logical_http_calls"`
	HTTPCallPeak             int64               `json:"http_do_inflight_peak"`
	WireAttemptPeak          int64               `json:"wire_attempt_lifecycle_peak"`
	DialRequests             int64               `json:"dial_context_calls"`
	NewConnections           int64               `json:"new_tcp_connections"`
	PreloadedHandOffs        int64               `json:"preloaded_handoffs"`
	UnusedPreloaded          int                 `json:"unused_preloaded"`
	RequestsRetried          int                 `json:"logical_requests_with_transport_retry"`
	Transport                TransportMetrics    `json:"transport_totals"`
	TransportPrewarm         *transportWarmStats `json:"transport_prewarm,omitempty"`
}

// Keep the small test wrapper; main uses the fully separated measured dimensions.
func burst(ctx context.Context, base string, activity uint64, b []Buyer, concurrency int, pre chan net.Conn) ([]Outcome, int, int64, time.Duration, float64) {
	out, m, d, s := burstMeasured(ctx, base, activity, b, concurrency, pre)
	return out, int(m.HTTPCallPeak), m.WireAttemptPeak, d, s
}
func burstMeasured(ctx context.Context, base string, activity uint64, b []Buyer, concurrency int, pre chan net.Conn) ([]Outcome, BurstMetrics, time.Duration, float64) {
	return burstMeasuredWithStart(ctx, base, activity, b, concurrency, pre, nil)
}

func burstMeasuredWithStart(ctx context.Context, base string, activity uint64, b []Buyer, concurrency int, pre chan net.Conn, onStart func(time.Time)) ([]Outcome, BurstMetrics, time.Duration, float64) {
	var handed, dialRequests, newConnections atomic.Int64
	var dialMu sync.Mutex
	var dialWG sync.WaitGroup
	dialClosed := false
	dialLife, cancelDials := context.WithCancel(ctx)
	defer cancelDials()
	d := net.Dialer{Timeout: 10 * time.Second}
	// Each one-shot buy consumes its own connection. A fast completed request
	// must not reuse its socket for a later worker while preload sockets sit idle.
	// This does not imply all written requests overlap; wire peaks remain measured.
	tr := &http.Transport{MaxIdleConns: len(b), MaxIdleConnsPerHost: len(b), MaxConnsPerHost: concurrency, DisableKeepAlives: true, DisableCompression: true, ForceAttemptHTTP2: false, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialMu.Lock()
		if dialClosed {
			dialMu.Unlock()
			return nil, context.Canceled
		}
		dialWG.Add(1)
		dialMu.Unlock()
		defer dialWG.Done()
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(dialLife, cancel)
		defer stop()
		dialRequests.Add(1)
		select {
		case c := <-pre:
			if c != nil {
				handed.Add(1)
				return c, nil
			}
		default:
		}
		c, err := d.DialContext(child, network, addr)
		if err == nil {
			newConnections.Add(1)
		}
		return c, err
	}}
	defer tr.CloseIdleConnections()
	defer func() {
		for len(pre) > 0 {
			(<-pre).Close()
		}
	}()
	hc := &http.Client{Transport: tr, Timeout: 30 * time.Second}
	out, m, duration, spread := measuredBurstCalls(ctx, base, activity, b, concurrency, func(int) *http.Client { return hc }, onStart)
	// Wait for Transport's owned dial goroutines to stop before reading handoff totals.
	dialMu.Lock()
	dialClosed = true
	dialMu.Unlock()
	cancelDials()
	tr.CloseIdleConnections()
	dialWG.Wait()
	m.DialRequests, m.NewConnections = dialRequests.Load(), newConnections.Load()
	m.PreloadedHandOffs, m.UnusedPreloaded = handed.Load(), len(pre)
	fmt.Printf("TRANSPORT_OBSERVED logical_calls=%d dial_calls=%d preload_handoffs=%d new_connections=%d connection_assignments=%d reused_assignments=%d additional_assignments=%d writes=%d additional_writes=%d unused_preload=%d\n", m.LogicalHTTPCalls, m.DialRequests, m.PreloadedHandOffs, m.NewConnections, m.Transport.Assignments, m.Transport.ReusedAssignments, m.Transport.Reassignments, m.Transport.WriteAttempts, m.Transport.AdditionalWriteAttempts, m.UnusedPreloaded)
	return out, m, duration, spread
}

// Common release/measurement path: preparing clients never counts a buy attempt.
func measuredBurstCalls(ctx context.Context, base string, activity uint64, b []Buyer, concurrency int, clientFor func(int) *http.Client, onStart func(time.Time)) ([]Outcome, BurstMetrics, time.Duration, float64) {
	out := make([]Outcome, len(b))
	gauge := &wireGauge{}
	var workers, workerPeak, calls, callPeak atomic.Int64
	start := make(chan struct{})
	var ready, wg sync.WaitGroup
	sem := make(chan struct{}, concurrency)
	ready.Add(len(b))
	wg.Add(len(b))
	epoch := time.Now()
	buyURL := fmt.Sprintf("%s/api/v1/seckill/%d/buy", base, activity)
	for i := range b {
		go func(i int) {
			defer wg.Done()
			prepared := prepareHTTPCall(ctx, buyURL, b[i], i, gauge)
			ready.Done()
			<-start
			if ctx.Err() != nil {
				out[i] = Outcome{Buyer: i, Tenant: b[i].Tenant, NetworkError: ctx.Err().Error()}
				return
			}
			if prepared.request == nil {
				out[i] = prepared.outcome
				return
			}
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				out[i] = Outcome{Buyer: i, Tenant: b[i].Tenant, NetworkError: ctx.Err().Error()}
				return
			}
			defer func() { <-sem }()
			updatePeak(&workerPeak, workers.Add(1))
			defer workers.Add(-1)
			out[i] = measurePreparedHTTPCall(clientFor(i), prepared, epoch, &calls, &callPeak)
		}(i)
	}
	ready.Wait()
	epoch = time.Now()
	if onStart != nil {
		onStart(epoch)
	}
	close(start)
	wg.Wait()
	duration := time.Since(epoch)
	m := BurstMetrics{ConfiguredWorkers: concurrency, ScheduledLogicalRequests: len(b), WorkerPeak: workerPeak.Load(), HTTPCallPeak: callPeak.Load(), WireAttemptPeak: gauge.peak.Load()}
	for _, o := range out {
		if o.Started {
			m.StartedWorkers++
			m.LogicalHTTPCalls++
		}
		if o.Transport.RetryConnectionRequests > 0 {
			m.RequestsRetried++
		}
		addTransport(&m.Transport, o.Transport)
	}
	return out, m, duration, startSpread(out)
}

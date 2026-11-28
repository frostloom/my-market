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
	tr := &http.Transport{MaxIdleConns: 200, MaxIdleConnsPerHost: 200, MaxConnsPerHost: 200}
	hc := &http.Client{Timeout: 10 * time.Second, Transport: tr}
	defer hc.CloseIdleConnections()
	jobs := make(chan int)
	errs := make(chan error, len(b))
	var countsMu sync.Mutex
	counts := map[string]int{}
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range jobs {
				req, _ := http.NewRequestWithContext(ctx, "GET", base+"/api/v1/categories", nil)
				req.Header.Set("Authorization", "Bearer "+b[n].Token)
				res, e := hc.Do(req)
				if e == nil {
					io.Copy(io.Discard, res.Body)
					res.Body.Close()
					if res.StatusCode != 200 {
						e = fmt.Errorf("auth warmup status %d", res.StatusCode)
					}
				}
				key := "network_error"
				if res != nil {
					key = fmt.Sprint(res.StatusCode)
				}
				countsMu.Lock()
				counts[key]++
				countsMu.Unlock()
				if e != nil {
					errs <- e
				}
			}
		}()
	}
	for i := range b {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	close(errs)
	for e := range errs {
		return counts, e
	}
	hc.CloseIdleConnections()
	return counts, nil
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
				c, e := d.DialContext(ctx, "tcp", u.Host)
				if e == nil {
					c.SetDeadline(time.Now().Add(10 * time.Second))
					_, e = fmt.Fprintf(c, "GET /healthz HTTP/1.1\r\nHost: %s\r\n\r\n", u.Host)
					if e == nil {
						var res *http.Response
						res, e = http.ReadResponse(bufio.NewReader(c), nil)
						if e == nil {
							_, e = io.Copy(io.Discard, res.Body)
							res.Body.Close()
							if res.StatusCode != 200 {
								e = fmt.Errorf("preload status %d", res.StatusCode)
							}
						}
					}
					c.SetDeadline(time.Time{})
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
	for i := 0; i < n; i++ {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	close(errs)
	for e := range errs {
		for len(conns) > 0 {
			(<-conns).Close()
		}
		return nil, e
	}
	return conns, nil
}
func measureRequest(ctx context.Context, hc *http.Client, url string, b Buyer, i int, epoch time.Time, g *wireGauge) Outcome {
	return measureHTTPCall(ctx, hc, url, b, i, epoch, g, nil, nil)
}
func measureHTTPCall(ctx context.Context, hc *http.Client, url string, b Buyer, i int, epoch time.Time, g *wireGauge, calls, peak *atomic.Int64) Outcome {
	m := newRequestMetrics(g)
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, m.trace()), "POST", url, nil)
	o := Outcome{Buyer: i, Tenant: b.Tenant}
	if err != nil {
		o.NetworkError = err.Error()
		return o
	}
	req.Header.Set("Authorization", "Bearer "+b.Token)
	now := time.Now()
	o.Started = true
	o.StartMS = float64(now.Sub(epoch).Microseconds()) / 1000
	if calls != nil {
		updatePeak(peak, calls.Add(1))
	}
	res, err := hc.Do(req)
	if calls != nil {
		calls.Add(-1)
	}
	m.finish()
	if err != nil {
		o.NetworkError = err.Error()
	} else {
		o.Status = res.StatusCode
		var v struct{ Code, Voucher string }
		err = json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&v)
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		o.Code = v.Code
		o.Voucher = v.Voucher
		if err != nil {
			o.NetworkError = "response decode: " + err.Error()
		}
	}
	o.LatencyMS = float64(time.Since(now).Microseconds()) / 1000
	o.Transport = m.snapshot()
	return o
}

type BurstMetrics struct {
	ScheduledLogicalRequests int              `json:"scheduled_logical_requests"`
	ConfiguredWorkers        int              `json:"configured_workers"`
	StartedWorkers           int              `json:"started_workers"`
	WorkerPeak               int64            `json:"admitted_worker_peak"`
	LogicalHTTPCalls         int              `json:"logical_http_calls"`
	HTTPCallPeak             int64            `json:"http_do_inflight_peak"`
	WireAttemptPeak          int64            `json:"wire_attempt_lifecycle_peak"`
	DialRequests             int64            `json:"dial_context_calls"`
	NewConnections           int64            `json:"new_tcp_connections"`
	PreloadedHandOffs        int64            `json:"preloaded_handoffs"`
	UnusedPreloaded          int              `json:"unused_preloaded"`
	RequestsRetried          int              `json:"logical_requests_with_transport_retry"`
	Transport                TransportMetrics `json:"transport_totals"`
}

// Keep the small test wrapper; main uses the fully separated measured dimensions.
func burst(ctx context.Context, base string, activity uint64, b []Buyer, concurrency int, pre chan net.Conn) ([]Outcome, int, int64, time.Duration, float64) {
	out, m, d, s := burstMeasured(ctx, base, activity, b, concurrency, pre)
	return out, int(m.HTTPCallPeak), m.WireAttemptPeak, d, s
}
func burstMeasured(ctx context.Context, base string, activity uint64, b []Buyer, concurrency int, pre chan net.Conn) ([]Outcome, BurstMetrics, time.Duration, float64) {
	var handed, dialRequests, newConnections atomic.Int64
	var dialMu sync.Mutex
	var dialWG sync.WaitGroup
	dialClosed := false
	dialLife, cancelDials := context.WithCancel(ctx)
	defer cancelDials()
	d := net.Dialer{Timeout: 10 * time.Second}
	tr := &http.Transport{MaxIdleConns: len(b), MaxIdleConnsPerHost: len(b), MaxConnsPerHost: concurrency, DisableCompression: true, ForceAttemptHTTP2: false, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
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
	out := make([]Outcome, len(b))
	gauge := &wireGauge{}
	var workers, workerPeak, calls, callPeak atomic.Int64
	start := make(chan struct{})
	var ready, wg sync.WaitGroup
	sem := make(chan struct{}, concurrency)
	ready.Add(len(b))
	wg.Add(len(b))
	epoch := time.Now()
	for i := range b {
		go func(i int) {
			defer wg.Done()
			ready.Done()
			<-start
			if ctx.Err() != nil {
				out[i] = Outcome{Buyer: i, Tenant: b[i].Tenant, NetworkError: ctx.Err().Error()}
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
			out[i] = measureHTTPCall(ctx, hc, fmt.Sprintf("%s/api/v1/seckill/%d/buy", base, activity), b[i], i, epoch, gauge, &calls, &callPeak)
		}(i)
	}
	ready.Wait()
	epoch = time.Now()
	close(start)
	wg.Wait()
	duration := time.Since(epoch)
	// Wait for Transport's owned dial goroutines to stop before reading handoff totals.
	dialMu.Lock()
	dialClosed = true
	dialMu.Unlock()
	cancelDials()
	tr.CloseIdleConnections()
	dialWG.Wait()
	m := BurstMetrics{ConfiguredWorkers: concurrency, ScheduledLogicalRequests: len(b), WorkerPeak: workerPeak.Load(), HTTPCallPeak: callPeak.Load(), WireAttemptPeak: gauge.peak.Load(), DialRequests: dialRequests.Load(), NewConnections: newConnections.Load(), PreloadedHandOffs: handed.Load(), UnusedPreloaded: len(pre)}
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
	fmt.Printf("TRANSPORT_OBSERVED logical_calls=%d dial_calls=%d preload_handoffs=%d new_connections=%d connection_assignments=%d reused_assignments=%d additional_assignments=%d writes=%d additional_writes=%d unused_preload=%d\n", m.LogicalHTTPCalls, m.DialRequests, m.PreloadedHandOffs, m.NewConnections, m.Transport.Assignments, m.Transport.ReusedAssignments, m.Transport.Reassignments, m.Transport.WriteAttempts, m.Transport.AdditionalWriteAttempts, m.UnusedPreloaded)
	return out, m, duration, startSpread(out)
}

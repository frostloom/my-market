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
func burst(ctx context.Context, base string, activity uint64, b []Buyer, concurrency int, pre chan net.Conn) ([]Outcome, int, int64, time.Duration, float64) {
	var dialed, reused atomic.Int64
	d := net.Dialer{Timeout: 10 * time.Second}
	tr := &http.Transport{MaxIdleConns: len(b), MaxIdleConnsPerHost: len(b), MaxConnsPerHost: concurrency, DisableCompression: true, ForceAttemptHTTP2: false, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		select {
		case c := <-pre:
			if c != nil {
				dialed.Add(1)
				return c, nil
			}
		default:
		}
		c, err := d.DialContext(ctx, network, addr)
		if err == nil {
			dialed.Add(1)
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
	var inflight, peak, wire, wirePeak atomic.Int64
	max := func(a *atomic.Int64, n int64) {
		for p := a.Load(); n > p; p = a.Load() {
			if a.CompareAndSwap(p, n) {
				break
			}
		}
	}
	start := make(chan struct{})
	ready := sync.WaitGroup{}
	wg := sync.WaitGroup{}
	sem := make(chan struct{}, concurrency)
	ready.Add(len(b))
	wg.Add(len(b))
	epoch := time.Now()
	for i := range b {
		go func(i int) {
			defer wg.Done()
			ready.Done()
			<-start
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				out[i] = Outcome{Buyer: i, NetworkError: ctx.Err().Error()}
				return
			}
			defer func() { <-sem }()
			now := time.Now()
			max(&peak, inflight.Add(1))
			defer inflight.Add(-1)
			// Trace callbacks can race response delivery. A per-request lock prevents
			// late WroteRequest from inventing outstanding work after response/exit.
			var traceMu sync.Mutex
			written, responseDone := false, false
			complete := func() {
				traceMu.Lock()
				defer traceMu.Unlock()
				responseDone = true
				if written {
					wire.Add(-1)
					written = false
				}
			}
			trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
				if info.Reused {
					reused.Add(1)
				}
			}, GotFirstResponseByte: complete, WroteRequest: func(info httptrace.WroteRequestInfo) {
				traceMu.Lock()
				defer traceMu.Unlock()
				if info.Err == nil && !written && !responseDone {
					written = true
					max(&wirePeak, wire.Add(1))
				}
			}}
			req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), "POST", fmt.Sprintf("%s/api/v1/seckill/%d/buy", base, activity), nil)
			req.Header.Set("Authorization", "Bearer "+b[i].Token)
			o := Outcome{Buyer: i, Tenant: b[i].Tenant, StartMS: float64(now.Sub(epoch).Microseconds()) / 1000}
			res, e := hc.Do(req)
			complete()
			if e != nil {
				o.NetworkError = e.Error()
			} else {
				o.Status = res.StatusCode
				var v struct{ Code, Voucher string }
				e = json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&v)
				io.Copy(io.Discard, res.Body)
				res.Body.Close()
				o.Code = v.Code
				o.Voucher = v.Voucher
				if e != nil {
					o.NetworkError = "response decode: " + e.Error()
				}
			}
			o.LatencyMS = float64(time.Since(now).Microseconds()) / 1000
			out[i] = o
		}(i)
	}
	ready.Wait()
	epoch = time.Now()
	close(start)
	wg.Wait()
	duration := time.Since(epoch)
	min, maxStart := 1e20, 0.0
	for _, o := range out {
		if o.StartMS < min {
			min = o.StartMS
		}
		if o.StartMS > maxStart {
			maxStart = o.StartMS
		}
	}
	fmt.Printf("TRANSPORT_OBSERVED assigned_connections=%d reused_request_assignments=%d\n", dialed.Load(), reused.Load())
	return out, int(peak.Load()), wirePeak.Load(), duration, maxStart - min
}

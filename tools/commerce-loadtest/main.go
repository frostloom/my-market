// commerce-loadtest drives a fixed number of HTTP requests or runs a closed-loop
// load for a duration and reports status counts and latency percentiles as JSON.
//
// It exists for the multi-node/performance verification: the seckill load tool
// exercises one authenticated burst with provisioning, while this tool measures
// ordinary catalog and order endpoints without assuming the seckill schema.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Report struct {
	URL             string           `json:"url"`
	Method          string           `json:"method"`
	Concurrency     int              `json:"concurrency"`
	Planned         int64            `json:"planned_requests"`
	Completed       int64            `json:"completed_requests"`
	DurationMS      int64            `json:"duration_ms"`
	QPS             float64          `json:"qps"`
	StatusCounts    map[string]int64 `json:"status_counts"`
	TransportErrors int64            `json:"transport_errors"`
	Successes       int64            `json:"successes"`
	Failures        int64            `json:"failures"`
	P50MS           float64          `json:"p50_ms"`
	P95MS           float64          `json:"p95_ms"`
	P99MS           float64          `json:"p99_ms"`
	MaxMS           float64          `json:"max_ms"`
	ErrorSamples    []string         `json:"error_samples,omitempty"`
}

type options struct {
	base        string
	path        string
	method      string
	bearer      string
	body        string
	concurrency int
	duration    time.Duration
	requests    int64
}

func main() {
	var opt options
	var output string
	flag.StringVar(&opt.base, "base", "", "base URL, e.g. http://trade-service:8080")
	flag.StringVar(&opt.path, "path", "/api/catalog/products", "request path")
	flag.StringVar(&opt.method, "method", http.MethodGet, "HTTP method")
	flag.StringVar(&opt.bearer, "bearer", "", "Authorization: Bearer token")
	flag.StringVar(&opt.body, "body", "", "request body; {{id}} is replaced with a unique request number")
	flag.IntVar(&opt.concurrency, "concurrency", 10, "parallel client workers")
	flag.DurationVar(&opt.duration, "duration", 30*time.Second, "load duration unless -requests is set")
	flag.Int64Var(&opt.requests, "requests", 0, "stop after this many requests (0 means use duration)")
	flag.StringVar(&output, "output", "", "write JSON report to this file")
	flag.Parse()
	if opt.base == "" || opt.path == "" || opt.concurrency < 1 {
		flag.Usage()
		os.Exit(2)
	}
	report, err := run(opt)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	raw, _ := json.MarshalIndent(report, "", "  ")
	if output != "" {
		if err := os.WriteFile(output, append(raw, '\n'), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	fmt.Printf("requests=%d qps=%.1f p50=%.1fms p95=%.1fms p99=%.1fms max=%.1fms failures=%d errors=%d statuses=%v\n",
		report.Completed, report.QPS, report.P50MS, report.P95MS, report.P99MS, report.MaxMS,
		report.Failures, report.TransportErrors, report.StatusCounts)
}

func run(opt options) (*Report, error) {
	url := strings.TrimRight(opt.base, "/") + opt.path
	body := []byte(opt.body)
	transport := &http.Transport{
		MaxIdleConns:        opt.concurrency * 2,
		MaxIdleConnsPerHost: opt.concurrency * 2,
		MaxConnsPerHost:     opt.concurrency * 2,
		DisableCompression:  true,
		IdleConnTimeout:     30 * time.Second,
	}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	defer transport.CloseIdleConnections()

	var deadline time.Time
	if opt.requests == 0 {
		deadline = time.Now().Add(opt.duration)
	}

	var (
		issued          atomic.Int64
		completed       atomic.Int64
		mu              sync.Mutex
		statuses        = map[string]int64{}
		latencies       []float64
		errors          []string
		transportErrors int64
		started         = time.Now()
		workersWG       sync.WaitGroup
	)

	worker := func() {
		defer workersWG.Done()
		for {
			var id int64
			if opt.requests > 0 {
				id = issued.Add(1)
				if id > opt.requests {
					return
				}
			} else {
				if !time.Now().Before(deadline) {
					return
				}
				id = issued.Add(1)
			}
			reqBody := body
			if len(body) > 0 {
				reqBody = bytes.ReplaceAll(body, []byte("{{id}}"), []byte(fmt.Sprintf("%d", id)))
			}
			req, err := http.NewRequest(opt.method, url, bytes.NewReader(reqBody))
			if err != nil {
				mu.Lock()
				errors = appendBounded(errors, err.Error())
				transportErrors++
				mu.Unlock()
				completed.Add(1)
				continue
			}
			if opt.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+opt.bearer)
			}
			if len(reqBody) > 0 {
				req.Header.Set("Content-Type", "application/json")
			}
			start := time.Now()
			resp, err := client.Do(req)
			elapsed := float64(time.Since(start).Microseconds()) / 1000
			if err != nil {
				mu.Lock()
				errors = appendBounded(errors, err.Error())
				transportErrors++
				mu.Unlock()
				completed.Add(1)
				continue
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			key := fmt.Sprintf("%d", resp.StatusCode)
			mu.Lock()
			statuses[key]++
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				errors = appendBounded(errors, fmt.Sprintf("HTTP %d for %s %s", resp.StatusCode, opt.method, opt.path))
			}
			latencies = append(latencies, elapsed)
			mu.Unlock()
			completed.Add(1)
		}
	}
	for i := 0; i < opt.concurrency; i++ {
		workersWG.Add(1)
		go worker()
	}
	workersWG.Wait()
	elapsed := time.Since(started)
	if elapsed <= 0 {
		elapsed = time.Nanosecond
	}
	sort.Float64s(latencies)
	failures := transportErrors
	for code, n := range statuses {
		if !strings.HasPrefix(code, "2") {
			failures += n
		}
	}
	planned := issued.Load()
	if opt.requests > 0 {
		planned = opt.requests
	}
	return &Report{
		URL:             url,
		Method:          opt.method,
		Concurrency:     opt.concurrency,
		Planned:         planned,
		Completed:       completed.Load(),
		DurationMS:      elapsed.Milliseconds(),
		QPS:             float64(completed.Load()) / elapsed.Seconds(),
		StatusCounts:    statuses,
		TransportErrors: transportErrors,
		Successes:       completed.Load() - failures,
		Failures:        failures,
		P50MS:           percentile(latencies, 50),
		P95MS:           percentile(latencies, 95),
		P99MS:           percentile(latencies, 99),
		MaxMS:           percentile(latencies, 100),
		ErrorSamples:    errors,
	}, nil
}

func appendBounded(samples []string, msg string) []string {
	if len(samples) >= 10 {
		return samples
	}
	return append(samples, msg)
}

// percentile returns the nearest-rank percentile in milliseconds.
func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLoadtestCountsStatusesPercentilesAndUniqueIDs(t *testing.T) {
	var (
		mu  sync.Mutex
		ids = map[string]int{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fail" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		ids[string(body)]++
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	opt := options{
		base:        srv.URL,
		path:        "/orders",
		method:      http.MethodPost,
		body:        `{"operationId":"load-{{id}}"}`,
		concurrency: 4,
		requests:    40,
	}
	report, err := run(opt)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if report.Planned != 40 || report.Completed != 40 || report.Successes != 40 || report.Failures != 0 {
		t.Fatalf("planned=%d completed=%d successes=%d failures=%d", report.Planned, report.Completed, report.Successes, report.Failures)
	}
	if report.StatusCounts["201"] != 40 {
		t.Fatalf("status counts = %v", report.StatusCounts)
	}
	if len(ids) != 40 {
		t.Fatalf("unique bodies = %d, want 40 ({{id}} must differ per request)", len(ids))
	}
	if report.P99MS < 0 || report.MaxMS < report.P99MS {
		t.Fatalf("percentiles p99=%v max=%v", report.P99MS, report.MaxMS)
	}

	// A non-2xx response is a failure, not a transport error.
	failOpt := opt
	failOpt.path = "/fail"
	failOpt.method = http.MethodGet
	failOpt.body = ""
	failReport, err := run(failOpt)
	if err != nil {
		t.Fatalf("fail run: %v", err)
	}
	if failReport.Failures != 40 || failReport.StatusCounts["500"] != 40 || failReport.TransportErrors != 0 {
		t.Fatalf("fail report = %+v", failReport)
	}
}

func TestLoadtestRunsForDurationAndReportsBadStatus(t *testing.T) {
	var calls int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	report, err := run(options{
		base:        srv.URL,
		path:        "/",
		method:      http.MethodGet,
		concurrency: 2,
		duration:    150 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if report.Completed == 0 {
		t.Fatal("completed no requests in the duration window")
	}
	if report.Planned != report.Completed {
		t.Fatalf("planned=%d completed=%d", report.Planned, report.Completed)
	}
	if report.Failures != 1 || report.StatusCounts["503"] != 1 {
		t.Fatalf("503 was not counted exactly once: %+v", report)
	}
	if !strings.Contains(strings.Join(report.ErrorSamples, ";"), "503") {
		t.Fatalf("error samples = %v", report.ErrorSamples)
	}
}

func TestPercentileNearestRank(t *testing.T) {
	values := []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	for _, tc := range []struct {
		p    float64
		want float64
	}{{50, 5}, {95, 10}, {99, 10}, {100, 10}, {0, 1}} {
		if got := percentile(values, tc.p); got != tc.want {
			t.Errorf("percentile(%v) = %v, want %v", tc.p, got, tc.want)
		}
	}
	if got := percentile(nil, 99); got != 0 {
		t.Errorf("empty percentile = %v, want 0", got)
	}
}

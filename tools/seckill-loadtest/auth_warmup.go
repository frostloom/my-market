package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

const defaultAuthWarmupConcurrency = 20

// Times are request starts for successful categories responses, conservatively
// older than BFF's eventual validation/cache insert. No tokens enter evidence.
type AuthWarmupResult struct {
	ConfiguredConcurrency          int            `json:"configured_concurrency"`
	Attempts                       int            `json:"attempts"`
	NotStarted                     int            `json:"not_started"`
	Errors                         int            `json:"errors"`
	ReadErrors                     int            `json:"read_errors"`
	CloseErrors                    int            `json:"close_errors"`
	Counts                         map[string]int `json:"status_counts"`
	EarliestSuccessfulRequestStart time.Time      `json:"-"`
}

func validateAuthWarmupConcurrency(n int) error {
	if n < 1 || n > 200 {
		return fmt.Errorf("auth warmup concurrency must be 1..200")
	}
	return nil
}
func newAuthWarmupTransport(n int) *http.Transport {
	return &http.Transport{MaxIdleConns: n, MaxIdleConnsPerHost: n, MaxConnsPerHost: n}
}
func warmAuthConfigured(ctx context.Context, base string, buyers []Buyer, concurrency int) (AuthWarmupResult, error) {
	// Validation precedes allocating workers or HTTP resources.
	if err := validateAuthWarmupConcurrency(concurrency); err != nil {
		return AuthWarmupResult{}, err
	}
	hc := &http.Client{Timeout: 10 * time.Second, Transport: newAuthWarmupTransport(concurrency)}
	defer hc.CloseIdleConnections()
	return measureAuthWarmup(ctx, hc, base, buyers, concurrency)
}
func measureAuthWarmup(ctx context.Context, hc *http.Client, base string, buyers []Buyer, concurrency int) (AuthWarmupResult, error) {
	if err := validateAuthWarmupConcurrency(concurrency); err != nil {
		return AuthWarmupResult{}, err
	}
	result := AuthWarmupResult{ConfiguredConcurrency: concurrency, Counts: map[string]int{}}
	var mu sync.Mutex
	jobs := make(chan int)
	var wg sync.WaitGroup
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range jobs {
				if ctx.Err() != nil {
					continue
				}
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/categories", nil)
				if err != nil {
					mu.Lock()
					result.Errors++
					mu.Unlock()
					continue
				}
				req.Header.Set("Authorization", "Bearer "+buyers[n].Token)
				if ctx.Err() != nil {
					continue
				}
				started := time.Now()
				res, callErr := hc.Do(req)
				key := "network_error"
				var readErr, closeErr error
				if res != nil {
					key = fmtStatus(res.StatusCode)
				}
				if callErr == nil {
					_, readErr = io.Copy(io.Discard, res.Body)
					closeErr = res.Body.Close()
				}
				success := callErr == nil && res.StatusCode == http.StatusOK && readErr == nil && closeErr == nil
				mu.Lock()
				result.Attempts++
				result.Counts[key]++
				if readErr != nil {
					result.ReadErrors++
				}
				if closeErr != nil {
					result.CloseErrors++
				}
				if !success {
					result.Errors++
				} else if result.EarliestSuccessfulRequestStart.IsZero() || started.Before(result.EarliestSuccessfulRequestStart) {
					result.EarliestSuccessfulRequestStart = started
				}
				mu.Unlock()
			}
		}()
	}
scheduling:
	for n := range buyers {
		if ctx.Err() != nil {
			break
		}
		select {
		case jobs <- n:
		case <-ctx.Done():
			break scheduling
		}
	}
	close(jobs)
	wg.Wait()
	result.NotStarted = len(buyers) - result.Attempts
	if result.NotStarted > 0 {
		result.Counts["not_started"] = result.NotStarted
	}
	if result.Errors > 0 || result.NotStarted > 0 {
		// Only aggregate classifications, never raw URL/transport/response errors.
		return result, fmt.Errorf("auth warmup failed: errors=%d attempts=%d not_started=%d", result.Errors, result.Attempts, result.NotStarted)
	}
	return result, nil
}

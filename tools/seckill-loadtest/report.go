package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"time"
)

type Outcome struct {
	Tenant       uint64           `json:"tenant_id"`
	Buyer        int              `json:"buyer"`
	Status       int              `json:"status"`
	Code         string           `json:"code,omitempty"`
	Voucher      string           `json:"voucher,omitempty"`
	NetworkError string           `json:"network_error,omitempty"`
	LatencyMS    float64          `json:"latency_ms"`
	Started      bool             `json:"http_call_started"`
	Transport    TransportMetrics `json:"transport"`
	StartMS      float64          `json:"start_ms"`
}
type Report struct {
	Buyers                int            `json:"buyers"`
	ConfiguredConcurrency int            `json:"configured_concurrency"`
	ObservedPeak          int            `json:"observed_peak_http_calls"`
	Metrics               *BurstMetrics  `json:"measured_lifecycles,omitempty"`
	WirePeak              int64          `json:"observed_peak_written_awaiting_response"`
	PreloadedConnections  int            `json:"preloaded_tcp_connections"`
	StartSpreadMS         float64        `json:"start_spread_ms"`
	DurationMS            float64        `json:"duration_ms"`
	HTTPStatuses          map[int]int    `json:"http_status_counts"`
	Codes                 map[string]int `json:"business_code_counts"`
	NetworkErrors         int            `json:"network_errors"`
	Counts                map[string]int `json:"outcomes"`
	P50MS                 float64        `json:"p50_all_ms"`
	P99MS                 float64        `json:"p99_all_ms"`
	AcceptedP50MS         float64        `json:"p50_accepted_ms"`
	AcceptedP99MS         float64        `json:"p99_accepted_ms"`
	// PercentileDenominator counts outcomes whose HTTP call actually started;
	// NotStarted is reported separately so cancelled-before-start samples can
	// never depress the latency percentiles. Outcome counts still cover all.
	PercentileDenominator           int                `json:"percentile_denominator"`
	NotStarted                      int                `json:"not_started_outcomes"`
	HTTPPass                        bool               `json:"http_pass"`
	AuthWarmupCounts                map[string]int     `json:"auth_warmup_counts"`
	AuthWarmupConcurrency           int                `json:"auth_warmup_concurrency"`
	AuthWarmup                      *AuthWarmupResult  `json:"auth_warmup,omitempty"`
	AuthWarmupOldestValidationAgeMS *float64           `json:"auth_warmup_oldest_validation_age_ms,omitempty"`
	PreparationWarnings             []string           `json:"preparation_warnings,omitempty"`
	Preparation                     map[string]float64 `json:"preparation_ms"`
	Pass                            bool               `json:"pass"`
	DB                              *DBVerification    `json:"db_verification,omitempty"`
	Environment                     map[string]string  `json:"environment"`
	Results                         []Outcome          `json:"results"`
}
type DBVerification struct {
	Orders          int  `json:"mall_orders"`
	Tickets         int  `json:"seckill_orders"`
	UniqueTenants   int  `json:"unique_tenants"`
	Counter         int  `json:"sold_stock"`
	Stock           int  `json:"redis_stock"`
	Quarantines     int  `json:"outbox_quarantines"`
	Unfinished      int  `json:"outbox_unfinished"`
	AcceptedMatches int  `json:"accepted_voucher_matches"`
	Pass            bool `json:"pass"`
}

// applyAuthWarmup uses the actual barrier-release epoch, including preload and
// worker setup delays. Age is conservative, not proof of per-replica cache hits.
func (r *Report) applyAuthWarmup(warm AuthWarmupResult, burstStart time.Time) {
	r.AuthWarmup = &warm
	r.AuthWarmupCounts = warm.Counts
	r.AuthWarmupConcurrency = warm.ConfiguredConcurrency
	if warm.Errors > 0 || warm.NotStarted > 0 {
		r.PreparationWarnings = append(r.PreparationWarnings, "auth warmup incomplete or failed")
	}
	if warm.EarliestSuccessfulRequestStart.IsZero() {
		r.PreparationWarnings = append(r.PreparationWarnings, "auth warmup has no successful validation evidence")
		return
	}
	if burstStart.IsZero() {
		// Cancelled preparation never started a burst; no fictitious cache age.
		return
	}
	age := burstStart.Sub(warm.EarliestSuccessfulRequestStart)
	ms := float64(age) / float64(time.Millisecond)
	r.AuthWarmupOldestValidationAgeMS = &ms
	if age > 30*time.Second {
		r.PreparationWarnings = append(r.PreparationWarnings, "auth warmup oldest successful-validation age exceeds 30s at burst start; cache may be expired")
	}
}
func (r *Report) overallPass(verificationError error) bool {
	// A single burst can only pass its measured gates, not establish sustained
	// capacity. Missing/nonfinite latency must never turn a run into a pass.
	latencyPass := r.AcceptedP99MS > 0 && r.AcceptedP99MS < 100 && !math.IsNaN(r.AcceptedP99MS) && !math.IsInf(r.AcceptedP99MS, 0)
	return r.HTTPPass && latencyPass && len(r.PreparationWarnings) == 0 && r.WirePeak == 10000 && verificationError == nil && r.DB != nil && r.DB.Pass
}

// Both normal and cancelled preparation paths use the same safe persistence.
// No overwrite, private permissions, synchronous write and checked close.
func writeReport(path string, rep *Report) (err error) {
	target := os.Stdout
	if path != "" {
		target, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return errors.New("report create failed")
		}
		defer func() {
			if closeErr := target.Close(); closeErr != nil {
				err = errors.Join(err, errors.New("report close failed"))
			}
		}()
	}
	enc := json.NewEncoder(target)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rep); err != nil {
		return errors.New("report write failed")
	}
	if path != "" {
		if err := target.Sync(); err != nil {
			return errors.New("report sync failed")
		}
	}
	return nil
}

// Return handled=true only when cancellation forbids starting the burst. Preserve
// exact warmup accounting/duration and leave POST metrics zero, not invented.
func reportCancelledPreparation(ctx context.Context, path string, buyers, concurrency int, warm AuthWarmupResult, preparation map[string]float64, warnings []string) (handled bool, code int) {
	if ctx.Err() == nil {
		return false, 0
	}
	rep := summarize(nil, buyers, concurrency, 0, 0, 0)
	rep.Metrics = &BurstMetrics{ConfiguredWorkers: concurrency}
	rep.Preparation = preparation
	rep.PreparationWarnings = append(append([]string{}, warnings...), "workload cancelled before burst; no POST calls started")
	rep.applyAuthWarmup(warm, time.Time{})
	if err := writeReport(path, &rep); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	return true, 2
}

func percentile(a []float64, p float64) float64 {
	if len(a) == 0 {
		return 0
	}
	sort.Float64s(a)
	// Nearest-rank percentiles, denominator includes every terminal outcome.
	i := int(math.Ceil(float64(len(a))*p)) - 1
	if i < 0 {
		i = 0
	}
	return a[i]
}
func summarize(out []Outcome, buyers, concurrency, peak int, duration time.Duration, spread float64) Report {
	r := Report{Buyers: buyers, ConfiguredConcurrency: concurrency, ObservedPeak: peak, DurationMS: float64(duration.Microseconds()) / 1000, StartSpreadMS: spread, Counts: map[string]int{}, Results: out}
	r.HTTPStatuses = map[int]int{}
	r.Codes = map[string]int{}
	var all, accepted []float64
	for _, o := range out {
		if o.Status > 0 {
			r.HTTPStatuses[o.Status]++
		}
		if o.Code != "" {
			r.Codes[o.Code]++
		}
		if o.NetworkError != "" {
			r.NetworkErrors++
		}
		key := "network_error"
		if o.NetworkError == "" {
			key = keyOf(o)
		}
		r.Counts[key]++
		// A cancelled-before-start outcome has no measured latency. Including its
		// zero would understate P50/P99 exactly when calls failed to start.
		if !o.Started {
			r.NotStarted++
			continue
		}
		all = append(all, o.LatencyMS)
		if o.Status == 202 && o.NetworkError == "" {
			accepted = append(accepted, o.LatencyMS)
		}
	}
	r.PercentileDenominator = len(all)
	r.P50MS = percentile(all, .5)
	r.P99MS = percentile(all, .99)
	r.AcceptedP50MS = percentile(accepted, .5)
	r.AcceptedP99MS = percentile(accepted, .99)
	r.HTTPPass = buyers == 10000 && concurrency == 10000 && peak == 10000 && len(out) == buyers && r.Counts["202"] == 100 && r.Counts["409/MALL_40002"] == 9900 && len(r.Counts) == 2
	return r
}
func keyOf(o Outcome) string {
	if o.Status == 202 {
		return "202"
	}
	return fmtStatus(o.Status) + "/" + o.Code
}

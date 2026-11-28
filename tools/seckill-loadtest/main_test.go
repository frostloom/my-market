package main

import (
	"testing"
	"time"
)

func TestReportClassifiesAllOutcomes(t *testing.T) {
	var out []Outcome
	for i := 0; i < 100; i++ {
		out = append(out, Outcome{Status: 202, LatencyMS: 1})
	}
	for i := 0; i < 9900; i++ {
		out = append(out, Outcome{Status: 409, Code: "MALL_40002", LatencyMS: 2})
	}
	for i := 0; i < 3; i++ {
		out = append(out, Outcome{NetworkError: "dial", LatencyMS: 3})
	}
	r := summarize(out, 10000, 10000, 10000, time.Second, 0)
	if r.HTTPPass || r.Counts["network_error"] != 3 || r.Counts["202"] != 100 || r.Counts["409/MALL_40002"] != 9900 {
		t.Fatalf("%+v", r)
	}
}
func TestReportRequiresExactlyHundredSuccesses(t *testing.T) {
	for _, n := range []int{99, 100, 101} {
		out := make([]Outcome, 10000)
		for i := range out {
			out[i] = Outcome{Status: 409, Code: "MALL_40002"}
			if i < n {
				out[i] = Outcome{Status: 202}
			}
		}
		r := summarize(out, 10000, 10000, 10000, time.Second, 0)
		if r.HTTPPass != (n == 100) {
			t.Fatal(n, r)
		}
	}
}
func TestReportCannotClaimUnobservedConcurrency(t *testing.T) {
	out := make([]Outcome, 10000)
	for i := range out {
		out[i] = Outcome{Status: 409, Code: "MALL_40002"}
		if i < 100 {
			out[i] = Outcome{Status: 202}
		}
	}
	r := summarize(out, 10000, 10000, 9000, time.Second, 0)
	if r.HTTPPass {
		t.Fatal("unobserved concurrency passed")
	}
}
func TestReportSeparatesBusinessAndTransportFailures(t *testing.T) {
	out := []Outcome{{Status: 429, Code: "MALL_40004"}, {Status: 409, Code: "MALL_40003"}, {Status: 503, Code: "MALL_50003"}, {Status: 202, NetworkError: "truncated response"}}
	r := summarize(out, 10000, 10000, 4, time.Second, 0)
	if r.HTTPPass || r.NetworkErrors != 1 || r.HTTPStatuses[503] != 1 || r.Codes["MALL_40004"] != 1 || r.Counts["409/MALL_40003"] != 1 {
		t.Fatal(r)
	}
}

// Latency percentiles must describe calls that actually started. An outcome
// cancelled before its first HTTP attempt carries LatencyMS=0 and would drag
// the "all" percentiles down exactly when a partial failure is the story.
func TestReportLatencyExcludesUnstartedOutcomes(t *testing.T) {
	out := []Outcome{
		{Status: 202, Started: true, LatencyMS: 10},
		{Status: 202, Started: true, LatencyMS: 20},
		{Status: 409, Code: "MALL_40002", Started: true, LatencyMS: 30},
		{NetworkError: "cancelled before start", Started: false, LatencyMS: 0},
		{NetworkError: "cancelled before start", Started: false, LatencyMS: 0},
	}
	r := summarize(out, 5, 5, 3, time.Second, 0)
	if r.NotStarted != 2 || r.PercentileDenominator != 3 {
		t.Fatalf("samples: started=%d not_started=%d", r.PercentileDenominator, r.NotStarted)
	}
	if r.P50MS != 20 || r.P99MS != 30 {
		t.Fatalf("all percentiles include unstarted outcomes: p50=%v p99=%v", r.P50MS, r.P99MS)
	}
	if r.AcceptedP50MS != 10 || r.AcceptedP99MS != 20 {
		t.Fatalf("accepted percentiles: p50=%v p99=%v", r.AcceptedP50MS, r.AcceptedP99MS)
	}
	if r.HTTPPass || r.Counts["network_error"] != 2 || r.Counts["202"] != 2 || r.Counts["409/MALL_40002"] != 1 {
		t.Fatalf("outcome classes changed: %+v", r)
	}
}

func TestReportFullyStartedRunKeepsEverySample(t *testing.T) {
	out := make([]Outcome, 10000)
	for i := range out {
		out[i] = Outcome{Status: 409, Code: "MALL_40002", Started: true, LatencyMS: 2}
		if i < 100 {
			out[i].Status, out[i].Code = 202, ""
		}
	}
	r := summarize(out, 10000, 10000, 10000, time.Second, 30.598)
	if r.NotStarted != 0 || r.PercentileDenominator != 10000 || !r.HTTPPass {
		t.Fatalf("fully started run changed semantics: not_started=%d denominator=%d pass=%v", r.NotStarted, r.PercentileDenominator, r.HTTPPass)
	}
	if r.P50MS != 2 || r.P99MS != 2 || r.AcceptedP99MS != 2 {
		t.Fatalf("p50=%v p99=%v accepted_p99=%v", r.P50MS, r.P99MS, r.AcceptedP99MS)
	}
}

func TestPrivateTargetGuard(t *testing.T) {
	for _, dsn := range []string{"root:x@tcp(127.0.0.1:3307)/ai_gateway", "root:x@tcp(devmarket:3306)/ai_gateway", "root:x@tcp(127.0.0.1:23307)/ai_gateway"} {
		err := validateDSN(dsn, "ai_gateway", 23307)
		if (err == nil) != (dsn == "root:x@tcp(127.0.0.1:23307)/ai_gateway") {
			t.Fatal("guard", dsn)
		}
	}
}

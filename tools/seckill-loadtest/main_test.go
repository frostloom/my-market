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

func TestPrivateTargetGuard(t *testing.T) {
	for _, dsn := range []string{"root:x@tcp(127.0.0.1:3307)/ai_gateway", "root:x@tcp(devmarket:3306)/ai_gateway", "root:x@tcp(127.0.0.1:23307)/ai_gateway"} {
		err := validateDSN(dsn, "ai_gateway", 23307)
		if (err == nil) != (dsn == "root:x@tcp(127.0.0.1:23307)/ai_gateway") {
			t.Fatal("guard", dsn)
		}
	}
}

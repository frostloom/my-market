package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCancelledAuthWarmupPersistsExactEvidenceWithoutBurst(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var gets, posts atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts.Add(1)
			return
		}
		switch gets.Add(1) {
		case 1:
			fmt.Fprint(w, "ok")
		case 2:
			w.WriteHeader(401)
		default:
			cancel()
			<-r.Context().Done()
		}
	}))
	defer srv.Close()
	buyers := make([]Buyer, 5)
	warm, err := warmAuthConfigured(ctx, srv.URL, buyers, 1)
	if err == nil || warm.Attempts != 3 || warm.NotStarted != 2 || warm.Counts["200"] != 1 || warm.Counts["401"] != 1 || warm.Counts["network_error"] != 1 {
		t.Fatalf("warm=%+v err=%v", warm, err)
	}
	path := filepath.Join(t.TempDir(), "cancelled.json")
	preparation := map[string]float64{"provision": 12, "auth_warmup": 1250}
	handled, code := reportCancelledPreparation(ctx, path, 5, 10000, warm, preparation, []string{"auth warmup failed"})
	if !handled || code != 2 {
		t.Fatalf("handled=%v code=%d", handled, code)
	}
	raw, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	var rep Report
	if err = json.Unmarshal(raw, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Pass || rep.HTTPPass || rep.AuthWarmup == nil || !reflect.DeepEqual(rep.AuthWarmupCounts, warm.Counts) || rep.AuthWarmup.Attempts != 3 || rep.AuthWarmup.NotStarted != 2 || rep.AuthWarmup.Errors != 2 || rep.Preparation["auth_warmup"] != 1250 || rep.AuthWarmupOldestValidationAgeMS != nil || rep.Metrics.LogicalHTTPCalls != 0 || rep.Metrics.StartedWorkers != 0 || posts.Load() != 0 {
		t.Fatalf("cancelled report=%+v POST=%d", rep, posts.Load())
	}
	stat, err := os.Stat(path)
	if err != nil || stat.Mode().Perm() != 0600 {
		t.Fatal("report permissions")
	}
	if writeReport(path, &rep) == nil {
		t.Fatal("report overwritten; O_EXCL lost")
	}
	if _, err = os.Stat(path); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(t.TempDir(), "not-cancelled.json")
	handled, _ = reportCancelledPreparation(context.Background(), fresh, 5, 10000, warm, preparation, nil)
	if handled {
		t.Fatal("live workload aborted")
	}
	if _, err = os.Stat(fresh); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("non-cancelled report unexpectedly written")
	}
}

func TestAuthWarmupCLIRejectsBeforeResources(t *testing.T) {
	if os.Getenv("R4_WARMUP_CLI_TEST") == "1" {
		flag.CommandLine = flag.NewFlagSet("warmup-test", flag.ExitOnError)
		os.Args = []string{"warmup-test", "-auth-warmup-concurrency=" + os.Getenv("R4_WARMUP_CLI_VALUE")}
		os.Exit(run())
	}
	for _, value := range []string{"0", "201", "-1"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAuthWarmupCLIRejectsBeforeResources$")
		cmd.Env = append(os.Environ(), "R4_WARMUP_CLI_TEST=1", "R4_WARMUP_CLI_VALUE="+value)
		raw, err := cmd.CombinedOutput()
		exit, ok := err.(*exec.ExitError)
		if !ok || exit.ExitCode() != 2 || !strings.Contains(string(raw), "auth warmup concurrency must be 1..200") {
			t.Fatalf("value=%s output=%s exit=%v", value, raw, err)
		}
	}
}

func TestOverallPassRequiresMeasuredAcceptedP99Below100MS(t *testing.T) {
	for _, tc := range []struct {
		name string
		p99  float64
		pass bool
	}{
		{"below", 99.999, true}, {"equal", 100, false},
		{"above", 161.212, false}, {"missing", 0, false},
		{"negative", -1, false}, {"nan", math.NaN(), false},
		{"infinity", math.Inf(1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Report{HTTPPass: true, WirePeak: 10000, AcceptedP99MS: tc.p99, DB: &DBVerification{Pass: true}}
			if r.overallPass(nil) != tc.pass {
				t.Fatalf("p99=%v pass=%v want=%v", tc.p99, r.overallPass(nil), tc.pass)
			}
			if r.overallPass(errors.New("verification failed")) {
				t.Fatal("latency must not bypass database verification")
			}
		})
	}
}

func TestAuthWarmupAgeAtActualBurstStartFailsExpired(t *testing.T) {
	first := time.Unix(100, 0)
	for _, tc := range []struct {
		age     time.Duration
		expired bool
	}{{30 * time.Second, false}, {30*time.Second + time.Nanosecond, true}} {
		r := Report{HTTPPass: true, WirePeak: 10000, AcceptedP99MS: 1, DB: &DBVerification{Pass: true}}
		r.applyAuthWarmup(AuthWarmupResult{ConfiguredConcurrency: 20, Attempts: 10000, Counts: map[string]int{"200": 10000}, EarliestSuccessfulRequestStart: first}, first.Add(tc.age))
		if r.AuthWarmupConcurrency != 20 || r.AuthWarmupOldestValidationAgeMS == nil || *r.AuthWarmupOldestValidationAgeMS != float64(tc.age)/float64(time.Millisecond) {
			t.Fatal("age/configured concurrency not recorded")
		}
		if (len(r.PreparationWarnings) > 0) != tc.expired || r.overallPass(nil) == tc.expired {
			t.Fatalf("expired=%v report=%+v", tc.expired, r)
		}
	}
	r := Report{HTTPPass: true, WirePeak: 10000, AcceptedP99MS: 1, DB: &DBVerification{Pass: true}}
	r.applyAuthWarmup(AuthWarmupResult{ConfiguredConcurrency: 20, Attempts: 10000, Errors: 1, Counts: map[string]int{"200": 10000}}, first)
	if r.overallPass(nil) || r.AuthWarmupOldestValidationAgeMS != nil {
		t.Fatal("failed/absent warmup pretended warm")
	}
}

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

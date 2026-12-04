// seckill-loadtest measures one authenticated distinct-buyer burst, not sustained QPS.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/frostloom/my-market/tools/internal/r4verify"
)

func main() { os.Exit(run()) }
func run() (code int) {
	base := flag.String("base", "http://127.0.0.1:28090", "private BFF base")
	activity := flag.Uint64("activity", 0, "owned activity id")
	buyers := flag.Int("buyers", 10000, "distinct authenticated buyers")
	concurrency := flag.Int("concurrency", 10000, "configured concurrent HTTP calls")
	authConcurrency := flag.Int("auth-warmup-concurrency", defaultAuthWarmupConcurrency, "BFF authentication warmup workers (1..200)")
	prov := flag.Bool("provision", false, "provision owned private fixtures")
	check := flag.Bool("verify", false, "verify SQL/Redis before cleanup")
	report := flag.String("report", "", "raw JSON evidence path")
	preTCP := flag.Bool("preload", true, "preload one HTTP/1.1 connection per concurrent call")
	transportPrewarm := flag.Bool("transport-prewarm", false, "opt-in per-buyer HTTP transport health prewarm (requires preload)")
	flag.Parse()
	if err := validateTransportPrewarm(*transportPrewarm, *preTCP); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if err := validateAuthWarmupConcurrency(*authConcurrency); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	bffPort := os.Getenv("R4_BFF_PORT")
	if bffPort == "" {
		bffPort = "28090"
	}
	portNumber, portErr := strconv.Atoi(bffPort)
	if portErr != nil || portNumber < 20000 || portNumber > 65535 || *base != "http://127.0.0.1:"+bffPort {
		fmt.Fprintln(os.Stderr, "refusing non-private BFF target")
		return 2
	}
	if !*prov || !*check || *activity == 0 || *buyers != 10000 || *concurrency != 10000 || !strings.HasPrefix(*base, "http://127.0.0.1:") {
		fmt.Fprintln(os.Stderr, "requires private loopback target, -provision -verify, 10000 buyers/concurrency and activity")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	r, e := r4verify.Open(ctx)
	if e != nil {
		fmt.Fprintln(os.Stderr, "verification resources open failed")
		return 2
	}
	defer func() {
		if err := r.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "verification resource close failed")
			code = 2
		}
	}()
	var owner string
	if e = r.SQL.QueryRowContext(ctx, "SELECT owner FROM r4_owned_activities WHERE activity_id=?", *activity).Scan(&owner); e != nil || owner != r4verify.Owner {
		fmt.Fprintln(os.Stderr, "activity ownership check failed")
		return 2
	}
	preparation := map[string]float64{}
	stage := time.Now()
	f, e := provision(ctx, r, *buyers)
	preparation["provision"] = float64(time.Since(stage).Microseconds()) / 1000
	if e != nil {
		fmt.Fprintln(os.Stderr, "provision failed")
		return 2
	}
	defer func() {
		cleanCtx, c := context.WithTimeout(context.Background(), 2*time.Minute)
		defer c()
		if e = f.cleanup(cleanCtx); e != nil {
			fmt.Fprintln(os.Stderr, "owned fixture cleanup failed")
			code = 2
		}
	}()
	fmt.Printf("provisioned run=%s buyers=%d; tokens stay memory-only\n", f.Run, len(f.Buyers))
	stage = time.Now()
	var preparationWarnings []string
	authResult, authError := warmAuthConfigured(ctx, *base, f.Buyers, *authConcurrency)
	if authError != nil {
		preparationWarnings = append(preparationWarnings, "auth warmup: "+authError.Error())
		fmt.Fprintln(os.Stderr, "preparation warning:", authError)
	}
	preparation["auth_warmup"] = float64(time.Since(stage).Microseconds()) / 1000
	// Auth failure alone still permits real POST attempts; cancellation does
	// not. Persist its exact warmup evidence before any early return.
	if handled, exit := reportCancelledPreparation(ctx, *report, *buyers, *concurrency, authResult, preparation, preparationWarnings); handled {
		return exit
	}
	stage = time.Now()
	var pre chan net.Conn
	var warmPool *transportWarmPool
	var warmStats *transportWarmStats
	var transportPrepHeap, transportPrepSys uint64
	var transportPrepGoroutines int
	if *transportPrewarm {
		warmPool, e = prepareTransportPool(ctx, *base, len(f.Buyers))
		if warmPool != nil {
			defer warmPool.close()
			stats := warmPool.snapshot()
			warmStats = &stats
		}
		if e != nil {
			preparationWarnings = append(preparationWarnings, "transport prewarm incomplete or failed")
			fmt.Fprintln(os.Stderr, "preload warning: transport prewarm incomplete or failed")
			warmPool = nil // Non-cancelled failure still runs all buyers, with warning.
		}
		preparation["transport_prewarm"] = float64(time.Since(stage).Microseconds()) / 1000
		var prepMemory runtime.MemStats
		runtime.ReadMemStats(&prepMemory)
		transportPrepHeap, transportPrepSys = prepMemory.HeapAlloc, prepMemory.Sys
		transportPrepGoroutines = runtime.NumGoroutine()
	} else if *preTCP {
		pre, e = preload(ctx, *base, *concurrency)
		// Preload failure is evidence, not permission to skip/downgrade the burst.
		// Closed preloaded sockets fall back to normal bounded dialing below.
		if e != nil {
			preparationWarnings = append(preparationWarnings, "TCP preload: "+e.Error())
			fmt.Fprintln(os.Stderr, "preload warning:", e)
			pre = nil
		}
	}
	if !*transportPrewarm {
		preparation["tcp_preload"] = float64(time.Since(stage).Microseconds()) / 1000
	}
	if warmStats != nil {
		counts := fmt.Sprintf("transport prewarm configured=%d created=%d ready=%d health_attempts=%d health_errors=%d not_started=%d preparation_dials=%d preparation_connections=%d", warmStats.ConfiguredClients, warmStats.CreatedClients, warmStats.ReadyClients, warmStats.HealthAttempts, warmStats.HealthErrors, warmStats.NotStarted, warmStats.PreparationDials, warmStats.PreparationConnections)
		fmt.Println(counts)
		if ctx.Err() != nil {
			// The existing cancelled report has no measured POST lifecycle. Keep
			// exact preparation counts in its warnings, not in preparation_ms.
			preparationWarnings = append(preparationWarnings, counts)
		}
	}
	if ctx.Err() != nil {
		for len(pre) > 0 {
			_ = (<-pre).Close()
		}
		_, exit := reportCancelledPreparation(ctx, *report, *buyers, *concurrency, authResult, preparation, preparationWarnings)
		return exit
	}
	preloaded := len(pre)
	if warmPool != nil {
		preloaded = warmStats.ReadyClients
	}
	var actualBurstStart time.Time
	onStart := func(at time.Time) { actualBurstStart = at }
	var out []Outcome
	var metrics BurstMetrics
	var duration time.Duration
	var spread float64
	if warmPool != nil {
		out, metrics, duration, spread = burstTransportWarm(ctx, *base, *activity, f.Buyers, *concurrency, warmPool, onStart)
	} else {
		out, metrics, duration, spread = burstMeasuredWithStart(ctx, *base, *activity, f.Buyers, *concurrency, pre, onStart)
		metrics.TransportPrewarm = warmStats
	}
	peak, wire := int(metrics.HTTPCallPeak), metrics.WireAttemptPeak
	rep := summarize(out, *buyers, *concurrency, peak, duration, spread)
	rep.Metrics = &metrics
	rep.PreparationWarnings = preparationWarnings
	rep.applyAuthWarmup(authResult, actualBurstStart)
	fmt.Printf("AUTH_WARMUP configured=%d attempts=%d not_started=%d errors=%d counts=%v\n", *authConcurrency, authResult.Attempts, authResult.NotStarted, authResult.Errors, authResult.Counts)
	if rep.AuthWarmupOldestValidationAgeMS != nil {
		fmt.Printf("AUTH_WARMUP oldest_validation_age_at_burst_start_ms=%.3f (conservative request-start age)\n", *rep.AuthWarmupOldestValidationAgeMS)
	}
	for _, warning := range rep.PreparationWarnings {
		fmt.Fprintln(os.Stderr, "preparation warning:", warning)
	}
	rep.Preparation = preparation
	rep.PreloadedConnections = preloaded
	rep.WirePeak = wire
	rep.Environment = environment()
	rep.Environment["transport_prewarm"] = strconv.FormatBool(*transportPrewarm)
	if *transportPrewarm {
		rep.Environment["transport_prewarm_heap_alloc_bytes"] = fmt.Sprint(transportPrepHeap)
		rep.Environment["transport_prewarm_sys_bytes"] = fmt.Sprint(transportPrepSys)
		rep.Environment["transport_prewarm_goroutines"] = fmt.Sprint(transportPrepGoroutines)
	}
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	rep.Environment["go_heap_alloc_bytes"] = fmt.Sprint(memory.HeapAlloc)
	rep.Environment["go_sys_bytes"] = fmt.Sprint(memory.Sys)
	rep.Environment["go_goroutines_after_burst"] = fmt.Sprint(runtime.NumGoroutine())
	rep.DB, e = verify(ctx, r, *activity, out)
	rep.Pass = rep.overallPass(e)
	if e != nil {
		fmt.Fprintln(os.Stderr, "verification failed")
	}
	if err := writeReport(*report, &rep); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	fmt.Printf("counts=%v configured=%d observed_calls=%d observed_wire=%d preloaded=%d spread_ms=%.3f db=%+v PASS=%v\n", rep.Counts, *concurrency, peak, wire, preloaded, spread, rep.DB, rep.Pass)
	if !rep.Pass {
		return 1
	}
	return 0
}
func environment() map[string]string {
	env := map[string]string{"go": runtime.Version(), "os": runtime.GOOS, "cpus": fmt.Sprint(runtime.NumCPU()), "gomaxprocs": fmt.Sprint(runtime.GOMAXPROCS(0)), "workload": "single HTTP/1.1 burst; not sustained capacity"}
	for _, key := range []string{"kern.ipc.somaxconn", "net.inet.ip.portrange.first", "net.inet.ip.portrange.last"} {
		raw, e := exec.Command("sysctl", "-n", key).Output()
		if e != nil {
			env[key] = "unavailable"
		} else {
			env[key] = strings.TrimSpace(string(raw))
		}
	}
	var limit syscall.Rlimit
	if e := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); e == nil {
		env["rlimit_nofile"] = fmt.Sprintf("%d/%d", limit.Cur, limit.Max)
	}
	return env
}

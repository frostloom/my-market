// seckill-loadtest measures one authenticated distinct-buyer burst, not sustained QPS.
package main

import (
	"context"
	"encoding/json"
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
	prov := flag.Bool("provision", false, "provision owned private fixtures")
	check := flag.Bool("verify", false, "verify SQL/Redis before cleanup")
	report := flag.String("report", "", "raw JSON evidence path")
	preTCP := flag.Bool("preload", true, "preload one HTTP/1.1 connection per concurrent call")
	flag.Parse()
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
		fmt.Fprintln(os.Stderr, e)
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
	authCounts, authError := warmAuthMeasured(ctx, *base, f.Buyers)
	if authError != nil {
		preparationWarnings = append(preparationWarnings, "auth warmup: "+authError.Error())
		fmt.Fprintln(os.Stderr, "preparation warning:", authError)
	}
	// Never skip the required 10000 POST attempts after a failed prewarm. Each
	// still presents its real bearer and traverses unchanged production auth.
	if ctx.Err() != nil {
		fmt.Fprintln(os.Stderr, "workload context expired before burst")
		return 2
	}
	preparation["auth_warmup"] = float64(time.Since(stage).Microseconds()) / 1000
	stage = time.Now()
	var pre chan net.Conn
	if *preTCP {
		pre, e = preload(ctx, *base, *concurrency)
		// Preload failure is evidence, not permission to skip/downgrade the burst.
		// Closed preloaded sockets fall back to normal bounded dialing below.
		if e != nil {
			preparationWarnings = append(preparationWarnings, "TCP preload: "+e.Error())
			fmt.Fprintln(os.Stderr, "preload warning:", e)
			pre = nil
		}
	}
	preparation["tcp_preload"] = float64(time.Since(stage).Microseconds()) / 1000
	preloaded := len(pre)
	out, metrics, duration, spread := burstMeasured(ctx, *base, *activity, f.Buyers, *concurrency, pre)
	peak, wire := int(metrics.HTTPCallPeak), metrics.WireAttemptPeak
	rep := summarize(out, *buyers, *concurrency, peak, duration, spread)
	rep.Metrics = &metrics
	rep.AuthWarmupCounts = authCounts
	rep.PreparationWarnings = preparationWarnings
	rep.Preparation = preparation
	rep.PreloadedConnections = preloaded
	rep.WirePeak = wire
	rep.Environment = environment()
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	rep.Environment["go_heap_alloc_bytes"] = fmt.Sprint(memory.HeapAlloc)
	rep.Environment["go_sys_bytes"] = fmt.Sprint(memory.Sys)
	rep.Environment["go_goroutines_after_burst"] = fmt.Sprint(runtime.NumGoroutine())
	rep.DB, e = verify(ctx, r, *activity, out)
	rep.Pass = rep.HTTPPass && len(preparationWarnings) == 0 && wire == 10000 && e == nil && rep.DB != nil && rep.DB.Pass
	if e != nil {
		fmt.Fprintln(os.Stderr, "verification failed:", e)
	}
	var target *os.File = os.Stdout
	if *report != "" {
		target, e = os.OpenFile(*report, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			fmt.Fprintln(os.Stderr, "report create failed")
			return 2
		}
		defer func() {
			if err := target.Close(); err != nil {
				fmt.Fprintln(os.Stderr, "report close failed")
				code = 2
			}
		}()
	}
	enc := json.NewEncoder(target)
	enc.SetIndent("", "  ")
	if e = enc.Encode(rep); e != nil {
		fmt.Fprintln(os.Stderr, "report write failed")
		return 2
	}
	if *report != "" {
		if err := target.Sync(); err != nil {
			fmt.Fprintln(os.Stderr, "report sync failed")
			return 2
		}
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

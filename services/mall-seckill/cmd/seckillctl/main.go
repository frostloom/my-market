// seckillctl uses the API's env-injected SQL/Redis resources, never Kafka/RPC.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
)

type operations interface {
	Warmup(context.Context, redis.Cmdable, uint64, time.Time) (bool, error)
	End(context.Context, redis.Cmdable, uint64, time.Time) error
	Reconcile(context.Context, redis.Cmdable, time.Time, time.Duration) ([]store.Discrepancy, error)
	Status(context.Context, redis.Cmdable, uint64) (*store.ActivityStatus, error)
	ResolveConflict(context.Context, redis.Cmdable, uint64, string, time.Time) (*store.ResolveResult, error)
}
type opener func(context.Context) (operations, redis.Cmdable, func() error, error)

// cutoverOperations is the management capability surface. It is separate from the
// legacy operations so the old subcommands keep their exact resource contract.
type cutoverOperations interface {
	CutoverReport(context.Context, uint64, seckill.LegacyBoundarySource) (*store.CutoverReport, error)
	FreezeLegacy(context.Context, uint64, string, string, time.Time) (*store.LegacyCutoverRow, error)
	ConfirmLegacyDrain(context.Context, uint64, seckill.LegacyBoundarySource) (*store.LegacyCutoverRow, error)
	GetLegacyCutover(context.Context, uint64) (*store.LegacyCutoverRow, error)
}

type cutoverOpener func(context.Context, func(string) string) (cutoverOperations, seckill.LegacyBoundarySource, func() error, error)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	var code int
	switch {
	case isManagedDrainCommand(os.Args[1:]):
		code = runManagedDrainCLI(ctx, os.Args[2:], os.Getenv, openManagedDrainConfigured, os.Stdout, os.Stderr)
	case isCutoverCommand(os.Args[1:]):
		code = runCutoverCLI(ctx, os.Args[1:], os.Getenv, openCutoverConfigured, os.Stdout, os.Stderr)
	case isNormalizeCommand(os.Args[1:]):
		code = runNormalizeCLI(ctx, os.Args[1:], os.Getenv, openNormalizeConfigured, os.Stdout, os.Stderr)
	default:
		code = runCLI(ctx, os.Args[1:], os.Getenv, openConfigured, os.Stdout, os.Stderr)
	}
	stop()
	os.Exit(code)
}

func isCutoverCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "cutover-report", "freeze-legacy", "confirm-drain":
		return true
	}
	return false
}

// runCLI is injectable so tests cannot accidentally issue an operator command
// against configured live resources. Parse/validate before opening anything.
func runCLI(ctx context.Context, args []string, getenv func(string) string, open opener, out, errOut io.Writer) (code int) {
	fail := func(message string) int { _, _ = fmt.Fprintln(errOut, message); return 2 }
	if len(args) == 0 {
		return fail("usage: seckillctl warmup|end|status|resolve-conflict -activity=<id> [-voucher=<v>] | reconcile [-json]")
	}
	command := args[0]
	if command != "warmup" && command != "end" && command != "status" && command != "reconcile" && command != "resolve-conflict" {
		return fail("unknown seckillctl subcommand")
	}
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var activity uint64
	var voucher string
	if command == "reconcile" {
		fs.Bool("json", false, "JSON output (also the default)")
	} else {
		fs.Uint64Var(&activity, "activity", 0, "positive activity id")
		if command == "resolve-conflict" {
			fs.StringVar(&voucher, "voucher", "", "21-char conflicting reservation voucher")
		}
	}
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return fail("invalid subcommand flags")
	}
	if command != "reconcile" && (activity == 0 || activity > 1<<53-1) {
		return fail("activity must be a positive exact integer (<=2^53-1)")
	}
	if command == "resolve-conflict" && !validVoucherShape(voucher) {
		return fail("voucher must be a 21-char M+timestamp+sequence reservation id")
	}
	stale := 5 * time.Minute
	if command == "reconcile" {
		if raw := getenv("SECKILL_RECONCILE_STALE"); raw != "" {
			var err error
			stale, err = time.ParseDuration(raw)
			if err != nil || stale <= 0 {
				return fail("SECKILL_RECONCILE_STALE must be a positive duration")
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	ops, rdb, close, err := open(ctx)
	if err != nil {
		return fail("seckillctl SQL/Redis initialization failed (check configured resources)")
	}
	// Buffer output until all reads, writes and resource closes succeeded. A query
	// failure cannot emit an empty success result or partially valid JSON counts.
	closed := false
	defer func() {
		if !closed {
			if err := close(); err != nil {
				code = fail("seckillctl resource close failed")
			}
		}
	}()
	now := time.Now()
	var result any
	switch command {
	case "warmup":
		var created bool
		created, err = ops.Warmup(ctx, rdb, activity, now)
		result = struct {
			ActivityID uint64 `json:"activity_id"`
			Created    bool   `json:"created"`
		}{activity, created}
	case "end":
		err = ops.End(ctx, rdb, activity, now)
		result = struct {
			ActivityID uint64 `json:"activity_id"`
			Ended      bool   `json:"ended"`
		}{activity, true}
	case "status":
		result, err = ops.Status(ctx, rdb, activity)
	case "resolve-conflict":
		result, err = ops.ResolveConflict(ctx, rdb, activity, voucher, now)
	case "reconcile":
		var differences []store.Discrepancy
		differences, err = ops.Reconcile(ctx, rdb, now, stale)
		if differences == nil {
			differences = make([]store.Discrepancy, 0)
		}
		result = differences
		if len(differences) > 0 {
			code = 1
		}
	}
	if err != nil {
		if errors.Is(err, store.ErrWarmupState) {
			return fail("activity is not warmable (ended, closing, or invalid warmup state)")
		}
		if errors.Is(err, store.ErrEndBlocked) {
			return fail("activity cannot end safely; recovery keys preserved")
		}
		if errors.Is(err, store.ErrNotFound) {
			return fail("activity not found")
		}
		if errors.Is(err, store.ErrPendingMissing) {
			return fail("no pending reservation for that voucher; nothing to compensate")
		}
		if errors.Is(err, store.ErrConflictAmbiguous) {
			return fail("reservation is not a proven deterministic buyer conflict; no mutation performed")
		}
		if errors.Is(err, store.ErrOutboxPayloadConflict) {
			return fail("voucher already has a different compensation intent; no mutation performed")
		}
		return fail("seckillctl operation failed; no success counts available (check SQL/Redis and activity state)")
	}
	closed = true
	if err := close(); err != nil {
		return fail("seckillctl resource close failed")
	}
	if err := json.NewEncoder(out).Encode(result); err != nil {
		return fail("seckillctl output write failed")
	}
	return code
}

func validVoucherShape(v string) bool {
	if len(v) != 21 || v[0] != 'M' {
		return false
	}
	for _, c := range v[1:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	if _, err := time.Parse("20060102150405", v[1:15]); err != nil {
		return false
	}
	return v[15:] != "000000"
}

func openConfigured(ctx context.Context) (operations, redis.Cmdable, func() error, error) {
	dsn := os.Getenv("MARKET_MYSQL_DSN")
	if dsn == "" {
		return nil, nil, nil, errors.New("MARKET_MYSQL_DSN is required")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, nil, nil, errors.New("MARKET_MYSQL_DSN invalid")
	}
	for _, d := range []*time.Duration{&cfg.Timeout, &cfg.ReadTimeout, &cfg.WriteTimeout} {
		if *d <= 0 || *d > 2*time.Second {
			*d = 2 * time.Second
		}
	}
	s, err := store.OpenStore(cfg.FormatDSN())
	if err != nil {
		return nil, nil, nil, errors.New("SQL initialization failed")
	}
	addr := os.Getenv("REDIS_ADDR")
	if addr == "" {
		addr = "127.0.0.1:6379"
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr, Password: os.Getenv("REDIS_PASSWORD"), DialTimeout: 2 * time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, MaxRetries: -1, ContextTimeoutEnabled: true})
	close := func() error { return errors.Join(rdb.Close(), s.Close()) }
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := rdb.Ping(pingCtx).Err(); err != nil {
		return nil, nil, nil, errors.Join(errors.New("redis initialization failed"), close())
	}
	return s, rdb, close, nil
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
)

// Legacy cutover management CLI. Every value is validated purely (no network, no
// SQL, no Redis, no Kafka) BEFORE any resource is opened, so a bad flag/endpoint
// can never mutate the private stack. The default is read-only.
const (
	cutoverOwner       = "task9-020a775-r4-seckill"
	cutoverProject     = "my-market-r4-verify"
	defaultKafkaPort   = "39092"
	requiredKafkaTopic = seckill.LegacyKafkaTopic
)

// cutoverFlags is the parsed, purely validated command intent.
type cutoverFlags struct {
	command   string
	activity  uint64
	cutoverID uint64
	confirm   bool
	owner     string
	operator  string
	reason    string
	sqlDSN    string
	redisAddr string
	kafkaAddr string
}

// parseCutoverArgs parses and validates the cutover subcommand without touching
// any dependency. A returned error always means "refuse before opening".
func parseCutoverArgs(args []string, getenv func(string) string) (*cutoverFlags, error) {
	if len(args) == 0 {
		return nil, errors.New("missing cutover subcommand")
	}
	f := &cutoverFlags{command: args[0]}
	fs := flag.NewFlagSet(f.command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Uint64Var(&f.activity, "activity", 0, "positive activity id")
	fs.Uint64Var(&f.cutoverID, "cutover", 0, "positive cutover row id (confirm-drain)")
	fs.BoolVar(&f.confirm, "confirm", false, "explicit write confirmation")
	fs.StringVar(&f.owner, "owner", "", "private verification owner")
	fs.StringVar(&f.operator, "operator", "", "operator identity (write commands)")
	fs.StringVar(&f.reason, "reason", "", "audit reason (write commands)")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return nil, errors.New("invalid cutover subcommand flags")
	}
	switch f.command {
	case "cutover-report":
		if f.activity == 0 || f.activity > 1<<53-1 {
			return nil, errors.New("activity must be a positive exact integer (<=2^53-1)")
		}
	case "freeze-legacy", "confirm-drain":
		if !f.confirm {
			return nil, errors.New("write command requires -confirm")
		}
		if f.owner != cutoverOwner {
			return nil, errors.New("write command requires the exact private owner")
		}
		if !validOperatorText(f.operator, 128) {
			return nil, errors.New("operator must be 1..128 trimmed printable characters")
		}
		if !validOperatorText(f.reason, 512) {
			return nil, errors.New("reason must be 1..512 trimmed printable characters")
		}
		if f.command == "freeze-legacy" {
			if f.activity == 0 || f.activity > 1<<53-1 {
				return nil, errors.New("activity must be a positive exact integer (<=2^53-1)")
			}
		} else {
			// The plan's operator form is `confirm-drain -activity=id`; an explicit
			// -cutover id is accepted as the precise alternative. Exactly one is
			// required so the target is never ambiguous.
			hasActivity := f.activity != 0
			hasCutover := f.cutoverID != 0
			if hasActivity == hasCutover {
				return nil, errors.New("confirm-drain requires exactly one of -activity or -cutover")
			}
			if hasActivity && f.activity > 1<<53-1 {
				return nil, errors.New("activity must be a positive exact integer (<=2^53-1)")
			}
			if hasCutover && f.cutoverID > 1<<53-1 {
				return nil, errors.New("cutover id must be a positive exact integer (<=2^53-1)")
			}
		}
	default:
		return nil, errors.New("unknown cutover subcommand")
	}
	// Private endpoint validation: loopback high port, no live/default resources.
	f.sqlDSN = getenv("MARKET_MYSQL_DSN")
	if err := validateCutoverSQLDSN(f.sqlDSN); err != nil {
		return nil, err
	}
	f.redisAddr = getenv("REDIS_ADDR")
	if err := validateCutoverRedisAddr(f.redisAddr); err != nil {
		return nil, err
	}
	f.kafkaAddr = getenv("KAFKA_BROKERS")
	if err := validateCutoverKafkaAddr(f.kafkaAddr); err != nil {
		return nil, err
	}
	return f, nil
}

// validateCutoverSQLDSN refuses the live/default endpoints and any non-loopback
// target. The cutover tool only runs against the private high-port schema.
func validateCutoverSQLDSN(dsn string) error {
	if strings.TrimSpace(dsn) == "" {
		return errors.New("MARKET_MYSQL_DSN is required")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return errors.New("MARKET_MYSQL_DSN invalid")
	}
	if cfg.Net != "tcp" {
		return errors.New("MARKET_MYSQL_DSN must use tcp")
	}
	host, portText, err := net.SplitHostPort(cfg.Addr)
	if err != nil {
		return errors.New("MARKET_MYSQL_DSN must be host:port")
	}
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return errors.New("MARKET_MYSQL_DSN must be loopback")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 20000 || port > 65535 {
		return errors.New("MARKET_MYSQL_DSN must use a high private port (>=20000)")
	}
	if port == 3307 {
		return errors.New("MARKET_MYSQL_DSN must not target the original 3307 instance")
	}
	return nil
}

func validateCutoverRedisAddr(addr string) error {
	if strings.TrimSpace(addr) == "" {
		return errors.New("REDIS_ADDR is required")
	}
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("REDIS_ADDR must be host:port")
	}
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return errors.New("REDIS_ADDR must be loopback")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 20000 || port > 65535 {
		return errors.New("REDIS_ADDR must use a high private port (>=20000)")
	}
	if port == 6379 {
		return errors.New("REDIS_ADDR must not target the default 6379 instance")
	}
	return nil
}

func validateCutoverKafkaAddr(brokers string) error {
	parts := strings.Split(brokers, ",")
	if len(parts) != 1 {
		return errors.New("KAFKA_BROKERS must name the single private loopback broker")
	}
	addr := strings.TrimSpace(parts[0])
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("KAFKA_BROKERS must be host:port")
	}
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return errors.New("KAFKA_BROKERS must be loopback")
	}
	if portText != defaultKafkaPort {
		return errors.New("KAFKA_BROKERS must use the private high port " + defaultKafkaPort)
	}
	return nil
}

// validOperatorText mirrors the store's validAdminText rule exactly (valid UTF-8,
// 1..max trimmed runes, no control characters) so a bad value is rejected before
// any resource opens.
func validOperatorText(s string, max int) bool {
	if !utf8.ValidString(s) || strings.TrimSpace(s) != s {
		return false
	}
	n := utf8.RuneCountInString(s)
	if n < 1 || n > max {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// runCutoverCLI is injectable so tests never open a real resource.
func runCutoverCLI(ctx context.Context, args []string, getenv func(string) string, open cutoverOpener, out, errOut io.Writer) (code int) {
	fail := func(message string) int { _, _ = fmt.Fprintln(errOut, message); return 2 }
	flags, err := parseCutoverArgs(args, getenv)
	if err != nil {
		return fail(err.Error())
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	ops, source, close, err := open(ctx, getenv)
	if err != nil {
		return fail("seckillctl cutover initialization failed (check private owner/endpoint)")
	}
	closed := false
	defer func() {
		if !closed {
			if err := close(); err != nil {
				code = fail("seckillctl resource close failed")
			}
		}
	}()
	var result any
	switch flags.command {
	case "cutover-report":
		result, err = ops.CutoverReport(ctx, flags.activity, source)
	case "freeze-legacy":
		result, err = ops.FreezeLegacy(ctx, flags.activity, flags.operator, flags.reason, time.Now())
	case "confirm-drain":
		cutoverID := flags.cutoverID
		if cutoverID == 0 {
			row, readErr := ops.GetLegacyCutover(ctx, flags.activity)
			if readErr != nil {
				err = readErr
				break
			}
			if row == nil {
				err = store.ErrNotFound
				break
			}
			cutoverID = row.ID
		}
		result, err = ops.ConfirmLegacyDrain(ctx, cutoverID, source)
	}
	if err != nil {
		if errors.Is(err, store.ErrLegacyCutoverNotReady) {
			return fail("cutover operation refused: preconditions not met; no success state available")
		}
		if errors.Is(err, store.ErrNotFound) {
			return fail("activity or cutover record not found")
		}
		return fail("cutover operation failed; no success counts available (check SQL/Redis/Kafka)")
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

// openCutoverConfigured opens the private SQL/Redis/Kafka resources AFTER the
// pure endpoint validation already passed. It verifies the private ownership
// markers before any operation and never prints credentials.
func openCutoverConfigured(ctx context.Context, getenv func(string) string) (cutoverOperations, seckill.LegacyBoundarySource, func() error, error) {
	dsn := getenv("MARKET_MYSQL_DSN")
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
	rdb := redis.NewClient(&redis.Options{Addr: getenv("REDIS_ADDR"), Password: getenv("REDIS_PASSWORD"), DialTimeout: 2 * time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, MaxRetries: -1, ContextTimeoutEnabled: true})
	closeFn := func() error { return errors.Join(rdb.Close(), s.Close()) }
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := rdb.Ping(pingCtx).Err(); err != nil {
		return nil, nil, nil, errors.Join(errors.New("Redis initialization failed"), closeFn())
	}
	// Private ownership must be proven BEFORE any cutover operation/DDL.
	if err := verifyCutoverOwnership(ctx, s, rdb); err != nil {
		return nil, nil, nil, errors.Join(err, closeFn())
	}
	// The cutover tool requires the complete read-only cutover layout; a partial
	// or absent table refuses here rather than failing midway through an operation.
	if err := s.ValidateLegacyCutoverSchema(ctx); err != nil {
		return nil, nil, nil, errors.Join(err, closeFn())
	}
	group := getenv("KAFKA_CONSUMER_GROUP")
	if strings.TrimSpace(group) == "" {
		// The established original consumer group default; never a new group.
		group = seckill.LegacyKafkaGroupDefault
	}
	// Install the configured identity BEFORE any freeze/report operation, so the
	// persisted row and the boundary source can never disagree about the group.
	if err := s.SetCutoverKafkaIdentity(requiredKafkaTopic, group); err != nil {
		return nil, nil, nil, errors.Join(err, closeFn())
	}
	source, err := seckill.NewKafkaLegacyBoundarySource(strings.Split(getenv("KAFKA_BROKERS"), ","), requiredKafkaTopic, group)
	if err != nil {
		return nil, nil, nil, errors.Join(err, closeFn())
	}
	s.SetCutoverRedis(rdb)
	return s, source, closeFn, nil
}

// verifyCutoverOwnership requires the SQL ownership marker and Redis owner value
// to match the private project/owner before any mutation.
func verifyCutoverOwnership(ctx context.Context, s *store.Store, rdb redis.Cmdable) error {
	var owner string
	if err := s.DB().WithContext(ctx).Raw("SELECT owner FROM ai_gateway.r4_verification_ownership WHERE project=?", cutoverProject).Scan(&owner).Error; err != nil {
		return errors.New("private SQL ownership marker unavailable")
	}
	if owner != cutoverOwner {
		return errors.New("private SQL ownership marker mismatch")
	}
	value, err := rdb.Get(ctx, "r4:verification:owner").Result()
	if err != nil {
		return errors.New("private Redis ownership marker unavailable")
	}
	if value != cutoverOwner {
		return errors.New("private Redis ownership marker mismatch")
	}
	return nil
}

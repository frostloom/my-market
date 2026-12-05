package main

// normalize.go: Task9b2b seckillctl normalization subcommands.
//
//   normalize-legacy -activity=id -ordinary-price-cent=n -confirm \
//       -owner=task9-020a775-r4-seckill -operator=... -reason=...
//       Explicitly confirms the ordinary price (phase1 → phase2) and runs one
//       bounded normalization batch page through the internal order RPC.
//
// Every value is validated PURELY (no SQL/Redis/Kafka/RPC) before any resource is
// opened, exactly like the Task9b2a cutover commands. The order RPC address comes
// from ORDER_ADDR and is validated as a private high-port loopback target; the
// control token comes from the ignored env, never a CLI flag.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/frostloom/my-market/libs/go/servicecall"
	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"github.com/frostloom/my-market/gen/go/commerce"
)

// normalizeFlags is the parsed, purely validated normalize command intent.
type normalizeFlags struct {
	activity     uint64
	priceCent    uint64
	confirm      bool
	owner        string
	operator     string
	reason       string
	limit        int
	sqlDSN       string
	redisAddr    string
	orderAddr    string
	controlToken string
}

// parseNormalizeArgs parses and validates the normalize-legacy subcommand without
// touching any dependency. A returned error always means "refuse before opening".
func parseNormalizeArgs(args []string, getenv func(string) string) (*normalizeFlags, error) {
	if len(args) == 0 || args[0] != "normalize-legacy" {
		return nil, errors.New("missing normalize-legacy subcommand")
	}
	f := &normalizeFlags{}
	fs := flag.NewFlagSet("normalize-legacy", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Uint64Var(&f.activity, "activity", 0, "positive activity id")
	fs.Uint64Var(&f.priceCent, "ordinary-price-cent", 0, "confirmed ordinary price in cents")
	fs.BoolVar(&f.confirm, "confirm", false, "explicit write confirmation")
	fs.StringVar(&f.owner, "owner", "", "private verification owner")
	fs.StringVar(&f.operator, "operator", "", "operator identity")
	fs.StringVar(&f.reason, "reason", "", "audit reason")
	fs.IntVar(&f.limit, "limit", store.NormalizeBatchLimit, "batch page size (1..100)")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return nil, errors.New("invalid normalize-legacy flags")
	}
	if !f.confirm {
		return nil, errors.New("normalize-legacy requires -confirm")
	}
	if f.owner != store.LegacyNormalizeOwner {
		return nil, errors.New("normalize-legacy requires the exact private owner")
	}
	if !validOperatorText(f.operator, 128) {
		return nil, errors.New("operator must be 1..128 trimmed printable characters")
	}
	if !validOperatorText(f.reason, 512) {
		return nil, errors.New("reason must be 1..512 trimmed printable characters")
	}
	if f.activity == 0 || f.activity > 1<<53-1 {
		return nil, errors.New("activity must be a positive exact integer (<=2^53-1)")
	}
	if f.priceCent == 0 || f.priceCent > 99999999999999 {
		return nil, errors.New("ordinary price must be a positive bounded integer")
	}
	if f.limit < 1 || f.limit > store.NormalizeBatchLimit {
		return nil, errors.New("limit must be 1..100")
	}
	// Private endpoint validation: reuse the cutover SQL/Redis/Kafka rules.
	f.sqlDSN = getenv("MARKET_MYSQL_DSN")
	if err := validateCutoverSQLDSN(f.sqlDSN); err != nil {
		return nil, err
	}
	f.redisAddr = getenv("REDIS_ADDR")
	if err := validateCutoverRedisAddr(f.redisAddr); err != nil {
		return nil, err
	}
	f.orderAddr = getenv("ORDER_ADDR")
	if err := validateNormalizeOrderAddr(f.orderAddr); err != nil {
		return nil, err
	}
	f.controlToken = getenv("CONTROL_PLANE_TOKEN")
	if strings.TrimSpace(f.controlToken) == "" || strings.ContainsAny(f.controlToken, " \t\r\n") {
		return nil, errors.New("CONTROL_PLANE_TOKEN is required and must not contain whitespace")
	}
	return f, nil
}

// validateNormalizeOrderAddr requires a single loopback high-port order target.
func validateNormalizeOrderAddr(addr string) error {
	if strings.TrimSpace(addr) == "" {
		return errors.New("ORDER_ADDR is required")
	}
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("ORDER_ADDR must be host:port")
	}
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return errors.New("ORDER_ADDR must be loopback")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 20000 || port > 65535 {
		return errors.New("ORDER_ADDR must use a high private port (>=20000)")
	}
	// The original dev stack's Kafka broker (29092) and the in-container order
	// gRPC port (9112) are never the private order target.
	if port == 29092 || port == 9112 {
		return errors.New("ORDER_ADDR must not target the original 29092/9112 endpoints")
	}
	return nil
}

// normalizeOperations is the store capability the CLI drives.
type normalizeOperations interface {
	ConfirmLegacyOrdinaryPrice(context.Context, uint64, uint64, string, string, string) (*store.LegacyCutoverRow, error)
	NormalizeLegacyBatch(context.Context, uint64, store.NormalizeClient, int) (*store.LegacyNormalizeReport, error)
	GetLegacyCutover(context.Context, uint64) (*store.LegacyCutoverRow, error)
}

type normalizeOpener func(context.Context, func(string) string) (normalizeOperations, store.NormalizeClient, func() error, error)

// runNormalizeCLI is injectable so tests never open a real resource.
func runNormalizeCLI(ctx context.Context, args []string, getenv func(string) string, open normalizeOpener, out, errOut io.Writer) (code int) {
	fail := func(message string) int { _, _ = fmt.Fprintln(errOut, message); return 2 }
	flags, err := parseNormalizeArgs(args, getenv)
	if err != nil {
		return fail(err.Error())
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	ops, client, close, err := open(ctx, getenv)
	if err != nil {
		return fail("seckillctl normalize initialization failed (check private owner/endpoint)")
	}
	closed := false
	defer func() {
		if !closed {
			if err := close(); err != nil {
				code = fail("seckillctl resource close failed")
			}
		}
	}()
	// 1) Explicit ordinary-price confirmation (idempotent for the same price).
	if _, err := ops.ConfirmLegacyOrdinaryPrice(ctx, flags.activity, flags.priceCent, flags.owner, flags.operator, flags.reason); err != nil {
		return normalizeFail(fail, err)
	}
	// 2) One bounded normalization batch page.
	report, err := ops.NormalizeLegacyBatch(ctx, flags.activity, client, flags.limit)
	if err != nil {
		return normalizeFail(fail, err)
	}
	closed = true
	if err := close(); err != nil {
		return fail("seckillctl resource close failed")
	}
	if err := json.NewEncoder(out).Encode(report); err != nil {
		return fail("seckillctl output write failed")
	}
	return code
}

// normalizeFail maps a store refusal to a bounded, secret-free message.
func normalizeFail(fail func(string) int, err error) int {
	if errors.Is(err, store.ErrLegacyNormalizeNotReady) {
		return fail("normalize operation refused: preconditions not met; no success state available")
	}
	if errors.Is(err, store.ErrLegacyCutoverNotReady) {
		return fail("normalize operation refused: cutover preconditions not met")
	}
	if errors.Is(err, store.ErrNotFound) {
		return fail("activity or cutover record not found")
	}
	return fail("normalize operation failed; no success counts available (check SQL/Redis/order RPC)")
}

// openNormalizeConfigured opens the private SQL/Redis/order-RPC resources AFTER
// the pure endpoint validation passed. It verifies the private ownership markers
// and the cutover layout before any operation.
func openNormalizeConfigured(ctx context.Context, getenv func(string) string) (normalizeOperations, store.NormalizeClient, func() error, error) {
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
	// The order RPC dials with the exact private control token; a fresh connection
	// per run is bounded and closed with the other resources.
	conn, err := dialNormalizeOrders(getenv("ORDER_ADDR"), getenv("CONTROL_PLANE_TOKEN"))
	if err != nil {
		return nil, nil, nil, errors.Join(err, errors.New("order RPC initialization failed"), rdb.Close(), s.Close())
	}
	closeFn := func() error { return errors.Join(conn.Close(), rdb.Close(), s.Close()) }
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := rdb.Ping(pingCtx).Err(); err != nil {
		return nil, nil, nil, errors.Join(errors.New("Redis initialization failed"), closeFn())
	}
	if err := verifyCutoverOwnership(ctx, s, rdb); err != nil {
		return nil, nil, nil, errors.Join(err, closeFn())
	}
	if err := s.ValidateLegacyCutoverSchema(ctx); err != nil {
		return nil, nil, nil, errors.Join(err, closeFn())
	}
	s.SetCutoverRedis(rdb)
	return s, mallv1.NewOrderServiceClient(conn), closeFn, nil
}

// dialNormalizeOrders builds the internal order client. Every unary call carries
// EXACTLY one control token (Set, not AppendTo), so an ambiguous caller metadata
// value is replaced rather than duplicated.
func dialNormalizeOrders(addr, token string) (*grpc.ClientConn, error) {
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("CONTROL_PLANE_TOKEN is required")
	}
	// The order service verifies the realm token on every business call; the
	// control token is a second, separate fence.
	service, err := servicecall.FromEnv(os.Getenv)
	if err != nil {
		return nil, err
	}
	return grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithChainUnaryInterceptor(service.UnaryClientInterceptor(), func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
			md, _ := metadata.FromOutgoingContext(ctx)
			md = md.Copy()
			md.Set(controlplane.MetadataKey, token)
			return invoke(metadata.NewOutgoingContext(ctx, md), method, req, reply, cc, opts...)
		}))
}

// isNormalizeCommand reports whether the args name the normalize subcommand.
func isNormalizeCommand(args []string) bool {
	return len(args) > 0 && args[0] == "normalize-legacy"
}

// Package storetest provides the sole isolated MySQL/Redis fixture for seckill tests.
package storetest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
)

// FakeOrderState implements the existing authority boundary without live RPCs.
type FakeOrderState struct {
	ExpireFn func(context.Context, *mallv1.ExpireSeckillOrderReq) (*mallv1.ExpireSeckillOrderReply, error)
	StateFn  func(context.Context, *mallv1.GetSeckillOrderStateReq) (*mallv1.SeckillOrderStateReply, error)
	CreateFn func(context.Context, *mallv1.CreateSeckillOrderReq) (*mallv1.OrderReply, error)
}

func (f *FakeOrderState) ExpireSeckillOrder(ctx context.Context, req *mallv1.ExpireSeckillOrderReq, _ ...grpc.CallOption) (*mallv1.ExpireSeckillOrderReply, error) {
	if f.ExpireFn != nil {
		return f.ExpireFn(ctx, req)
	}
	return &mallv1.ExpireSeckillOrderReply{Expired: true, Status: "closed", ClosedReason: "timeout"}, nil
}
func (f *FakeOrderState) GetSeckillOrderState(ctx context.Context, req *mallv1.GetSeckillOrderStateReq, _ ...grpc.CallOption) (*mallv1.SeckillOrderStateReply, error) {
	if f.StateFn != nil {
		return f.StateFn(ctx, req)
	}
	return &mallv1.SeckillOrderStateReply{Exists: true, Kind: 3, Status: "created"}, nil
}
func (f *FakeOrderState) CreateSeckillOrder(ctx context.Context, req *mallv1.CreateSeckillOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
	if f.CreateFn != nil {
		return f.CreateFn(ctx, req)
	}
	return &mallv1.OrderReply{OrderNo: req.Voucher}, nil
}

var _ store.OrderStateClient = (*FakeOrderState)(nil)

type fixture struct {
	redis  *miniredis.Miniredis
	schema string
	store  *store.Store
}

var owned sync.Map // *redis.Client -> fixture
var schemaName = regexp.MustCompile(`^market_test_[0-9a-f]{32}$`)

// VerificationProject/VerificationOwner are the private-stack ownership marker
// this fixture requires before it creates any schema. They mirror
// scripts/r4-verification-bootstrap.sql; a mismatch fails closed.
const (
	VerificationProject = "my-market-r4-verify"
	VerificationOwner   = "task9-020a775-r4-seckill"
)

// TestAdminOpen is the connector seam used after validation. Tests replace it to
// prove the boundary refuses before any connection is attempted.
var TestAdminOpen = func(dsn string) (*sql.DB, error) { return sql.Open("mysql", dsn) }

// ValidateTestDSN is the pure resource boundary: it never connects. It requires
// an explicit loopback TCP endpoint on a high port (>=20000) whose target is the
// admin schema (empty DBName) or this fixture's own random market_test_<32hex>.
// The default 3307 endpoint, the live `market` schema and any remote/named
// target are refused so a missing/incorrect env can never touch the original
// instance.
func ValidateTestDSN(endpoint string) error {
	if strings.TrimSpace(endpoint) == "" {
		return errors.New("SECKILL_TEST_MYSQL_DSN is required (no default endpoint)")
	}
	cfg, err := mysql.ParseDSN(endpoint)
	if err != nil {
		return errors.New("SECKILL_TEST_MYSQL_DSN is not a valid DSN")
	}
	if cfg.Net != "tcp" {
		return errors.New("SECKILL_TEST_MYSQL_DSN must use tcp")
	}
	host, portText, err := net.SplitHostPort(cfg.Addr)
	if err != nil {
		return errors.New("SECKILL_TEST_MYSQL_DSN must be host:port")
	}
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return errors.New("SECKILL_TEST_MYSQL_DSN must be loopback")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 20000 || port > 65535 {
		return errors.New("SECKILL_TEST_MYSQL_DSN must use a high private port (>=20000)")
	}
	if cfg.DBName == "market" || cfg.DBName == "ai_gateway" {
		return errors.New("SECKILL_TEST_MYSQL_DSN must not target a live schema")
	}
	if cfg.DBName != "" && !schemaName.MatchString(cfg.DBName) {
		return errors.New("SECKILL_TEST_MYSQL_DSN DBName must be empty or an owned market_test_<32hex>")
	}
	return nil
}

// CheckTestEndpoint validates the endpoint first (no connection) and only then
// opens the admin connection, pings it and verifies the private ownership marker
// BEFORE any schema is created. A bad endpoint therefore never reaches the
// network, and a reachable but unowned server is refused.
func CheckTestEndpoint(ctx context.Context, endpoint string, open func(string) (*sql.DB, error)) (*sql.DB, error) {
	if err := ValidateTestDSN(endpoint); err != nil {
		return nil, err
	}
	cfg, err := mysql.ParseDSN(endpoint)
	if err != nil {
		return nil, errors.New("SECKILL_TEST_MYSQL_DSN is not a valid DSN")
	}
	cfg.DBName = ""
	cfg.MultiStatements = true
	cfg.ParseTime = true
	cfg.Loc = time.Local
	cfg.Timeout = 2 * time.Second
	cfg.ReadTimeout = 5 * time.Second
	cfg.WriteTimeout = 5 * time.Second
	if open == nil {
		open = TestAdminOpen
	}
	admin, err := open(cfg.FormatDSN())
	if err != nil {
		return nil, err
	}
	if err := admin.PingContext(ctx); err != nil {
		_ = admin.Close()
		return nil, err
	}
	var owner string
	if err := admin.QueryRowContext(ctx, "SELECT owner FROM ai_gateway.r4_verification_ownership WHERE project=?", VerificationProject).Scan(&owner); err != nil {
		_ = admin.Close()
		return nil, errors.New("private verification ownership marker unavailable")
	}
	if owner != VerificationOwner {
		_ = admin.Close()
		return nil, errors.New("private verification ownership marker mismatch")
	}
	return admin, nil
}

// New provisions a collision-resistant disposable schema and a private Redis server.
// It requires an explicit private endpoint (SECKILL_TEST_MYSQL_DSN) and verifies
// the ownership marker before any connection or DDL. A missing env is skipped
// without connecting; an invalid/unowned endpoint fails closed.
func New(t *testing.T) (*store.Store, *redis.Client, func()) {
	t.Helper()
	endpoint := os.Getenv("SECKILL_TEST_MYSQL_DSN")
	if strings.TrimSpace(endpoint) == "" {
		t.Skip("SECKILL_TEST_MYSQL_DSN not set: private SQL fixture disabled (no default endpoint)")
	}
	if err := ValidateTestDSN(endpoint); err != nil {
		t.Fatalf("SECKILL_TEST_MYSQL_DSN refused before connecting: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	admin, err := CheckTestEndpoint(ctx, endpoint, TestAdminOpen)
	cancel()
	if err != nil {
		var network *net.OpError
		if errors.As(err, &network) || errors.Is(err, context.DeadlineExceeded) {
			t.Skipf("private MySQL unreachable (infrastructure): %v", err)
		}
		t.Fatalf("private SQL preflight: %v", err)
	}
	cfg, err := mysql.ParseDSN(endpoint)
	if err != nil {
		t.Fatal("invalid test SQL DSN")
	}
	cfg.DBName = ""
	cfg.MultiStatements = true
	cfg.ParseTime = true
	cfg.Loc = time.Local
	cfg.Timeout = 2 * time.Second
	cfg.ReadTimeout = 5 * time.Second
	cfg.WriteTimeout = 5 * time.Second
	t.Cleanup(func() {
		if err := admin.Close(); err != nil {
			t.Errorf("close admin: %v", err)
		}
	})
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatalf("start private Redis: %v", err)
	}
	t.Cleanup(mr.Close)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), DialTimeout: 2 * time.Second})
	var redisOnce sync.Once
	closeRedis := func() {
		redisOnce.Do(func() {
			owned.Delete(rdb)
			if err := rdb.Close(); err != nil {
				t.Errorf("close Redis: %v", err)
			}
			mr.Close()
		})
	}
	t.Cleanup(closeRedis)
	ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
	err = rdb.Ping(ctx).Err()
	cancel()
	if err != nil {
		t.Fatalf("private Redis preflight: %v", err)
	}
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "market_test_" + hex.EncodeToString(suffix[:])
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate authoritative schema")
	}
	ddl, err := os.ReadFile(filepath.Join(filepath.Dir(file), "../../../../../docs/spec/db-schema.sql"))
	if err != nil {
		t.Fatal(err)
	}
	// Replace only the explicit CREATE DATABASE and USE identifiers, never arbitrary text.
	text := string(ddl)
	for _, identifier := range []string{"CREATE DATABASE IF NOT EXISTS `market`", "USE `market`"} {
		if strings.Count(text, identifier) != 1 {
			t.Fatalf("missing/ambiguous database identifier %q", identifier)
		}
		text = strings.Replace(text, identifier, strings.Replace(identifier, "`market`", "`"+name+"`", 1), 1)
	}
	var s *store.Store
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			closeRedis()
			if s != nil {
				if err := s.Close(); err != nil {
					t.Errorf("close store: %v", err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := admin.ExecContext(ctx, "DROP DATABASE IF EXISTS `"+name+"`"); err != nil {
				t.Errorf("drop owned schema %s: %v", name, err)
			}
		})
	}
	t.Cleanup(cleanup)
	ctx, cancel = context.WithTimeout(context.Background(), 15*time.Second)
	_, err = admin.ExecContext(ctx, text)
	cancel()
	if err != nil {
		t.Fatalf("bootstrap owned schema: %v", err)
	}
	cfg.DBName = name
	s, err = store.OpenStore(cfg.FormatDSN())
	if err != nil {
		t.Fatalf("open bootstrapped store: %v", err)
	}
	owned.Store(rdb, fixture{redis: mr, schema: name, store: s})
	// The returned cleanup is safe to call before t.Cleanup; all resources remain owned.
	return s, rdb, cleanup
}

// SeedActivity upserts the canonical test goods then inserts an online activity.
func SeedActivity(t *testing.T, s *store.Store, total, sold int32) uint64 {
	t.Helper()
	if err := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,on_sale,stock,limited) VALUES (9113,1,0,'seckill test',100,1,1000,0) ON DUPLICATE KEY UPDATE type=1,on_sale=1,stock=1000,limited=0").Error; err != nil {
		t.Fatal(err)
	}
	row := store.ActivityRow{GoodsID: 9113, PriceCent: 100, TotalStock: total, SoldStock: sold, StartAt: time.Now().Add(-time.Hour), EndAt: time.Now().Add(time.Hour), Status: 2}
	if err := s.DB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row.ID
}

// SeedWarmActivity inserts a draft activity for the shared test goods and warms
// it, returning its id. SeedActivity inserts status=2 rows that Warmup rejects,
// so this helper seeds its own draft rather than reusing it.
func SeedWarmActivity(t *testing.T, s *store.Store, rdb *redis.Client, total int32) uint64 {
	t.Helper()
	if err := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,on_sale,stock,limited) VALUES (9113,1,0,'seckill test',100,1,1000,0) ON DUPLICATE KEY UPDATE type=1,on_sale=1,stock=1000,limited=0").Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	row := store.ActivityRow{GoodsID: 9113, PriceCent: 100, TotalStock: total, StartAt: now.Add(-time.Minute), EndAt: now.Add(time.Hour), Status: 1}
	if err := s.DB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	if rdb == nil {
		return row.ID
	}
	if _, err := s.Warmup(context.Background(), rdb, row.ID, now); err != nil {
		t.Fatalf("warm seeded activity: %v", err)
	}
	return row.ID
}

// Clean resets only a New-owned schema and its private Redis server.
func Clean(t *testing.T, s *store.Store, rdb *redis.Client) {
	t.Helper()
	var name string
	if err := s.DB().Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
		t.Fatal(err)
	}
	if !schemaName.MatchString(name) {
		t.Fatalf("refuse cleanup of unowned schema %q", name)
	}
	mr, ok := owned.Load(rdb)
	if !ok {
		t.Fatal("refuse cleanup of unowned Redis client")
	}
	f := mr.(fixture)
	if f.store != s || f.schema != name {
		t.Fatal("refuse cleanup of mismatched owned fixture")
	}
	for _, table := range []string{"seckill_outbox", "seckill_orders", "seckill_activities", "mall_order_items", "mall_orders"} {
		if err := s.DB().Exec("DELETE FROM `" + table + "`").Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DB().Exec("DELETE FROM goods WHERE id=9113").Error; err != nil {
		t.Fatal(err)
	}
	// Direct deletion in our miniredis instance; no shared Redis SCAN or FLUSHDB.
	private := f.redis
	for _, key := range private.Keys() {
		private.Del(key)
	}
}

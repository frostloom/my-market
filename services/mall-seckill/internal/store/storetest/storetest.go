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

// New provisions a collision-resistant disposable schema and a private Redis server.
// Only an unreachable MySQL endpoint skips; authentication and all DDL errors fail.
func New(t *testing.T) (*store.Store, *redis.Client, func()) {
	t.Helper()
	// Task9 private verification override; default fixture behavior is unchanged.
	endpoint := os.Getenv("SECKILL_TEST_MYSQL_DSN")
	if endpoint == "" {
		endpoint = "root:root@tcp(127.0.0.1:3307)/?charset=utf8mb4&parseTime=true"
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
	admin, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := admin.Close(); err != nil {
			t.Errorf("close admin: %v", err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	err = admin.PingContext(ctx)
	cancel()
	if err != nil {
		var network *net.OpError
		if errors.As(err, &network) || errors.Is(err, context.DeadlineExceeded) {
			t.Skipf("MySQL unreachable (infrastructure): %v", err)
		}
		t.Fatalf("MySQL preflight: %v", err)
	}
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

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	mysqldrv "github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// fix2Fixture provisions a private random schema and miniredis-free Redis client
// from the environment, mirroring the storetest seam without an import cycle.
func fix2Fixture(t *testing.T) (*Store, *redis.Client, func()) {
	t.Helper()
	dsn := os.Getenv("SECKILL_TEST_MYSQL_DSN")
	if dsn == "" {
		dsn = "root:root@tcp(127.0.0.1:3307)/?parseTime=true"
	}
	cfg, err := mysqldrv.ParseDSN(dsn)
	if err != nil {
		t.Fatal("invalid test DSN")
	}
	cfg.DBName = ""
	cfg.MultiStatements = true
	cfg.ParseTime = true
	admin, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "market_test_" + hex.EncodeToString(suffix[:])
	raw, err := os.ReadFile(filepath.Join("../../../../docs/spec/db-schema.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(strings.ReplaceAll(string(raw), "`market`", "`"+name+"`")); err != nil {
		t.Fatal(err)
	}
	cfg.DBName = name
	db, err := gorm.Open(mysql.New(mysql.Config{DSN: cfg.FormatDSN()}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{db: db}
	// Owned Redis: a private miniredis-like server is unavailable here, so use the
	// same private Redis the launcher owns (never a live shared instance).
	rdb := redis.NewClient(&redis.Options{Addr: os.Getenv("R4_TEST_REDIS_ADDR"), DialTimeout: 2 * time.Second})
	if os.Getenv("R4_TEST_REDIS_ADDR") == "" {
		t.Skip("R4_TEST_REDIS_ADDR not set (opt-in owned Redis)")
	}
	cleanup := func() {
		_ = rdb.Close()
		pool, _ := db.DB()
		if pool != nil {
			_ = pool.Close()
		}
		_, _ = admin.Exec("DROP DATABASE IF EXISTS `" + name + "`")
		_ = admin.Close()
	}
	return s, rdb, cleanup
}

// resetManagedKeys deletes exactly this activity's six managed keys so a shared
// owned Redis never leaks state between runs (activity ids restart per schema).
func resetManagedKeys(t *testing.T, r *redis.Client, id uint64) {
	t.Helper()
	keys := []string{seckill.StockKey(id), seckill.BuyerKey(id), seckill.MetaKey(id), seckill.PendingKey(id), seckill.RestockKey(id), seckill.ClosedKey(id)}
	del := func() { _ = r.Del(context.Background(), keys...).Err() }
	del()
	t.Cleanup(del)
}

func seedPromotion(t *testing.T, s *Store, goodsID uint64, typ, limited, stock int, quantity int32) *ActivityRow {
	t.Helper()
	if err := s.db.Exec("INSERT INTO goods (id,type,category_id,name,price_cent,orig_price_cent,face_value_cent,bonus_cent,stock,limited,on_sale) VALUES (?,?,0,'promotion',100,999,200,10,?,?,1)", goodsID, typ, stock, limited).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	row, err := s.ConfigurePromotion(context.Background(), goodsID, 0, PromotionConfig{SeckillPriceCent: 90, Quantity: quantity, StartAt: now.Add(-time.Minute), EndAt: now.Add(time.Hour)}, "merchant")
	if err != nil {
		t.Fatalf("configure: %v", err)
	}
	return row
}

func goodsStock(t *testing.T, s *Store, id uint64) int {
	t.Helper()
	var stock int
	if err := s.db.Table("goods").Select("stock").Where("id=?", id).Scan(&stock).Error; err != nil {
		t.Fatal(err)
	}
	return stock
}

// seedStopReturns inserts n distinct terminal returns for an allocation and bumps
// the allocation's returned counter/version to match.
func seedStopReturns(t *testing.T, s *Store, allocationID uint64, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if err := s.DB().Exec("INSERT INTO mall_inventory_returns (allocation_id,return_key,kind,quantity,destination,version,created_at_ms) VALUES (?,?,1,1,'unlimited',1,1)", allocationID, fmt.Sprintf("unit-%06d", i)).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DB().Exec("UPDATE mall_inventory_allocations SET returned=returned+?, version=version+1 WHERE id=?", n, allocationID).Error; err != nil {
		t.Fatal(err)
	}
}

// TestTask5bVerifyStopLedgerPagesAndBudgets proves the stopped-replay ledger walk
// is bounded: it must page by id (LIMIT) and reject a budget overflow rather than
// loading every return under the locks.
func TestTask5bVerifyStopLedgerPagesAndBudgets(t *testing.T) {
	s, r, clean := fix2Fixture(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9620, 1, 0, 300, 250)
	s.SetPromotionRedis(r)
	resetManagedKeys(t, r, row.ID)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	var allocation AllocationRow
	if err := s.DB().Where("activity_id=?", row.ID).Take(&allocation).Error; err != nil {
		t.Fatal(err)
	}
	seedStopReturns(t, s, allocation.ID, 130)
	// Capture the return-ledger SQL issued through the real stopped-replay path.
	var captured []string
	if err := s.DB().Callback().Query().After("gorm:query").Register("fix2:ledger", func(tx *gorm.DB) {
		q := tx.Statement.SQL.String()
		if strings.Contains(q, "mall_inventory_returns") {
			captured = append(captured, q)
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer s.DB().Callback().Query().Remove("fix2:ledger")
	// Mark the activity stopped directly so the replay path (verifyStopLedger) runs.
	if err := s.DB().Exec("UPDATE seckill_activities SET promotion_state=3,status=3,promotion_version=2 WHERE id=?", row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Where("id=?", allocation.ID).Take(&allocation).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.StopPromotion(ctx, row.ID, 1, time.Now()); err != nil {
		t.Fatalf("replay stop: %v", err)
	}
	var paged bool
	for _, q := range captured {
		if strings.Contains(q, "mall_inventory_returns") && strings.Contains(q, "LIMIT") && strings.Contains(q, "id>?") {
			paged = true
		}
	}
	if !paged {
		t.Fatalf("stopped-replay ledger not paged: %v", captured)
	}
	// The shared budget branch rejects an overflow without touching inventory.
	err := s.DB().Transaction(func(tx *gorm.DB) error {
		return verifyStopLedgerBudget(ctx, tx, &allocation, 10, 100)
	})
	if !errors.Is(err, ErrPromotionRecoveryBlocked) || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("budget overflow not rejected: %v", err)
	}
}

// TestTask5bStopRetryAfterRepairSucceedsOnce proves a state4 stop converges after
// the exact owned corruption is repaired: same D/version fence, unused returned
// exactly once, keys retained, and no repeated pool return.
func TestTask5bStopRetryAfterRepairSucceedsOnce(t *testing.T) {
	s, r, clean := fix2Fixture(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9621, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	resetManagedKeys(t, r, row.ID)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	stopAt := time.Now().Truncate(time.Millisecond)
	if err := r.Set(ctx, seckill.StockKey(row.ID), "corrupt", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.StopPromotion(ctx, row.ID, 1, stopAt); !errors.Is(err, ErrPromotionRecoveryBlocked) {
		t.Fatalf("first stop err=%v", err)
	}
	blocked, _ := s.GetActivity(ctx, row.ID)
	if blocked.PromotionState != 4 || blocked.StopAtMs == 0 {
		t.Fatalf("not state4: %+v", blocked)
	}
	// Repair the exact owned key: restore the correct remaining stock (7 = total).
	if err := r.Set(ctx, seckill.StockKey(row.ID), "7", 0).Err(); err != nil {
		t.Fatal(err)
	}
	later := stopAt.Add(5 * time.Minute)
	if err := s.StopPromotion(ctx, row.ID, 1, later); err != nil {
		t.Fatalf("retry stop: %v", err)
	}
	stopped, _ := s.GetActivity(ctx, row.ID)
	if stopped.PromotionState != 3 || stopped.StopAtMs != blocked.StopAtMs || stopped.PromotionVersion != blocked.PromotionVersion {
		t.Fatalf("retry drifted: blocked=%+v stopped=%+v", blocked, stopped)
	}
	// Unused 7 returned exactly once, goods stock 13+7=20.
	if got := goodsStock(t, s, 9621); got != 20 {
		t.Fatalf("retry stock=%d", got)
	}
	var returns int64
	s.DB().Table("mall_inventory_returns").Where("kind=2").Count(&returns)
	if returns != 1 {
		t.Fatalf("retry stop ledger=%d", returns)
	}
	// Keys are retained (closing is not End/DEL), and a repeated stop is a no-op.
	if r.Exists(ctx, seckill.MetaKey(row.ID)).Val() != 1 {
		t.Fatal("retry dropped recovery keys")
	}
	if err := s.StopPromotion(ctx, row.ID, 1, later.Add(time.Minute)); err != nil {
		t.Fatalf("repeat stop: %v", err)
	}
	if got := goodsStock(t, s, 9621); got != 20 {
		t.Fatalf("repeat stop double-returned stock=%d", got)
	}
}

// TestTask5bEndRefusesState4BeforeAnyMutation proves legacy End cannot close or
// drop a recovery_blocked managed activity: it returns ErrEndBlocked before the
// gate CAS/drop and mutates no key.
func TestTask5bEndRefusesState4BeforeAnyMutation(t *testing.T) {
	s, r, clean := fix2Fixture(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9622, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	resetManagedKeys(t, r, row.ID)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.Set(ctx, seckill.StockKey(row.ID), "corrupt", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.StopPromotion(ctx, row.ID, 1, time.Now()); !errors.Is(err, ErrPromotionRecoveryBlocked) {
		t.Fatalf("blocked stop err=%v", err)
	}
	before := r.HGet(ctx, seckill.MetaKey(row.ID), "status").Val()
	if err := s.End(ctx, r, row.ID, time.Now()); !errors.Is(err, ErrEndBlocked) {
		t.Fatalf("End accepted state4: %v", err)
	}
	// No key was dropped and the gate status is unchanged (still closed 3).
	if r.Exists(ctx, seckill.MetaKey(row.ID)).Val() != 1 || r.Exists(ctx, seckill.StockKey(row.ID)).Val() != 1 {
		t.Fatal("End dropped state4 keys")
	}
	if got := r.HGet(ctx, seckill.MetaKey(row.ID), "status").Val(); got != before {
		t.Fatalf("End mutated gate status %q→%q", before, got)
	}
	if got := goodsStock(t, s, 9622); got != 13 {
		t.Fatalf("End mutated stock=%d", got)
	}
}

// TestTask5bReconcileClassifiesState4 proves reconcile reports a blocked stop as
// recovery_blocked, never the destructive "ended_state / verified End" advice.
func TestTask5bReconcileClassifiesState4(t *testing.T) {
	s, r, clean := fix2Fixture(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9623, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	resetManagedKeys(t, r, row.ID)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.Set(ctx, seckill.StockKey(row.ID), "corrupt", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.StopPromotion(ctx, row.ID, 1, time.Now()); !errors.Is(err, ErrPromotionRecoveryBlocked) {
		t.Fatalf("blocked stop err=%v", err)
	}
	rows, err := s.Reconcile(ctx, r, time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var sawBlocked, sawEnded bool
	for _, d := range rows {
		if d.ActivityID != row.ID {
			continue
		}
		if d.Kind == "recovery_blocked" {
			sawBlocked = true
		}
		if d.Kind == "ended_state" {
			sawEnded = true
		}
	}
	if !sawBlocked || sawEnded {
		t.Fatalf("reconcile classification blocked=%v ended=%v rows=%+v", sawBlocked, sawEnded, rows)
	}
}

var _ = seckill.RestockKey

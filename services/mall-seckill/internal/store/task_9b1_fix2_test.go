package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

// task9b1Fix2Clock is a goroutine-safe injectable business clock whose instant
// can be advanced while the worker is blocked, without racing SetManagedClock.
type task9b1Fix2Clock struct{ ms atomic.Int64 }

func (c *task9b1Fix2Clock) Now() time.Time          { return time.UnixMilli(c.ms.Load()) }
func (c *task9b1Fix2Clock) Set(t time.Time)         { c.ms.Store(t.UnixMilli()) }
func (c *task9b1Fix2Clock) Advance(d time.Duration) { c.ms.Add(d.Milliseconds()) }

// task9b1Fix2DB opens a separate raw connection to the fixture's random schema so
// the held-lock transaction is independent of the worker's connection pool.
func task9b1Fix2DB(t *testing.T, s *Store) *sql.DB {
	t.Helper()
	var name string
	if err := s.db.Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
		t.Fatal(err)
	}
	if len(name) <= len("market_test_") || name[:len("market_test_")] != "market_test_" {
		t.Fatalf("refuse unowned schema %q", name)
	}
	cfg, err := mysql.ParseDSN(os.Getenv("SECKILL_TEST_MYSQL_DSN"))
	if err != nil {
		t.Fatal("fixture DSN unavailable")
	}
	cfg.DBName = name
	cfg.ParseTime = true
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// waitForGoodsLock proves the worker is actually blocked waiting on THIS fixture's
// goods row lock held by the independent holder transaction. It polls
// performance_schema and requires all of: the requesting wait targets the fixture
// schema's `goods` table, the blocking lock is the holder's transaction
// (performance_schema.threads.PROCESSLIST_ID == holder connection id), and the
// blocked row key is the exact goods id. This rules out an unrelated global goods
// wait making the probe pass before this worker reaches its clock sample.
func waitForGoodsLock(t *testing.T, db *sql.DB, schema string, holderConnID int64, goodsID uint64) {
	t.Helper()
	lockData := strconv.FormatUint(goodsID, 10)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		err := db.QueryRow(`SELECT COUNT(*) FROM performance_schema.data_lock_waits w
JOIN performance_schema.data_locks req ON req.ENGINE_LOCK_ID = w.REQUESTING_ENGINE_LOCK_ID
JOIN performance_schema.data_locks blk ON blk.ENGINE_LOCK_ID = w.BLOCKING_ENGINE_LOCK_ID
JOIN performance_schema.threads bt ON bt.THREAD_ID = blk.THREAD_ID
WHERE req.OBJECT_SCHEMA = ? AND req.OBJECT_NAME = 'goods'
  AND blk.OBJECT_SCHEMA = ? AND blk.OBJECT_NAME = 'goods'
  AND bt.PROCESSLIST_ID = ?
  AND blk.LOCK_DATA = ?`,
			schema, schema, holderConnID, lockData).Scan(&n)
		if err != nil {
			t.Fatalf("lock-wait probe: %v", err)
		}
		if n > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("worker never blocked on the held goods row %d of schema %s (holder conn %d)", goodsID, schema, holderConnID)
}

// holdGoodsLock opens a separate transaction, locks the goods row FOR UPDATE and
// returns the release func plus the holder's own CONNECTION_ID and schema, read
// INSIDE the held transaction so the identity is that pinned connection (not some
// other pooled connection). The release is idempotent.
func holdGoodsLock(t *testing.T, db *sql.DB, goodsID uint64) (release func(), schema string, holderConnID int64) {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow("SELECT DATABASE()").Scan(&schema); err != nil {
		_ = tx.Rollback()
		t.Fatalf("holder schema: %v", err)
	}
	if err := tx.QueryRow("SELECT CONNECTION_ID()").Scan(&holderConnID); err != nil {
		_ = tx.Rollback()
		t.Fatalf("holder connection id: %v", err)
	}
	if _, err := tx.Exec("SELECT id FROM goods WHERE id=? FOR UPDATE", goodsID); err != nil {
		_ = tx.Rollback()
		t.Fatalf("hold goods lock: %v", err)
	}
	var once sync.Once
	release = func() { once.Do(func() { _ = tx.Commit() }) }
	return release, schema, holderConnID
}

// TestTask9b1Fix2ClaimHeldLockFreshLease proves the claim re-samples the business
// clock AFTER it actually waits on a held goods lock: the clock crosses the 30s
// lease while blocked, yet the persisted lease is exactly post-wait now+30s.
func TestTask9b1Fix2ClaimHeldLockFreshLease(t *testing.T) {
	s, clean := task9b1Fix1Fixture(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9871, 1, 0, 20, 7)
	r := fix1Redis(t, s)
	s.SetPromotionRedis(r)
	resetManagedKeys(t, r, row.ID)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(ctx, row.ID)
	end := activity.EndAt.UnixMilli()
	clock := &task9b1Fix2Clock{}
	clock.Set(time.UnixMilli(end))
	s.SetManagedClock(clock.Now)

	db := task9b1Fix2DB(t, s)
	release, schema, holderConnID := holdGoodsLock(t, db, 9871)
	defer release() // idempotent: release immediately even if a probe later Fatals

	task := fix1DeadlineTask(t, s, row.ID)
	done := make(chan struct{})
	var receipt *promotionDeadlineReceipt
	var claimErr error
	go func() {
		defer close(done)
		receipt, claimErr = s.claimPromotionDeadline(ctx, task.ID, task.Generation)
	}()
	waitForGoodsLock(t, db, schema, holderConnID, 9871)
	// Advance ONLY the injected business clock by 31s while the worker waits; no
	// real sleep is needed.
	clock.Advance(31 * time.Second)
	release()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("claim did not finish after lock release")
	}
	if claimErr != nil || receipt == nil {
		t.Fatalf("claim receipt=%+v err=%v", receipt, claimErr)
	}
	claimed := fix1DeadlineTask(t, s, row.ID)
	want := time.UnixMilli(end).Add(31 * time.Second).Add(promotionDeadlineLease).UnixMilli()
	if claimed.LeaseUntil != want {
		t.Fatalf("lease_until=%d want post-wait fresh+30s=%d", claimed.LeaseUntil, want)
	}
	if claimed.LeaseOwner != receipt.Owner || claimed.Generation != receipt.Generation {
		t.Fatalf("claim fence not persisted: %+v", claimed)
	}
}

// TestTask9b1Fix2FinishHeldLockExpiredFence proves the finish re-samples the clock
// AFTER it waits on the held goods lock: the lease expires during the wait, so
// the finish fails as a state error, leaving the receipt pending with its owner,
// generation and updated_at unchanged.
func TestTask9b1Fix2FinishHeldLockExpiredFence(t *testing.T) {
	s, clean := task9b1Fix1Fixture(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9872, 1, 0, 20, 7)
	r := fix1Redis(t, s)
	s.SetPromotionRedis(r)
	resetManagedKeys(t, r, row.ID)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(ctx, row.ID)
	base := time.UnixMilli(activity.EndAt.UnixMilli())
	clock := &task9b1Fix2Clock{}
	clock.Set(base)
	s.SetManagedClock(clock.Now)

	// Stop the activity so finish's state precondition is satisfied, then claim
	// under the current lease.
	if err := s.db.Exec("UPDATE seckill_activities SET promotion_state=3,status=3,stop_at_ms=? WHERE id=?", base.UnixMilli(), row.ID).Error; err != nil {
		t.Fatal(err)
	}
	task := fix1DeadlineTask(t, s, row.ID)
	receipt, err := s.claimPromotionDeadline(ctx, task.ID, task.Generation)
	if err != nil || receipt == nil {
		t.Fatalf("claim: %+v %v", receipt, err)
	}
	before := fix1DeadlineTask(t, s, row.ID)

	db := task9b1Fix2DB(t, s)
	release, schema, holderConnID := holdGoodsLock(t, db, 9872)
	defer release() // idempotent: release immediately even if a probe later Fatals
	done := make(chan struct{})
	var finishErr error
	go func() {
		defer close(done)
		finishErr = s.finishPromotionDeadline(ctx, receipt)
	}()
	waitForGoodsLock(t, db, schema, holderConnID, 9872)
	clock.Advance(promotionDeadlineLease + time.Second)
	release()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("finish did not finish after lock release")
	}
	if !errors.Is(finishErr, ErrPromotionDeadlineState) {
		t.Fatalf("finish past lease err=%v", finishErr)
	}
	after := fix1DeadlineTask(t, s, row.ID)
	if after.Status != 1 || after.LeaseOwner != before.LeaseOwner || after.Generation != before.Generation || after.UpdatedAt != before.UpdatedAt {
		t.Fatalf("expired finish mutated receipt before=%+v after=%+v", before, after)
	}
}

package seckill_test

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/redis/go-redis/v9"
)

func managedPrepareFixture(activity uint64) seckill.ManagedPrepare {
	now := time.Now().Truncate(time.Millisecond)
	return seckill.ManagedPrepare{
		ActivityID: activity, GoodsID: 9113, PriceCent: 90, FaceCent: 0, BonusCent: 0, ItemType: 1,
		StartAtMs: now.Add(-time.Minute).UnixMilli(), EndAtMs: now.Add(time.Hour).UnixMilli(),
		AllocationID: activity + 1000, AllocationSource: "finite_goods", Total: 7,
		PromotionVersion: 1, OrdinaryPriceCent: 100, EffectiveDeadlineMs: now.Add(time.Hour).UnixMilli(),
	}
}

func newManagedRedis(t *testing.T) (*redis.Client, func()) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	return rdb, func() { _ = rdb.Close() }
}

func TestTask5bManagedPrepareIsIdempotentAndNotPurchasable(t *testing.T) {
	rdb, close := newManagedRedis(t)
	defer close()
	ctx := context.Background()
	p := managedPrepareFixture(7701)
	created, err := seckill.PrepareManaged(ctx, rdb, p)
	if err != nil || !created {
		t.Fatalf("prepare created=%v err=%v", created, err)
	}
	if got := rdb.HGet(ctx, seckill.MetaKey(p.ActivityID), "status").Val(); got != "1" {
		t.Fatalf("preparing status=%q", got)
	}
	if got := rdb.Get(ctx, seckill.StockKey(p.ActivityID)).Val(); got != "7" {
		t.Fatalf("stock=%q", got)
	}
	// The legacy ingress must refuse a managed snapshot before any mutation.
	now := time.Now()
	_, code, err := seckill.Reserve(ctx, rdb, p.ActivityID, 5001, testPrefix, now)
	if err != nil || code != seckill.ReserveNotOpen {
		t.Fatalf("managed reserve code=%d err=%v", code, err)
	}
	if rdb.HLen(ctx, seckill.BuyerKey(p.ActivityID)).Val() != 0 || rdb.HLen(ctx, seckill.PendingKey(p.ActivityID)).Val() != 0 || rdb.Get(ctx, seckill.StockKey(p.ActivityID)).Val() != "7" {
		t.Fatal("rejected managed reserve mutated state")
	}
	// Idempotent replay of the same version keeps stock and never resets budget.
	created, err = seckill.PrepareManaged(ctx, rdb, p)
	if err != nil || created {
		t.Fatalf("replay created=%v err=%v", created, err)
	}
	if got := rdb.Get(ctx, seckill.StockKey(p.ActivityID)).Val(); got != "7" {
		t.Fatalf("replay stock=%q", got)
	}
	// A different version must not overwrite the existing snapshot.
	p.PromotionVersion = 2
	if _, err := seckill.PrepareManaged(ctx, rdb, p); !errors.Is(err, seckill.ErrPromotionVersion) {
		t.Fatalf("foreign version err=%v", err)
	}
	// Activate is an exact version CAS.
	if activated, err := seckill.ActivateManaged(ctx, rdb, p.ActivityID, 2); !errors.Is(err, seckill.ErrPromotionVersion) || activated {
		t.Fatalf("foreign activate=%v err=%v", activated, err)
	}
	if activated, err := seckill.ActivateManaged(ctx, rdb, p.ActivityID, 1); err != nil || !activated {
		t.Fatalf("activate=%v err=%v", activated, err)
	}
	if got := rdb.HGet(ctx, seckill.MetaKey(p.ActivityID), "status").Val(); got != "2" {
		t.Fatalf("active status=%q", got)
	}
	// Still refused by the frozen legacy ingress even when active.
	if _, code, err := seckill.Reserve(ctx, rdb, p.ActivityID, 5002, testPrefix, now); err != nil || code != seckill.ReserveNotOpen {
		t.Fatalf("active managed reserve code=%d err=%v", code, err)
	}
}

func TestTask5bManagedPrepareRejectsPartialAndInvalidState(t *testing.T) {
	rdb, close := newManagedRedis(t)
	defer close()
	ctx := context.Background()
	// A stock key without the managed snapshot is partial state.
	p := managedPrepareFixture(7702)
	if err := rdb.Set(ctx, seckill.StockKey(p.ActivityID), 7, 0).Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := seckill.PrepareManaged(ctx, rdb, p); !errors.Is(err, seckill.ErrCorruptState) {
		t.Fatalf("partial stock err=%v", err)
	}
	if err := rdb.Del(ctx, seckill.StockKey(p.ActivityID)).Err(); err != nil {
		t.Fatal(err)
	}
	// A buyer mark without the managed snapshot is partial state.
	if err := rdb.HSet(ctx, seckill.BuyerKey(p.ActivityID), "5001", "M20261130000000000001").Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := seckill.PrepareManaged(ctx, rdb, p); !errors.Is(err, seckill.ErrCorruptState) {
		t.Fatalf("partial buyer err=%v", err)
	}
	if err := rdb.Del(ctx, seckill.BuyerKey(p.ActivityID)).Err(); err != nil {
		t.Fatal(err)
	}
	// Wrong-typed stock is corrupt, not a fresh activity.
	if err := rdb.HSet(ctx, seckill.StockKey(p.ActivityID), "x", "1").Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := seckill.PrepareManaged(ctx, rdb, p); !errors.Is(err, seckill.ErrCorruptState) {
		t.Fatalf("wrong-typed stock err=%v", err)
	}
	// Invalid numeric input is refused in Go before Redis.
	bad := managedPrepareFixture(7703)
	bad.Total = 0
	if _, err := seckill.PrepareManaged(ctx, rdb, bad); !errors.Is(err, seckill.ErrPromotionInvalid) {
		t.Fatalf("zero total err=%v", err)
	}
	bad = managedPrepareFixture(7704)
	bad.EffectiveDeadlineMs++
	if _, err := seckill.PrepareManaged(ctx, rdb, bad); !errors.Is(err, seckill.ErrPromotionInvalid) {
		t.Fatalf("moved effective err=%v", err)
	}
	// A permanently closed activity is never reopened.
	if err := rdb.Del(ctx, seckill.StockKey(p.ActivityID)).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.Set(ctx, seckill.ClosedKey(p.ActivityID), 1, 0).Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := seckill.PrepareManaged(ctx, rdb, p); !errors.Is(err, seckill.ErrClosed) {
		t.Fatalf("closed activity err=%v", err)
	}
}

func TestTask5bStopGateVersionCASAndIdempotence(t *testing.T) {
	rdb, close := newManagedRedis(t)
	defer close()
	ctx := context.Background()
	p := managedPrepareFixture(7705)
	if _, err := seckill.PrepareManaged(ctx, rdb, p); err != nil {
		t.Fatal(err)
	}
	if _, err := seckill.ActivateManaged(ctx, rdb, p.ActivityID, 1); err != nil {
		t.Fatal(err)
	}
	stopAt := p.EndAtMs - 1000
	owner := "0123456789abcdef0123456789abcdef"
	if _, err := seckill.StopManagedGate(ctx, rdb, p.ActivityID, 2, 3, stopAt, owner); !errors.Is(err, seckill.ErrPromotionVersion) {
		t.Fatalf("skipped version err=%v", err)
	}
	if _, err := seckill.StopManagedGate(ctx, rdb, p.ActivityID, 1, 3, stopAt, owner); !errors.Is(err, seckill.ErrPromotionInvalid) {
		t.Fatalf("nonconsecutive version err=%v", err)
	}
	gate, err := seckill.StopManagedGate(ctx, rdb, p.ActivityID, 1, 2, stopAt, owner)
	if err != nil || gate != seckill.StopGateClosed {
		t.Fatalf("gate=%v err=%v", gate, err)
	}
	if got := rdb.HGet(ctx, seckill.MetaKey(p.ActivityID), "status").Val(); got != "3" {
		t.Fatalf("status=%q", got)
	}
	// Keys are retained (closing is not End/drop).
	if rdb.Exists(ctx, seckill.StockKey(p.ActivityID)).Val() != 1 {
		t.Fatal("stop gate deleted stock")
	}
	// A later retry with a larger D keeps the earliest deadline.
	gate, err = seckill.StopManagedGate(ctx, rdb, p.ActivityID, 1, 2, stopAt+5000, owner)
	if err != nil || gate != seckill.StopGateAlreadyClosed {
		t.Fatalf("retry gate=%v err=%v", gate, err)
	}
	if got := rdb.HGet(ctx, seckill.MetaKey(p.ActivityID), "stop_at_ms").Val(); got != strconv.FormatInt(stopAt, 10) {
		t.Fatalf("deadline moved forward: %q", got)
	}
	// An old delayed prepare cannot reopen the stopped snapshot.
	if _, err := seckill.PrepareManaged(ctx, rdb, p); !errors.Is(err, seckill.ErrPromotionVersion) {
		t.Fatalf("delayed prepare reopened: %v", err)
	}
	if got := rdb.HGet(ctx, seckill.MetaKey(p.ActivityID), "status").Val(); got != "3" {
		t.Fatalf("status changed by delayed prepare: %q", got)
	}
	// No snapshot: a preparing cancel reports absence without creating keys.
	gate, err = seckill.StopManagedGate(ctx, rdb, 7706, 1, 2, stopAt, owner)
	if err != nil || gate != seckill.StopGateAbsent {
		t.Fatalf("absent gate=%v err=%v", gate, err)
	}
	if rdb.Exists(ctx, seckill.MetaKey(7706)).Val() != 0 {
		t.Fatal("absent gate fabricated meta")
	}
}

func TestTask5bReadManagedMetaValidatesTypesAndFields(t *testing.T) {
	rdb, close := newManagedRedis(t)
	defer close()
	ctx := context.Background()
	p := managedPrepareFixture(7707)
	if _, err := seckill.PrepareManaged(ctx, rdb, p); err != nil {
		t.Fatal(err)
	}
	meta, present, err := seckill.ReadManagedMeta(ctx, rdb, p.ActivityID)
	if err != nil || !present || meta.AllocationID != p.AllocationID || meta.GoodsID != p.GoodsID || meta.Status != 1 {
		t.Fatalf("meta=%+v present=%v err=%v", meta, present, err)
	}
	if _, present, err := seckill.ReadManagedMeta(ctx, rdb, 7708); err != nil || present {
		t.Fatalf("missing meta present=%v err=%v", present, err)
	}
	// Wrong-typed meta is corrupt.
	if err := rdb.Set(ctx, seckill.MetaKey(7709), "x", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := seckill.ReadManagedMeta(ctx, rdb, 7709); !errors.Is(err, seckill.ErrCorruptState) {
		t.Fatalf("wrong meta type err=%v", err)
	}
	// Malformed numeric field is corrupt, never guessed.
	if err := rdb.HSet(ctx, seckill.MetaKey(p.ActivityID), "allocation_id", "x").Err(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := seckill.ReadManagedMeta(ctx, rdb, p.ActivityID); !errors.Is(err, seckill.ErrCorruptState) {
		t.Fatalf("malformed allocation err=%v", err)
	}
}

// TestTask5bRealRedisManagedLuaProbe exercises the real Redis Lua runtime on the
// owner-verified private endpoint. Keys are unique to this run and only those
// exact keys are removed; no SCAN/FLUSH is ever issued.
func TestTask5bRealRedisManagedLuaProbe(t *testing.T) {
	addr := os.Getenv("R4_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("R4_TEST_REDIS_ADDR not set (opt-in real Redis probe)")
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr, DialTimeout: 2 * time.Second})
	defer rdb.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	marker, err := rdb.Get(ctx, "r4:verification:owner").Result()
	if err != nil || marker == "" {
		t.Fatalf("private Redis ownership marker missing: %v", err)
	}
	id := uint64(900000000000 + time.Now().UnixNano()%1000000000)
	keys := []string{seckill.StockKey(id), seckill.BuyerKey(id), seckill.MetaKey(id), seckill.PendingKey(id), seckill.RestockKey(id), seckill.ClosedKey(id)}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rdb.Del(cleanupCtx, keys...)
	})
	p := managedPrepareFixture(id)
	if created, err := seckill.PrepareManaged(ctx, rdb, p); err != nil || !created {
		t.Fatalf("real prepare created=%v err=%v", created, err)
	}
	if created, err := seckill.PrepareManaged(ctx, rdb, p); err != nil || created {
		t.Fatalf("real replay created=%v err=%v", created, err)
	}
	if activated, err := seckill.ActivateManaged(ctx, rdb, id, 1); err != nil || !activated {
		t.Fatalf("real activate=%v err=%v", activated, err)
	}
	if _, code, err := seckill.Reserve(ctx, rdb, id, 5001, testPrefix, time.Now()); err != nil || code != seckill.ReserveNotOpen {
		t.Fatalf("real managed reserve code=%d err=%v", code, err)
	}
	if gate, err := seckill.StopManagedGate(ctx, rdb, id, 1, 2, p.EndAtMs-1, "0123456789abcdef0123456789abcdef"); err != nil || gate != seckill.StopGateClosed {
		t.Fatalf("real gate=%v err=%v", gate, err)
	}
	if got := rdb.HGet(ctx, seckill.MetaKey(id), "status").Val(); got != "3" {
		t.Fatalf("real status=%q", got)
	}
}

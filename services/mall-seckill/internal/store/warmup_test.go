package store_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/quota"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// seedDraft inserts a draft activity with the shared test goods row, without warming it.
func seedDraft(t *testing.T, s *store.Store, total, sold int32) uint64 {
	t.Helper()
	if err := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,on_sale,stock,limited) VALUES (9113,1,0,'seckill test',100,1,1000,0) ON DUPLICATE KEY UPDATE type=1,on_sale=1,stock=1000,limited=0").Error; err != nil {
		t.Fatal(err)
	}
	row := store.ActivityRow{GoodsID: 9113, PriceCent: 6900, TotalStock: total, SoldStock: sold,
		StartAt: time.Now().Add(-time.Minute), EndAt: time.Now().Add(time.Hour), Status: 1}
	if err := s.DB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row.ID
}

func stockValue(t *testing.T, rdb *redis.Client, id uint64) (int, bool) {
	t.Helper()
	v, err := rdb.Get(context.Background(), seckill.StockKey(id)).Int()
	if errors.Is(err, redis.Nil) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("stock %d: %v", id, err)
	}
	return v, true
}

// failOn installs a one-shot gorm update failure matching a table, returning a
// restore func. It is the only way to pin DB-write-failure preservation without
// touching the shared server.
func failOn(t *testing.T, s *store.Store, table string) func() {
	t.Helper()
	name := fmt.Sprintf("fail-%s-%d", table, time.Now().UnixNano())
	cb := func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == table {
			tx.AddError(errors.New("injected db failure"))
		}
	}
	if err := s.DB().Callback().Update().Before("gorm:update").Register(name, cb); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := s.DB().Callback().Update().Remove(name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStoreWarmupInvalidTimestampRejectsBeforeSQL(t *testing.T) {
	for _, now := range []time.Time{time.Time{}, time.UnixMilli(0), time.UnixMilli(-1), time.UnixMilli(253402300800000)} {
		if created, err := (*store.Store)(nil).Warmup(context.Background(), nil, 1, now); created || !errors.Is(err, store.ErrWarmupState) {
			t.Fatalf("timestamp=%s created=%v err=%v", now, created, err)
		}
	}
}

func TestWarmupRejectsZeroPriceBeforeRedisAndOnline(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	id := seedDraft(t, s, 3, 0)
	if err := s.DB().Exec("UPDATE seckill_activities SET seckill_price_cent=0 WHERE id=?", id).Error; err != nil {
		t.Fatal(err)
	}
	created, err := s.Warmup(ctx, rdb, id, time.Now())
	if err == nil || created {
		t.Errorf("zero warmup created=%v err=%v", created, err)
	}
	row, err := s.GetActivity(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != 1 || row.SoldStock != 0 || row.RedisKey != "" {
		t.Errorf("zero activity changed: %+v", row)
	}
	if n, err := rdb.Exists(ctx, seckill.StockKey(id), seckill.MetaKey(id), seckill.BuyerKey(id), seckill.PendingKey(id)).Result(); err != nil || n != 0 {
		t.Errorf("zero activity wrote keys n=%d err=%v", n, err)
	}
}

func TestWarmupUnsupportedItemTypeRejectsBeforeRedisAndOnline(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	id := seedDraft(t, s, 3, 0)
	if err := s.DB().Exec("UPDATE goods SET type=3 WHERE id=9113").Error; err != nil {
		t.Fatal(err)
	}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("unsupported type reached Redis: %v", r)
		}
	}()
	created, err := s.Warmup(ctx, nil, id, time.Now())
	if created || !errors.Is(err, store.ErrWarmupState) {
		t.Fatalf("created=%v err=%v", created, err)
	}
	row, err := s.GetActivity(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != 1 || row.RedisKey != "" || row.SoldStock != 0 {
		t.Fatal("unsupported activity changed", row)
	}
	if n, err := rdb.Exists(ctx, seckill.StockKey(id), seckill.MetaKey(id), seckill.BuyerKey(id), seckill.PendingKey(id)).Result(); err != nil || n != 0 {
		t.Fatalf("keys=%d err=%v", n, err)
	}
}

func TestWarmupCreditTotalRejectsBeforeRedisAndOnline(t *testing.T) {
	for _, tc := range []struct {
		name        string
		face, bonus int64
		valid       bool
	}{
		{"max_plus_one", quota.MaxCashLua, 1, false}, {"equal_max", quota.MaxCashLua - 1, 1, true}, {"normal_5300", 5000, 300, true}, {"zero_total", 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, rdb, cleanup := storetest.New(t)
			defer cleanup()
			ctx := context.Background()
			id := seedDraft(t, s, 3, 0)
			if err := s.DB().Exec("UPDATE goods SET type=2,face_value_cent=?,bonus_cent=? WHERE id=9113", tc.face, tc.bonus).Error; err != nil {
				t.Fatal(err)
			}
			// A nil Redis proves the store rejects the SQL snapshot before sending Lua.
			client := rdb
			if !tc.valid {
				client = nil
			}
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("invalid credit reached Redis: %v", r)
				}
			}()
			created, err := s.Warmup(ctx, client, id, time.Now())
			if !tc.valid {
				if created || !errors.Is(err, store.ErrWarmupState) {
					t.Fatalf("created=%v err=%v", created, err)
				}
				row, e := s.GetActivity(ctx, id)
				if e != nil {
					t.Fatal(e)
				}
				if row.Status != 1 || row.SoldStock != 0 || row.RedisKey != "" {
					t.Fatal("invalid warmup went online", row)
				}
				if n, e := rdb.Exists(ctx, seckill.StockKey(id), seckill.MetaKey(id), seckill.BuyerKey(id), seckill.PendingKey(id)).Result(); e != nil || n != 0 {
					t.Fatalf("keys=%d err=%v", n, e)
				}
			} else {
				if err != nil || !created {
					t.Fatalf("valid warmup created=%v err=%v", created, err)
				}
				res, code, e := seckill.Reserve(ctx, rdb, id, 920798, "M20261128123458", time.Now())
				if e != nil || code != seckill.ReserveOK {
					t.Fatalf("code=%d err=%v", code, e)
				}
				if e := store.ValidateOrderEvent(res.Event); e != nil {
					t.Fatal(e)
				}
				if res.Event.FaceCent != tc.face || res.Event.BonusCent != tc.bonus {
					t.Fatal("snapshot drift", res.Event)
				}
			}
		})
	}
}

func TestWarmupSeedsStockFromUnsoldAndGoesOnline(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	id := seedDraft(t, s, 10, 3)

	created, err := s.Warmup(ctx, rdb, id, time.Now())
	if err != nil || !created {
		t.Fatalf("warmup: created=%v err=%v", created, err)
	}
	if got, ok := stockValue(t, rdb, id); !ok || got != 7 {
		t.Fatalf("stock=%d ok=%v", got, ok)
	}
	row, err := s.GetActivity(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != 2 || row.RedisKey != seckill.StockKey(id) {
		t.Fatalf("row=%+v", row)
	}
	if price, _ := rdb.HGet(ctx, seckill.MetaKey(id), "price_cent").Result(); price != "6900" {
		t.Fatalf("meta price=%q", price)
	}
	if item, _ := rdb.HGet(ctx, seckill.MetaKey(id), "goods_id").Result(); item != "9113" {
		t.Fatalf("meta goods=%q", item)
	}
}

func TestWarmupIdempotentAndNoResetWhileReserved(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	id := storetest.SeedWarmActivity(t, s, rdb, 50)

	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := rdb.Decr(ctx, seckill.StockKey(id)).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.DecrBy(ctx, seckill.StockKey(id), 40).Err(); err != nil {
		t.Fatal(err)
	}
	created, err := s.Warmup(ctx, rdb, id, time.Now())
	if err != nil || created {
		t.Fatalf("second warmup: created=%v err=%v", created, err)
	}
	if got, _ := stockValue(t, rdb, id); got != 9 {
		t.Fatalf("stock reset to %d", got)
	}

	// An in-flight reservation freezes the snapshot: no meta rewrite at all.
	if err := rdb.HSet(ctx, seckill.BuyerKey(id), "920001", "v1").Err(); err != nil {
		t.Fatal(err)
	}
	before, err := rdb.HGetAll(ctx, seckill.MetaKey(id)).Result()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE seckill_activities SET seckill_price_cent=1 WHERE id=?", id).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	after, err := rdb.HGetAll(ctx, seckill.MetaKey(id)).Result()
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(before) != fmt.Sprint(after) {
		t.Fatalf("busy warmup rewrote meta: %v -> %v", before, after)
	}
	if got, _ := stockValue(t, rdb, id); got != 9 {
		t.Fatalf("busy warmup changed stock to %d", got)
	}
}

func TestWarmupRejectsEndedAndPastWindow(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now()

	ended := seedDraft(t, s, 10, 0)
	if err := s.SetActivityStatus(ctx, ended, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Warmup(ctx, rdb, ended, now); !errors.Is(err, store.ErrWarmupState) {
		t.Fatalf("ended activity warmup err=%v", err)
	}
	if _, ok := stockValue(t, rdb, ended); ok {
		t.Fatal("rejected warmup created stock")
	}

	past := seedDraft(t, s, 10, 0)
	if err := s.DB().Exec("UPDATE seckill_activities SET end_at=? WHERE id=?", now.Add(-time.Minute), past).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.Warmup(ctx, rdb, past, now); !errors.Is(err, store.ErrWarmupState) {
		t.Fatalf("past window warmup err=%v", err)
	}
	if _, ok := stockValue(t, rdb, past); ok {
		t.Fatal("past-window warmup created stock")
	}

	if _, err := s.Warmup(ctx, rdb, 999999, now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing activity warmup err=%v", err)
	}
}

// TestWarmupDBFailureReportsErrorAndStaysRetryable pins ruling 4: a failed
// SetActivityOnline must never be reported as success, and the idempotent Lua
// snapshot makes the retry safe instead of a double initialization.
func TestWarmupDBFailureReportsErrorAndStaysRetryable(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	id := seedDraft(t, s, 10, 0)

	restore := failOn(t, s, "seckill_activities")
	_, err := s.Warmup(ctx, rdb, id, time.Now())
	restore()
	if err == nil {
		t.Fatal("warmup reported success despite DB failure")
	}
	row, gerr := s.GetActivity(ctx, id)
	if gerr != nil {
		t.Fatal(gerr)
	}
	if row.Status != 1 || row.RedisKey != "" {
		t.Fatalf("failed warmup persisted state: %+v", row)
	}

	created, err := s.Warmup(ctx, rdb, id, time.Now())
	if err != nil || created {
		t.Fatalf("retry: created=%v err=%v", created, err)
	}
	row, gerr = s.GetActivity(ctx, id)
	if gerr != nil {
		t.Fatal(gerr)
	}
	if row.Status != 2 || row.RedisKey != seckill.StockKey(id) {
		t.Fatalf("retry did not go online: %+v", row)
	}
	if got, _ := stockValue(t, rdb, id); got != 10 {
		t.Fatalf("retry reset stock to %d", got)
	}
}

func TestEndRefusesWithLiveTicketsOrPending(t *testing.T) {
	ctx := context.Background()

	t.Run("live-ticket", func(t *testing.T) {
		s, rdb, cleanup := storetest.New(t)
		defer cleanup()
		id := storetest.SeedWarmActivity(t, s, rdb, 10)
		if err := s.DB().Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status) VALUES (?,?,?,?)",
			"M20261128123456000001", id, 920001, store.SeckillPendingPayment).Error; err != nil {
			t.Fatal(err)
		}
		assertEndRefused(t, s, rdb, id, store.ErrEndBlocked)
	})

	t.Run("pending-reservation", func(t *testing.T) {
		s, rdb, cleanup := storetest.New(t)
		defer cleanup()
		id := storetest.SeedWarmActivity(t, s, rdb, 10)
		if err := rdb.HSet(ctx, seckill.PendingKey(id), "M20261128123456000002", "{}").Err(); err != nil {
			t.Fatal(err)
		}
		assertEndRefused(t, s, rdb, id, store.ErrEndBlocked)
	})

	t.Run("pending-outbox", func(t *testing.T) {
		s, rdb, cleanup := storetest.New(t)
		defer cleanup()
		id := storetest.SeedWarmActivity(t, s, rdb, 10)
		insertOutbox(t, s, id, "M20261128123456000003", store.OutboxRestock, 1)
		assertEndRefused(t, s, rdb, id, store.ErrEndBlocked)
	})

	t.Run("failed-outbox", func(t *testing.T) {
		s, rdb, cleanup := storetest.New(t)
		defer cleanup()
		id := storetest.SeedWarmActivity(t, s, rdb, 10)
		insertOutbox(t, s, id, "M20261128123456000004", store.OutboxRestock, 3)
		assertEndRefused(t, s, rdb, id, store.ErrEndBlocked)
	})

	t.Run("create-order-outbox", func(t *testing.T) {
		s, rdb, cleanup := storetest.New(t)
		defer cleanup()
		id := storetest.SeedWarmActivity(t, s, rdb, 10)
		insertOutbox(t, s, id, "M20261128123456000005", store.OutboxCreateOrder, 1)
		assertEndRefused(t, s, rdb, id, store.ErrEndBlocked)
	})

	t.Run("other-activity-outbox-does-not-block", func(t *testing.T) {
		s, rdb, cleanup := storetest.New(t)
		defer cleanup()
		id := storetest.SeedWarmActivity(t, s, rdb, 10)
		insertOutbox(t, s, id+1, "M20261128123456000006", store.OutboxRestock, 1)
		if err := s.End(ctx, rdb, id, time.Now()); err != nil {
			t.Fatalf("end: %v", err)
		}
	})
}

func insertOutbox(t *testing.T, s *store.Store, activityID uint64, voucher string, kind store.OutboxKind, status int8) {
	t.Helper()
	payload := fmt.Sprintf(`{"activity_id":%d,"tenant_id":920001,"voucher":%q}`, activityID, voucher)
	if err := s.DB().Exec("INSERT INTO seckill_outbox (voucher_no,kind,payload,status) VALUES (?,?,?,?)",
		voucher, kind, payload, status).Error; err != nil {
		t.Fatal(err)
	}
}

// assertEndRefused checks a rejected End left every existing key, the DB status
// and the re-opened reservation gate intact.
func assertEndRefused(t *testing.T, s *store.Store, rdb *redis.Client, id uint64, want error) {
	t.Helper()
	ctx := context.Background()
	existing := make(map[string]int64, 3)
	for _, key := range []string{seckill.StockKey(id), seckill.MetaKey(id), seckill.BuyerKey(id), seckill.PendingKey(id)} {
		n, err := rdb.Exists(ctx, key).Result()
		if err != nil {
			t.Fatal(err)
		}
		existing[key] = n
	}
	if err := s.End(ctx, rdb, id, time.Now()); !errors.Is(err, want) {
		t.Fatalf("end err=%v want %v", err, want)
	}
	for key, want := range existing {
		n, err := rdb.Exists(ctx, key).Result()
		if err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Fatalf("refused end changed %s: %d -> %d", key, want, n)
		}
	}
	row, err := s.GetActivity(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != 2 {
		t.Fatalf("refused end changed db status to %d", row.Status)
	}
	if status, err := rdb.HGet(ctx, seckill.MetaKey(id), "status").Result(); err != nil || status != "2" {
		t.Fatalf("refused end did not reopen meta: %q %v", status, err)
	}
}

func TestEndReopensMetaOnAbort(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	id := storetest.SeedWarmActivity(t, s, rdb, 10)
	if err := rdb.HSet(ctx, seckill.PendingKey(id), "M20261128123456000010", "{}").Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.End(ctx, rdb, id, time.Now()); !errors.Is(err, store.ErrEndBlocked) {
		t.Fatalf("end err=%v", err)
	}
	res, code, err := seckill.Reserve(ctx, rdb, id, 920001, "M20261128123456", time.Now())
	if err != nil || code != seckill.ReserveOK {
		t.Fatalf("reserve after abort: code=%d err=%v", code, err)
	}
	if res.Remain != 9 {
		t.Fatalf("remain=%d", res.Remain)
	}
}

func TestEndSucceedsOnlyWhenCleanAndDropsEveryKey(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	id := storetest.SeedWarmActivity(t, s, rdb, 10)
	res, code, err := seckill.Reserve(ctx, rdb, id, 920001, "M20261128123456", time.Now())
	if err != nil || code != seckill.ReserveOK {
		t.Fatalf("reserve: code=%d err=%v", code, err)
	}
	// Settle the reservation the way the consumer does before End may proceed.
	if err := rdb.HDel(ctx, seckill.PendingKey(id), res.Voucher).Err(); err != nil {
		t.Fatal(err)
	}

	if err := s.End(ctx, rdb, id, time.Now()); err != nil {
		t.Fatalf("end: %v", err)
	}
	row, err := s.GetActivity(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != 3 {
		t.Fatalf("status=%d", row.Status)
	}
	for _, key := range []string{seckill.StockKey(id), seckill.BuyerKey(id), seckill.MetaKey(id), seckill.PendingKey(id), seckill.RestockKey(id)} {
		if n, err := rdb.Exists(ctx, key).Result(); err != nil || n != 0 {
			t.Fatalf("key %s survived end: n=%d err=%v", key, n, err)
		}
	}
	if n, err := rdb.Exists(ctx, seckill.ClosedKey(id)).Result(); err != nil || n != 1 {
		t.Fatalf("closed marker missing after end: n=%d err=%v", n, err)
	}
	if err := s.End(ctx, rdb, id, time.Now()); err != nil {
		t.Fatalf("second end err=%v", err)
	}
}

// TestEndPreservesRecoveryKeysOnDBFailure pins ruling 3: the DB transition is
// committed before destructive Redis removal. A failed SQL write leaves every
// recovery key intact but keeps the gate closed: commit ambiguity must not reopen.
// Retrying End is the safe recovery, not admitting another buyer.
func TestEndPreservesRecoveryKeysOnDBFailure(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	id := storetest.SeedWarmActivity(t, s, rdb, 10)
	res, code, err := seckill.Reserve(ctx, rdb, id, 920001, "M20261128123456", time.Now())
	if err != nil || code != seckill.ReserveOK {
		t.Fatalf("reserve: code=%d err=%v", code, err)
	}
	if err := rdb.HDel(ctx, seckill.PendingKey(id), res.Voucher).Err(); err != nil {
		t.Fatal(err)
	}

	restore := failOn(t, s, "seckill_activities")
	err = s.End(ctx, rdb, id, time.Now())
	restore()
	if !errors.Is(err, store.ErrEndBlocked) {
		t.Fatalf("end err=%v", err)
	}
	if _, ok := stockValue(t, rdb, id); !ok {
		t.Fatal("failed end deleted stock")
	}
	for _, key := range []string{seckill.BuyerKey(id), seckill.MetaKey(id)} {
		if n, err := rdb.Exists(ctx, key).Result(); err != nil || n != 1 {
			t.Fatalf("failed end deleted %s: n=%d err=%v", key, n, err)
		}
	}
	if status, err := rdb.HGet(ctx, seckill.MetaKey(id), "status").Result(); err != nil || status != "3" {
		t.Fatalf("failed end reopened meta: %q %v", status, err)
	}
	if _, code, _ := seckill.Reserve(ctx, rdb, id, 920002, "M20261128123456", time.Now()); code == seckill.ReserveOK {
		t.Fatal("activity admitted buyer after failed end")
	}
	if err := s.End(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal("safe End retry failed", err)
	}
}

// TestEndCorruptStateLeavesKeysAndGateClosed pins ruling 5: when safety cannot be
// established End reports a retryable error, keeps every key, keeps the DB row
// online and leaves the gate closed rather than guessing a successful end.
func TestEndCorruptStateLeavesKeysAndGateClosed(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	id := storetest.SeedWarmActivity(t, s, rdb, 10)
	if err := rdb.Del(ctx, seckill.PendingKey(id)).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.Set(ctx, seckill.PendingKey(id), "not-a-hash", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.End(ctx, rdb, id, time.Now()); !errors.Is(err, store.ErrEndBlocked) {
		t.Fatalf("end err=%v", err)
	}
	if _, ok := stockValue(t, rdb, id); !ok {
		t.Fatal("corrupt end deleted stock")
	}
	row, err := s.GetActivity(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != 2 {
		t.Fatalf("corrupt end persisted status %d", row.Status)
	}
	if status, err := rdb.HGet(ctx, seckill.MetaKey(id), "status").Result(); err != nil || status != "3" {
		t.Fatalf("corrupt end reopened the gate: %q %v", status, err)
	}
	if _, code, _ := seckill.Reserve(ctx, rdb, id, 920001, "M20261128123456", time.Now()); code == seckill.ReserveOK {
		t.Fatal("reserve succeeded while gate was closed")
	}
}

// TestEndRacingReserveNeverLosesOrDoubleCounts is the End-vs-Reserve pin: the
// gate closes atomically, so a successful End implies zero successful reserves,
// and a refused End implies at least one reservation is still recoverable.
func TestEndRacingReserveNeverLosesOrDoubleCounts(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	const total = 20
	const racers = 200
	id := storetest.SeedWarmActivity(t, s, rdb, total)

	var mu sync.Mutex
	var vouchers []string
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(tenant uint64) {
			defer wg.Done()
			<-start
			res, code, err := seckill.Reserve(ctx, rdb, id, tenant, "M20261128123456", time.Now())
			if err != nil {
				return
			}
			if code == seckill.ReserveOK {
				mu.Lock()
				vouchers = append(vouchers, res.Voucher)
				mu.Unlock()
			}
		}(uint64(920000 + i))
	}
	wg.Add(1)
	var endErr error
	go func() {
		defer wg.Done()
		<-start
		endErr = s.End(ctx, rdb, id, time.Now())
	}()
	close(start)
	wg.Wait()

	mu.Lock()
	reserved := len(vouchers)
	mu.Unlock()
	if endErr == nil {
		if reserved != 0 {
			t.Fatalf("end succeeded while %d reservations were accepted", reserved)
		}
		row, err := s.GetActivity(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if row.Status != 3 {
			t.Fatalf("successful end left status %d", row.Status)
		}
		if _, ok := stockValue(t, rdb, id); ok {
			t.Fatal("successful end kept the stock key")
		}
		return
	}
	if !errors.Is(endErr, store.ErrEndBlocked) {
		t.Fatalf("unexpected end error: %v", endErr)
	}
	if reserved == 0 {
		t.Fatal("end refused but no reservation explains it")
	}
	// Every accepted voucher must still be recoverable from pending, and the
	// invariant remain + accepted == total must hold exactly once.
	remain, ok := stockValue(t, rdb, id)
	if !ok {
		t.Fatal("refused end deleted stock")
	}
	for _, v := range vouchers {
		if n, err := rdb.HExists(ctx, seckill.PendingKey(id), v).Result(); err != nil || !n {
			t.Fatalf("accepted voucher %s lost from pending: %v", v, err)
		}
	}
	if remain+reserved != total {
		t.Fatalf("remain=%d reserved=%d total=%d", remain, reserved, total)
	}
}

func TestWarmupMapsClosedAndClosing(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprint(closed), func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			ctx := context.Background()
			id := storetest.SeedWarmActivity(t, s, rdb, 10)
			want := seckill.ErrClosing
			if closed {
				if err := rdb.Set(ctx, seckill.ClosedKey(id), 1, 0).Err(); err != nil {
					t.Fatal(err)
				}
				want = seckill.ErrClosed
			} else {
				if err := seckill.MarkClosing(ctx, rdb, id); err != nil {
					t.Fatal(err)
				}
			}
			created, err := s.Warmup(ctx, rdb, id, time.Now())
			if created || !errors.Is(err, store.ErrWarmupState) || !errors.Is(err, want) {
				t.Fatalf("created=%v err=%v", created, err)
			}
		})
	}
}

type failDropRedis struct {
	redis.Cmdable
	fail bool
}

func (r *failDropRedis) EvalSha(ctx context.Context, sha string, keys []string, args ...interface{}) *redis.Cmd {
	if r.fail && len(keys) == 6 {
		return redis.NewCmdResult(nil, errors.New("injected drop failure"))
	}
	return r.Cmdable.EvalSha(ctx, sha, keys, args...)
}
func (r *failDropRedis) Eval(ctx context.Context, script string, keys []string, args ...interface{}) *redis.Cmd {
	if r.fail && len(keys) == 6 {
		return redis.NewCmdResult(nil, errors.New("injected drop failure"))
	}
	return r.Cmdable.Eval(ctx, script, keys, args...)
}
func TestEndRetriesAfterCommittedDropFailure(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	id := storetest.SeedWarmActivity(t, s, rdb, 10)
	wrapped := &failDropRedis{Cmdable: rdb, fail: true}
	if err := s.End(ctx, wrapped, id, time.Now()); !errors.Is(err, store.ErrEndBlocked) {
		t.Fatalf("first end %v", err)
	}
	row, err := s.GetActivity(ctx, id)
	if err != nil || row.Status != 3 {
		t.Fatal(row, err)
	}
	if status, err := rdb.HGet(ctx, seckill.MetaKey(id), "status").Result(); err != nil || status != "3" {
		t.Fatal(status, err)
	}
	wrapped.fail = false
	if err := s.End(ctx, wrapped, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	assertNotLive(t, s, rdb, id)
	if err := s.End(ctx, wrapped, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	assertNotLive(t, s, rdb, id)
}
func TestEndRetryPreservesEveryBlocker(t *testing.T) {
	for _, block := range []string{"queued", "pending_payment", "paid", "fulfilled", "pending", "failed_create", "failed_restock", "malformed_outbox", "query_error"} {
		t.Run(block, func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			ctx := context.Background()
			id := storetest.SeedWarmActivity(t, s, rdb, 10)
			if err := s.SetActivityStatus(ctx, id, 3); err != nil {
				t.Fatal(err)
			}
			switch block {
			case "queued", "pending_payment", "paid", "fulfilled":
				status := map[string]int8{"queued": 1, "pending_payment": 2, "paid": 3, "fulfilled": 4}[block]
				if err := s.DB().Create(&store.SeckillOrderRow{VoucherNo: "M20261128123456000001", ActivityID: id, TenantID: 920001, Status: status}).Error; err != nil {
					t.Fatal(err)
				}
			case "pending":
				if err := rdb.HSet(ctx, seckill.PendingKey(id), "voucher", "{}").Err(); err != nil {
					t.Fatal(err)
				}
			case "failed_create":
				insertOutbox(t, s, id, "M20261128123456000001", store.OutboxCreateOrder, 3)
			case "failed_restock":
				insertOutbox(t, s, id, "M20261128123456000001", store.OutboxRestock, 3)
			case "malformed_outbox":
				if err := s.DB().Exec(`INSERT INTO seckill_outbox (voucher_no,kind,payload,status) VALUES ('bad',1,'{"activity_id":"1"}',3)`).Error; err != nil {
					t.Fatal(err)
				}
			case "query_error":
				s.DB().Logger = logger.Default.LogMode(logger.Silent)
				if err := s.DB().Callback().Query().Before("gorm:query").Register("task8-end-read", func(tx *gorm.DB) {
					if tx.Statement.Table == "seckill_outbox" {
						tx.AddError(errors.New("injected read failure"))
					}
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := s.DB().Callback().Query().Remove("task8-end-read"); err != nil {
						t.Error(err)
					}
				})
			}
			if err := s.End(ctx, rdb, id, time.Now()); !errors.Is(err, store.ErrEndBlocked) {
				t.Fatalf("end %v", err)
			}
			if _, ok := stockValue(t, rdb, id); !ok {
				t.Fatal("lost stock")
			}
			if status, err := rdb.HGet(ctx, seckill.MetaKey(id), "status").Result(); err != nil || status != "3" {
				t.Fatal("ended gate reopened", status, err)
			}
		})
	}
}

func TestCountPendingOutboxRejectsUnattributableIntents(t *testing.T) {
	for _, payload := range []string{`{}`, `{"activity_id":"1"}`, `{"activity_id":null}`} {
		t.Run(payload, func(t *testing.T) {
			s, _, _ := storetest.New(t)
			if err := s.DB().Exec("INSERT INTO seckill_outbox(voucher_no,kind,payload,status) VALUES ('bad',1,?,1)", payload).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := s.CountPendingOutbox(context.Background(), 1); err == nil {
				t.Fatal("malformed activity id silently ignored")
			}
		})
	}
}

func TestCountPendingOutboxCountsUnfinishedRows(t *testing.T) {
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	id := seedDraft(t, s, 10, 0)
	insertOutbox(t, s, id, "M20261128123456000101", store.OutboxRestock, 1)
	insertOutbox(t, s, id, "M20261128123456000102", store.OutboxCreateOrder, 1)
	insertOutbox(t, s, id, "M20261128123456000103", store.OutboxRestock, 3)
	insertOutbox(t, s, id, "M20261128123456000104", store.OutboxRestock, 2)
	insertOutbox(t, s, id+7, "M20261128123456000105", store.OutboxRestock, 1)

	n, err := s.CountPendingOutbox(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("unfinished outbox count=%d", n)
	}
}

// assertNotLive checks an activity is ended in DB and has no usable Redis
// snapshot: no stock/meta/buyer, and the permanent closed marker present.
func assertNotLive(t *testing.T, s *store.Store, rdb *redis.Client, id uint64) {
	t.Helper()
	ctx := context.Background()
	row, err := s.GetActivity(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != 3 {
		t.Fatalf("db status=%d", row.Status)
	}
	for _, key := range []string{seckill.StockKey(id), seckill.MetaKey(id), seckill.BuyerKey(id)} {
		if n, err := rdb.Exists(ctx, key).Result(); err != nil || n != 0 {
			t.Fatalf("%s recreated: n=%d err=%v", key, n, err)
		}
	}
	if n, err := rdb.Exists(ctx, seckill.ClosedKey(id)).Result(); err != nil || n != 1 {
		t.Fatalf("closed marker missing: n=%d err=%v", n, err)
	}
	if _, code, _ := seckill.Reserve(ctx, rdb, id, 920001, "M20261128123456", time.Now()); code == seckill.ReserveOK {
		t.Fatal("ended activity accepted a reservation")
	}
}

// TestWarmupAfterEndNeverReopens pins review Critical 1 end-to-end: a warmup that
// read metadata before End finished must not revive the ended activity in DB or
// Redis. Both orders are covered because the loser must always stay dead.
func TestWarmupAfterEndNeverReopens(t *testing.T) {
	ctx := context.Background()

	t.Run("warmup-after-end", func(t *testing.T) {
		s, rdb, cleanup := storetest.New(t)
		defer cleanup()
		id := storetest.SeedWarmActivity(t, s, rdb, 10)
		if err := s.End(ctx, rdb, id, time.Now()); err != nil {
			t.Fatalf("end: %v", err)
		}
		created, err := s.Warmup(ctx, rdb, id, time.Now())
		if !errors.Is(err, store.ErrWarmupState) || created {
			t.Fatalf("warmup after end: created=%v err=%v", created, err)
		}
		assertNotLive(t, s, rdb, id)
	})

	t.Run("warmup-retry-after-end", func(t *testing.T) {
		s, rdb, cleanup := storetest.New(t)
		defer cleanup()
		id := seedDraft(t, s, 10, 0)
		// First warmup succeeds and goes online, mirroring a caller that already
		// holds a resolved row; End then wins the race.
		if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := s.End(ctx, rdb, id, time.Now()); err != nil {
			t.Fatalf("end: %v", err)
		}
		if _, err := s.Warmup(ctx, rdb, id, time.Now()); !errors.Is(err, store.ErrWarmupState) {
			t.Fatalf("warmup retry after end err=%v", err)
		}
		assertNotLive(t, s, rdb, id)
	})

	t.Run("warmup-db-write-after-end", func(t *testing.T) {
		s, rdb, cleanup := storetest.New(t)
		defer cleanup()
		id := seedDraft(t, s, 10, 0)
		// Force the exact losing interleaving: Lua warms, then End ends the row and
		// drops state, then Warmup's SetActivityOnline runs. It must be refused.
		if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := s.End(ctx, rdb, id, time.Now()); err != nil {
			t.Fatalf("end: %v", err)
		}
		if err := s.SetActivityOnline(ctx, id, seckill.StockKey(id)); !errors.Is(err, store.ErrEndBlocked) {
			t.Fatalf("online over ended err=%v", err)
		}
		assertNotLive(t, s, rdb, id)
	})
}

// TestWarmupConcurrentWithEndLeavesSafeState pins that concurrent lifecycle
// callers never leave a live Redis snapshot behind: after any interleaving the
// activity is either fully live (DB 2, snapshot present, no closed marker) or
// fully ended (DB 3, no snapshot, closed marker).
func TestWarmupConcurrentWithEndLeavesSafeState(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	const rounds = 12
	for i := 0; i < rounds; i++ {
		id := seedDraft(t, s, 10, 0)
		var wg sync.WaitGroup
		start := make(chan struct{})
		var warmErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, warmErr = s.Warmup(ctx, rdb, id, time.Now())
		}()
		go func() {
			defer wg.Done()
			<-start
			// End may legitimately fail if the warmup has not gone online yet.
			_ = s.End(ctx, rdb, id, time.Now())
		}()
		close(start)
		wg.Wait()

		row, err := s.GetActivity(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		switch row.Status {
		case 2:
			if _, ok := stockValue(t, rdb, id); !ok {
				t.Fatalf("round %d: db online without snapshot", i)
			}
			if n, _ := rdb.Exists(ctx, seckill.ClosedKey(id)).Result(); n != 0 {
				t.Fatalf("round %d: live activity has a closed marker", i)
			}
		case 3:
			if warmErr != nil && !errors.Is(warmErr, store.ErrWarmupState) {
				t.Fatalf("round %d: unexpected warmup error %v", i, warmErr)
			}
			assertNotLive(t, s, rdb, id)
		default:
			t.Fatalf("round %d: unexpected db status %d", i, row.Status)
		}
	}
}

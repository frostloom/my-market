package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func reconcileEvent(id uint64, now time.Time) seckill.OrderEvent {
	return seckill.OrderEvent{Voucher: "M20261128123456000001", ActivityID: id, TenantID: 920001, GoodsID: 9113, PriceCent: 100, ItemType: 1, CreatedAtMs: now.UnixMilli()}
}
func putPending(t *testing.T, rdb redis.Cmdable, ev seckill.OrderEvent) {
	t.Helper()
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if err = rdb.HSet(context.Background(), seckill.PendingKey(ev.ActivityID), ev.Voucher, string(b)).Err(); err != nil {
		t.Fatal(err)
	}
}
func reconcile(t *testing.T, s *store.Store, rdb redis.Cmdable, now time.Time) []store.Discrepancy {
	t.Helper()
	d, err := s.Reconcile(context.Background(), rdb, now, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return d
}
func kinds(d []store.Discrepancy) map[string]int {
	m := map[string]int{}
	for _, v := range d {
		m[v.Kind]++
	}
	return m
}
func TestReconcileReviewedPermanentMarkerAndCreditCeiling(t *testing.T) {
	for _, tc := range []struct{ name, kind string }{{"empty_closed_marker", "closed_online"}, {"type2_combined_credit", "malformed_meta"}, {"type2_zero_credit", "malformed_meta"}} {
		t.Run(tc.name, func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			ctx := context.Background()
			now := time.Now()
			id := storetest.SeedWarmActivity(t, s, rdb, 10)
			if tc.name == "empty_closed_marker" {
				if err := rdb.Set(ctx, seckill.ClosedKey(id), "", 0).Err(); err != nil {
					t.Fatal(err)
				}
			} else {
				face, bonus := int64(99999999999999), int64(1)
				if tc.name == "type2_zero_credit" {
					face, bonus = 0, 0
				}
				if err := rdb.HSet(ctx, seckill.MetaKey(id), "item_type", 2, "face_cent", face, "bonus_cent", bonus).Err(); err != nil {
					t.Fatal(err)
				}
			}
			before := readSnapshot(t, s, rdb)
			d := reconcile(t, s, rdb, now)
			if after := readSnapshot(t, s, rdb); after != before {
				t.Fatal("reconcile mutated quiescent state")
			}
			if len(d) != 1 || d[0].ActivityID != id || d[0].Kind != tc.kind {
				t.Fatalf("quiescent contradictory state reported %+v; want %s", d, tc.kind)
			}
		})
	}
}

func TestReconcileDetectsStockMismatch(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	id := storetest.SeedWarmActivity(t, s, rdb, 10)
	if err := rdb.Set(context.Background(), seckill.StockKey(id), 8, 0).Err(); err != nil {
		t.Fatal(err)
	}
	d := reconcile(t, s, rdb, time.Now())
	if len(d) != 1 || d[0].Kind != "stock_mismatch" || !strings.Contains(d[0].Detail, "redis=8") {
		t.Fatalf("%+v", d)
	}
}
func TestReconcileReportsOversoldAndNegativeRemain(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	id := storetest.SeedWarmActivity(t, s, rdb, 10)
	if err := s.DB().Exec("UPDATE seckill_activities SET sold_stock=11 WHERE id=?", id).Error; err != nil {
		t.Fatal(err)
	}
	if err := rdb.Set(context.Background(), seckill.StockKey(id), -1, 0).Err(); err != nil {
		t.Fatal(err)
	}
	k := kinds(reconcile(t, s, rdb, time.Now()))
	if k["oversold"] != 1 || k["negative_remain"] != 1 {
		t.Fatal(k)
	}
}
func TestReconcileReportsStalePending(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	id := storetest.SeedWarmActivity(t, s, rdb, 10)
	now := time.Now()
	ev := reconcileEvent(id, now.Add(-10*time.Minute))
	putPending(t, rdb, ev)
	if err := rdb.Decr(context.Background(), seckill.StockKey(id)).Err(); err != nil {
		t.Fatal(err)
	}
	k := kinds(reconcile(t, s, rdb, now))
	if k["stale_pending"] != 1 || k["stock_mismatch"] != 0 {
		t.Fatal(k)
	}
	if _, err := s.PersistOrder(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	k = kinds(reconcile(t, s, rdb, now))
	if k["stale_pending"] != 0 || k["stock_mismatch"] != 0 {
		t.Fatal(k)
	}
}
func TestReconcileCountsInflightAsReserved(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	id := storetest.SeedWarmActivity(t, s, rdb, 10)
	now := time.Now()
	ev := reconcileEvent(id, now)
	putPending(t, rdb, ev)
	if err := rdb.Decr(context.Background(), seckill.StockKey(id)).Err(); err != nil {
		t.Fatal(err)
	}
	if d := reconcile(t, s, rdb, now); len(d) != 0 {
		t.Fatal(d)
	}
	if _, err := s.PersistOrder(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&store.OutboxRow{}).Where("voucher_no=?", ev.Voucher).Update("status", 2).Error; err != nil {
		t.Fatal(err)
	}
	if d := reconcile(t, s, rdb, now); len(d) != 0 {
		t.Fatal(d)
	}
	collision := ev
	collision.PriceCent++
	putPending(t, rdb, collision)
	// A conflicting reservation is an additional, unsettled deduction, not the persisted event.
	if err := rdb.Decr(context.Background(), seckill.StockKey(id)).Err(); err != nil {
		t.Fatal(err)
	}
	k := kinds(reconcile(t, s, rdb, now))
	if k["pending_without_matching_persisted_row"] != 1 || k["stock_mismatch"] != 0 {
		t.Fatal(k)
	}
}
func TestReconcileRestockPropagationAndFailedIntents(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	id := storetest.SeedWarmActivity(t, s, rdb, 10)
	ctx := context.Background()
	now := time.Now()
	ev := reconcileEvent(id, now.Add(-20*time.Minute))
	if _, err := s.PersistOrder(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if err := rdb.Decr(ctx, seckill.StockKey(id)).Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&store.OutboxRow{}).Where("voucher_no=?", ev.Voucher).Update("status", 2).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.CloseTimedOutSeckill(ctx, &storetest.FakeOrderState{}, now, 100); err != nil {
		t.Fatal(err)
	}
	k := kinds(reconcile(t, s, rdb, now))
	if k["restock_pending"] != 1 || k["stock_mismatch"] != 0 {
		t.Fatal(k)
	}
	if _, err := seckill.Restock(ctx, rdb, id, ev.Voucher); err != nil {
		t.Fatal(err)
	}
	k = kinds(reconcile(t, s, rdb, now))
	if k["restock_pending"] != 1 || k["stock_mismatch"] != 0 {
		t.Fatal(k)
	}
	if err := s.DB().Model(&store.OutboxRow{}).Where("kind=?", store.OutboxRestock).Update("status", 3).Error; err != nil {
		t.Fatal(err)
	}
	k = kinds(reconcile(t, s, rdb, now))
	if k["failed_intent"] != 1 || k["stock_mismatch"] != 0 {
		t.Fatal(k)
	}
	if err := rdb.Set(ctx, seckill.StockKey(id), 8, 0).Err(); err != nil {
		t.Fatal(err)
	}
	if kinds(reconcile(t, s, rdb, now))["stock_mismatch"] != 1 {
		t.Fatal("real mismatch hidden by applied restock")
	}
}
func TestReconcileMissingOnlineMalformedPayloadAndKeys(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	id := storetest.SeedActivity(t, s, 10, 0)
	k := kinds(reconcile(t, s, rdb, time.Now()))
	if k["missing_stock"] != 1 || k["missing_meta"] != 1 {
		t.Fatal(k)
	}
	if err := rdb.HSet(ctx, seckill.PendingKey(id), "bad", "{bad").Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.Set(ctx, seckill.BuyerKey(id), "wrong type", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec(`INSERT INTO seckill_outbox(voucher_no,kind,payload,status) VALUES ('bad',1,'{"activity_id":"1"}',3)`).Error; err != nil {
		t.Fatal(err)
	}
	k = kinds(reconcile(t, s, rdb, time.Now()))
	if k["malformed_pending"] != 1 || k["malformed_key"] != 1 || k["malformed_outbox"] != 1 || k["failed_intent"] != 1 {
		t.Fatal(k)
	}
}

// Snapshot all owned Redis keys (SCAN, not KEYS), plus every column of all domain rows.
func readSnapshot(t *testing.T, s *store.Store, rdb *redis.Client) string {
	t.Helper()
	ctx := context.Background()
	r := map[string]any{}
	var cursor uint64
	for {
		keys, next, err := rdb.Scan(ctx, cursor, "*", 100).Result()
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range keys {
			typ, err := rdb.Type(ctx, key).Result()
			if err != nil {
				t.Fatal(err)
			}
			var v any
			switch typ {
			case "string":
				v, err = rdb.Get(ctx, key).Result()
			case "hash":
				v, err = rdb.HGetAll(ctx, key).Result()
			case "set":
				v, err = rdb.SMembers(ctx, key).Result()
			default:
				t.Fatalf("type %s", typ)
			}
			if err != nil {
				t.Fatal(err)
			}
			ttl, err := rdb.PTTL(ctx, key).Result()
			if err != nil {
				t.Fatal(err)
			}
			r[key] = []any{typ, v, ttl}
		}
		cursor = next
		if cursor == 0 {
			break
		}
	}
	for _, table := range []string{"seckill_activities", "seckill_orders", "seckill_outbox"} {
		var rows []map[string]any
		if err := s.DB().Table(table).Order("id").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		r[table] = rows
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func TestReconcileNeverMutates(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	id := storetest.SeedWarmActivity(t, s, rdb, 10)
	ev := reconcileEvent(id, time.Now().Add(-10*time.Minute))
	putPending(t, rdb, ev)
	if err := rdb.Decr(context.Background(), seckill.StockKey(id)).Err(); err != nil {
		t.Fatal(err)
	}
	before := readSnapshot(t, s, rdb)
	reconcile(t, s, rdb, time.Now())
	after := readSnapshot(t, s, rdb)
	if before != after {
		t.Fatal("reconcile changed domain rows or Redis state")
	}
}

type readFailRedis struct{ redis.Cmdable }

func (r *readFailRedis) Type(ctx context.Context, key string) *redis.StatusCmd {
	return redis.NewStatusResult("", errors.New("injected Redis read failure"))
}

func TestReconcileReadErrorsPropagate(t *testing.T) {
	for _, table := range []string{"seckill_activities", "seckill_orders", "seckill_outbox"} {
		t.Run(table, func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			s.DB().Logger = logger.Default.LogMode(logger.Silent)
			id := storetest.SeedWarmActivity(t, s, rdb, 10)
			putPending(t, rdb, reconcileEvent(id, time.Now()))
			injected := errors.New("injected read failure")
			name := "task8-query"
			if err := s.DB().Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
				if tx.Statement.Table == table {
					tx.AddError(injected)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := s.DB().Callback().Query().Remove(name); err != nil {
					t.Error(err)
				}
			})
			d, err := s.Reconcile(context.Background(), rdb, time.Now(), time.Minute)
			if !errors.Is(err, injected) || d != nil {
				t.Fatalf("d=%v err=%v", d, err)
			}
		})
	}
	s, rdb, _ := storetest.New(t)
	storetest.SeedWarmActivity(t, s, rdb, 10)
	if _, err := s.Reconcile(context.Background(), &readFailRedis{Cmdable: rdb}, time.Now(), time.Minute); err == nil {
		t.Fatal("Redis failure swallowed")
	}
}
func TestReconcileMalformedNumericPendingAndUnauthorizedRestock(t *testing.T) {
	for _, mode := range []string{"string_activity", "missing_activity", "wrong_voucher", "unauthorized_restock", "malformed_stock", "malformed_meta", "restock_keytype"} {
		t.Run(mode, func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			ctx := context.Background()
			now := time.Now()
			id := storetest.SeedWarmActivity(t, s, rdb, 10)
			ev := reconcileEvent(id, now)
			b, err := json.Marshal(ev)
			if err != nil {
				t.Fatal(err)
			}
			want := "malformed_pending"
			switch mode {
			case "string_activity":
				b = []byte(strings.Replace(string(b), fmt.Sprintf(`"activity_id":%d`, id), fmt.Sprintf(`"activity_id":"%d"`, id), 1))
				if err := rdb.HSet(ctx, seckill.PendingKey(id), ev.Voucher, string(b)).Err(); err != nil {
					t.Fatal(err)
				}
			case "missing_activity":
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(b, &fields); err != nil {
					t.Fatal(err)
				}
				delete(fields, "activity_id")
				b, err = json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				if err := rdb.HSet(ctx, seckill.PendingKey(id), ev.Voucher, string(b)).Err(); err != nil {
					t.Fatal(err)
				}
			case "wrong_voucher":
				if err := rdb.HSet(ctx, seckill.PendingKey(id), "different", string(b)).Err(); err != nil {
					t.Fatal(err)
				}
			case "unauthorized_restock":
				insertOutbox(t, s, id, ev.Voucher, store.OutboxRestock, 1)
				want = "malformed_outbox"
			case "malformed_stock":
				if err := rdb.Set(ctx, seckill.StockKey(id), "NaN", 0).Err(); err != nil {
					t.Fatal(err)
				}
				want = "malformed_stock"
			case "malformed_meta":
				if err := rdb.HSet(ctx, seckill.MetaKey(id), "price_cent", "0").Err(); err != nil {
					t.Fatal(err)
				}
				want = "malformed_meta"
			case "restock_keytype":
				if err := rdb.Set(ctx, seckill.RestockKey(id), "wrong", 0).Err(); err != nil {
					t.Fatal(err)
				}
				want = "malformed_key"
			}
			k := kinds(reconcile(t, s, rdb, now))
			if k[want] != 1 {
				t.Fatal(k)
			}
		})
	}
}

func TestReconcileBatchesAndLateReadFailures(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	now := time.Now()
	id := storetest.SeedWarmActivity(t, s, rdb, 205)
	for i := 1; i <= 205; i++ {
		ev := reconcileEvent(id, now)
		ev.Voucher = fmt.Sprintf("M20261128123456%06d", i)
		ev.TenantID = uint64(920000 + i)
		putPending(t, rdb, ev)
	}
	if err := rdb.Set(ctx, seckill.StockKey(id), 0, 0).Err(); err != nil {
		t.Fatal(err)
	}
	if d := reconcile(t, s, rdb, now); len(d) != 0 {
		t.Fatal(d)
	}
	calls := 0
	injected := errors.New("late pending batch query failure")
	if err := s.DB().Callback().Query().Before("gorm:query").Register("task8-late", func(tx *gorm.DB) {
		if tx.Statement.Table == "seckill_orders" {
			calls++
			if calls == 3 {
				tx.AddError(injected)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if d, err := s.Reconcile(ctx, rdb, now, time.Minute); !errors.Is(err, injected) || d != nil {
		t.Fatal(d, err)
	}
	if err := s.DB().Callback().Query().Remove("task8-late"); err != nil {
		t.Fatal(err)
	}
	// Keyset scans must reach failures beyond a full first page, not silently stop.
	for i := 0; i < 101; i++ {
		a := store.ActivityRow{GoodsID: 9113, PriceCent: 100, TotalStock: 10, StartAt: now, EndAt: now.Add(time.Hour), Status: 1}
		if err := s.DB().Create(&a).Error; err != nil {
			t.Fatal(err)
		}
	}
	calls = 0
	if err := s.DB().Callback().Query().Before("gorm:query").Register("task8-late-activity", func(tx *gorm.DB) {
		if tx.Statement.Table == "seckill_activities" {
			calls++
			if calls == 2 {
				tx.AddError(injected)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.DB().Callback().Query().Remove("task8-late-activity"); err != nil {
			t.Error(err)
		}
	})
	if d, err := s.Reconcile(ctx, rdb, now, time.Minute); !errors.Is(err, injected) || d != nil {
		t.Fatal(d, err)
	}
}
func TestReconcileOutboxKeysetsAndQueryErrors(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	now := time.Now()
	id := storetest.SeedWarmActivity(t, s, rdb, 205)
	for i := 1; i <= 205; i++ {
		ev := reconcileEvent(id, now)
		ev.Voucher = fmt.Sprintf("M20261128123456%06d", i)
		ev.TenantID = uint64(920000 + i)
		if _, err := s.PersistOrder(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := rdb.Set(ctx, seckill.StockKey(id), 0, 0).Err(); err != nil {
		t.Fatal(err)
	}
	k := kinds(reconcile(t, s, rdb, now))
	if k["create_pending"] != 205 || k["stock_mismatch"] != 0 {
		t.Fatal(k)
	}
	n, err := s.CountPendingOutbox(ctx, id)
	if err != nil || n != 205 {
		t.Fatal(n, err)
	}
	status, err := s.Status(ctx, rdb, id)
	if err != nil || status.TicketCounts[2] != 205 || status.OutboxCounts["create_order"][1] != 205 {
		t.Fatal(status, err)
	}
	calls := 0
	injected := errors.New("late outbox query failure")
	if err := s.DB().Callback().Query().Before("gorm:query").Register("task8-late-outbox", func(tx *gorm.DB) {
		if tx.Statement.Table == "seckill_outbox" {
			calls++
			if calls == 2 {
				tx.AddError(injected)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.DB().Callback().Query().Remove("task8-late-outbox"); err != nil {
			t.Error(err)
		}
	})
	if d, err := s.Reconcile(ctx, rdb, now, time.Minute); !errors.Is(err, injected) || d != nil {
		t.Fatal(d, err)
	}
	calls = 0
	if n, err := s.CountPendingOutbox(ctx, id); !errors.Is(err, injected) || n != 0 {
		t.Fatal(n, err)
	}
	calls = 0
	if status, err := s.Status(ctx, rdb, id); !errors.Is(err, injected) || status != nil {
		t.Fatal(status, err)
	}
}

func TestReconcileDefaultStaleAndInvalidArguments(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	now := time.Now()
	id := storetest.SeedWarmActivity(t, s, rdb, 10)
	putPending(t, rdb, reconcileEvent(id, now.Add(-6*time.Minute)))
	if err := rdb.Decr(context.Background(), seckill.StockKey(id)).Err(); err != nil {
		t.Fatal(err)
	}
	d, err := s.Reconcile(context.Background(), rdb, now, 0)
	if err != nil || kinds(d)["stale_pending"] != 1 {
		t.Fatal(d, err)
	}
	if _, err := s.Reconcile(context.Background(), rdb, now, -time.Minute); err == nil {
		t.Fatal("negative stale accepted")
	}
	if _, err := s.Reconcile(context.Background(), rdb, time.Time{}, time.Minute); err == nil {
		t.Fatal("zero timestamp accepted")
	}
}

// A Warmup whose SQL online transition failed leaves a fully materialized Redis
// snapshot behind a still-draft (status=1) row. Read-only reconciliation must
// report that intermediate state instead of showing zero differences.
func TestReconcileReportsDraftWithMaterializedSnapshot(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	id := seedDraft(t, s, 10, 0)
	restore := failOn(t, s, "seckill_activities")
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err == nil {
		t.Fatal("warmup unexpectedly succeeded")
	}
	restore()
	row, err := s.GetActivity(ctx, id)
	if err != nil || row.Status != 1 {
		t.Fatalf("fixture: %+v %v", row, err)
	}
	before := readSnapshot(t, s, rdb)
	d := reconcile(t, s, rdb, time.Now())
	if after := readSnapshot(t, s, rdb); after != before {
		t.Fatal("reconcile mutated draft state")
	}
	if len(d) != 1 || d[0].ActivityID != id || d[0].Kind != "draft_snapshot" {
		t.Fatalf("draft snapshot not reported: %+v", d)
	}
	// Retrying warmup goes online and the discrepancy clears on its own.
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if d := reconcile(t, s, rdb, time.Now()); len(d) != 0 {
		t.Fatalf("retry did not recover: %+v", d)
	}
}

func TestTicketListsAndExistingVouchers(t *testing.T) {
	s, _, _ := storetest.New(t)
	id := storetest.SeedActivity(t, s, 1000, 0)
	ctx := context.Background()
	for i := 1; i <= 205; i++ {
		row := store.SeckillOrderRow{VoucherNo: fmt.Sprintf("M20261128123456%06d", i), ActivityID: id, TenantID: uint64(920000 + i), Status: store.SeckillPendingPayment}
		if err := s.DB().Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.ListTickets(ctx, id, nil, 0)
	if err != nil || len(rows) != 205 {
		t.Fatalf("len=%d err=%v", len(rows), err)
	}
	limited, err := s.ListTickets(ctx, id, []int8{store.SeckillPendingPayment}, 3)
	if err != nil || len(limited) != 3 || !reflect.DeepEqual(limited, rows[:3]) {
		t.Fatalf("%v %v", limited, err)
	}
	absent, err := s.ListTickets(ctx, id, []int8{store.SeckillPaid}, -1)
	if err != nil || len(absent) != 0 {
		t.Fatal(absent, err)
	}
	m, err := s.ExistingVouchers(ctx, []string{rows[0].VoucherNo, "absent"})
	if err != nil || !m[rows[0].VoucherNo] || m["absent"] {
		t.Fatal(m, err)
	}
}

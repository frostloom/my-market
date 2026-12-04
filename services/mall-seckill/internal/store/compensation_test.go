package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/redis/go-redis/v9"
)

// conflictEvent is the losing reservation and conflictEvent2 the durable ticket
// the same buyer already owns for the same activity. Both must share the buyer
// but differ in voucher, which is what makes BuyerConflict deterministic.
func conflictEvent(activity uint64, seq string) seckill.OrderEvent {
	return seckill.OrderEvent{Voucher: "M20261128123456" + seq, ActivityID: activity, TenantID: 920701, GoodsID: 9113, PriceCent: 100, ItemType: 1, CreatedAtMs: 1795771200123}
}
func mustJSON(t *testing.T, ev seckill.OrderEvent) []byte {
	t.Helper()
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// conflictFixture seeds a warm activity with a durable different-voucher ticket
// for the same activity/tenant plus the conflicting reservation in Redis, which
// is exactly the state a deterministic BuyerConflict leaves behind.
func conflictFixture(t *testing.T) (*store.Store, *redis.Client, uint64, seckill.OrderEvent) {
	t.Helper()
	ctx := context.Background()
	st, rdb, _ := storetest.New(t)
	id := storetest.SeedWarmActivity(t, st, rdb, 10)
	ev := conflictEvent(id, "000001")
	if _, err := st.PersistOrder(ctx, conflictEvent(id, "000002")); err != nil {
		t.Fatalf("seed durable ticket: %v", err)
	}
	if err := rdb.HSet(ctx, seckill.PendingKey(id), ev.Voucher, mustJSON(t, ev)).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(ctx, seckill.BuyerKey(id), ev.TenantID, ev.Voucher).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.Set(ctx, seckill.StockKey(id), 9, 0).Err(); err != nil {
		t.Fatal(err)
	}
	return st, rdb, id, ev
}

func compensationIntents(t *testing.T, st *store.Store) []store.OutboxRow {
	t.Helper()
	var rows []store.OutboxRow
	if err := st.DB().Where("kind=?", store.OutboxCompensate).Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestResolveConflictRefusesUnprovenRequests(t *testing.T) {
	for _, tc := range []struct{ name, mutate string }{
		{"unknown voucher", "missing"},
		{"wrong owner", "owner"},
		{"no durable conflicting ticket", "noticket"},
		{"voucher already persisted", "persisted"},
		{"durable create intent exists", "create"},
		{"malformed pending event", "malformed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, rdb, id, ev := conflictFixture(t)
			ctx := context.Background()
			switch tc.mutate {
			case "missing":
				ev.Voucher = "M20261128123456999999"
			case "owner":
				if err := rdb.HSet(ctx, seckill.BuyerKey(id), ev.TenantID, "M20261128123456000002").Err(); err != nil {
					t.Fatal(err)
				}
			case "noticket":
				if err := st.DB().Exec("DELETE FROM seckill_orders").Error; err != nil {
					t.Fatal(err)
				}
			case "persisted":
				// uk_activity_tenant makes the losing voucher impossible to persist
				// while the conflicting ticket exists, so remove it first: the check
				// under test is "this voucher already has a ticket".
				if err := st.DB().Exec("DELETE FROM seckill_orders").Error; err != nil {
					t.Fatal(err)
				}
				row := store.SeckillOrderRow{VoucherNo: ev.Voucher, ActivityID: id, TenantID: ev.TenantID, Status: store.SeckillPendingPayment}
				if err := st.DB().Create(&row).Error; err != nil {
					t.Fatal(err)
				}
			case "create":
				if err := st.DB().Exec("INSERT INTO seckill_outbox (voucher_no,kind,payload,status) VALUES (?,?,?,1)", ev.Voucher, store.OutboxCreateOrder, string(mustJSON(t, ev))).Error; err != nil {
					t.Fatal(err)
				}
			case "malformed":
				if err := rdb.HSet(ctx, seckill.PendingKey(id), ev.Voucher, "not-json").Err(); err != nil {
					t.Fatal(err)
				}
			}
			before, err := rdb.HGetAll(ctx, seckill.PendingKey(id)).Result()
			if err != nil {
				t.Fatal(err)
			}
			stockBefore, err := rdb.Get(ctx, seckill.StockKey(id)).Result()
			if err != nil {
				t.Fatal(err)
			}
			result, err := st.ResolveConflict(ctx, rdb, id, ev.Voucher, time.Now())
			if err == nil || result != nil {
				t.Fatalf("unproven request accepted: result=%+v err=%v", result, err)
			}
			if !errors.Is(err, store.ErrPendingMissing) && !errors.Is(err, store.ErrConflictAmbiguous) {
				t.Fatalf("unexpected refusal class: %v", err)
			}
			if intents := compensationIntents(t, st); len(intents) != 0 {
				t.Fatalf("refusal wrote an intent: %+v", intents)
			}
			after, err := rdb.HGetAll(ctx, seckill.PendingKey(id)).Result()
			if err != nil {
				t.Fatal(err)
			}
			if len(after) != len(before) || rdb.Get(ctx, seckill.StockKey(id)).Val() != stockBefore {
				t.Fatalf("refusal mutated Redis: pending=%v stock=%s", after, rdb.Get(ctx, seckill.StockKey(id)).Val())
			}
		})
	}
}

func TestResolveConflictRecordsIdempotentDurableIntent(t *testing.T) {
	st, rdb, id, ev := conflictFixture(t)
	ctx := context.Background()
	now := time.Now()
	first, err := st.ResolveConflict(ctx, rdb, id, ev.Voucher, now)
	if err != nil {
		t.Fatal(err)
	}
	if first.IntentID == 0 || first.IntentDone || first.ActivityID != id || first.TenantID != ev.TenantID || first.Voucher != ev.Voucher {
		t.Fatalf("result=%+v", first)
	}
	// The resolver must not touch Redis; only the worker applies the unit return.
	if got, _ := rdb.Get(ctx, seckill.StockKey(id)).Result(); got != "9" {
		t.Fatalf("resolver changed stock: %s", got)
	}
	replay, err := st.ResolveConflict(ctx, rdb, id, ev.Voucher, now.Add(time.Second))
	if err != nil || replay.IntentID != first.IntentID {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	intents := compensationIntents(t, st)
	if len(intents) != 1 || intents[0].Kind != store.OutboxCompensate {
		t.Fatalf("intents=%+v", intents)
	}
	intent, err := store.DecodeCompensation(intents[0])
	if err != nil {
		t.Fatal(err)
	}
	if intent.Voucher != ev.Voucher || intent.ActivityID != id || intent.TenantID != ev.TenantID {
		t.Fatalf("intent=%+v", intent)
	}
	// The pending reservation is untouched until the worker runs.
	if !rdb.HExists(ctx, seckill.PendingKey(id), ev.Voucher).Val() {
		t.Fatal("resolver deleted pending")
	}
}

func TestResolveConflictRejectsDifferentSnapshotForSameVoucher(t *testing.T) {
	st, rdb, id, ev := conflictFixture(t)
	ctx := context.Background()
	if _, err := st.ResolveConflict(ctx, rdb, id, ev.Voucher, time.Now()); err != nil {
		t.Fatal(err)
	}
	changed := ev
	changed.PriceCent = 101
	if err := rdb.HSet(ctx, seckill.PendingKey(id), ev.Voucher, mustJSON(t, changed)).Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ResolveConflict(ctx, rdb, id, ev.Voucher, time.Now()); !errors.Is(err, store.ErrOutboxPayloadConflict) {
		t.Fatalf("different snapshot accepted: %v", err)
	}
	// The conflicting transaction must roll back completely: still exactly one
	// intent and stock untouched.
	if intents := compensationIntents(t, st); len(intents) != 1 {
		t.Fatalf("conflicting resolve wrote extra intents: %d", len(intents))
	}
	if got := rdb.Get(ctx, seckill.StockKey(id)).Val(); got != "9" {
		t.Fatalf("conflicting resolve moved stock: %s", got)
	}
}

package consumer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/consumer"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/redis/go-redis/v9"
)

// buyerConflictFixture reproduces the exact BuyerConflict state: the buyer owns a
// durable ticket for the activity, and a second reservation for the same buyer is
// sitting in the pending Hash with its stock unit deducted.
func buyerConflictFixture(t *testing.T) (*store.Store, *redis.Client, uint64, seckill.OrderEvent) {
	t.Helper()
	ctx := context.Background()
	st, rdb, _ := storetest.New(t)
	id := storetest.SeedWarmActivity(t, st, rdb, 4)
	loser := event(id, '1')
	winner := event(id, '2')
	// BuyerConflict means the SAME buyer already owns a durable ticket; only the
	// voucher differs. The event helper derives tenant from seq, so align it.
	winner.TenantID = loser.TenantID
	if _, err := st.PersistOrder(ctx, winner); err != nil {
		t.Fatalf("seed durable winner: %v", err)
	}
	// The pending payload must be the exact stored string: compare-delete is byte-exact.
	if err := rdb.HSet(ctx, seckill.PendingKey(id), loser.Voucher, string(message(loser, 9).Value)).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(ctx, seckill.BuyerKey(id), loser.TenantID, loser.Voucher).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.Set(ctx, seckill.StockKey(id), 3, 0).Err(); err != nil {
		t.Fatal(err)
	}
	return st, rdb, id, loser
}

func TestCompensationReturnsUnitExactlyOnceAndUnblocksEnd(t *testing.T) {
	ctx := context.Background()
	st, rdb, id, loser := buyerConflictFixture(t)
	h := consumer.NewHandler(st, rdb, logger(io.Discard))

	// End is blocked by the live pending reservation before any recovery.
	if err := st.End(ctx, rdb, id, time.Now()); !errors.Is(err, store.ErrEndBlocked) {
		t.Fatalf("End before recovery: %v", err)
	}
	if _, err := st.ResolveConflict(ctx, rdb, id, loser.Voucher, time.Now()); err != nil {
		t.Fatal(err)
	}
	// The intent alone does not return stock.
	if got := rdb.Get(ctx, seckill.StockKey(id)).Val(); got != "3" {
		t.Fatalf("resolver moved stock: %s", got)
	}
	// First worker pass applies the compensation; a restart replays it.
	for pass := 0; pass < 2; pass++ {
		if err := h.ProcessCompensate(ctx, time.Now()); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
	}
	if got := rdb.Get(ctx, seckill.StockKey(id)).Val(); got != "4" {
		t.Fatalf("stock=%s want 4 after exactly-once return", got)
	}
	if rdb.HExists(ctx, seckill.PendingKey(id), loser.Voucher).Val() {
		t.Fatal("pending survived compensation")
	}
	if !rdb.HExists(ctx, seckill.BuyerKey(id), strconv.FormatUint(loser.TenantID, 10)).Val() {
		t.Fatal("buyer uniqueness mark cleared by compensation")
	}
	var status int8
	if err := st.DB().Table("seckill_outbox").Where("voucher_no=? AND kind=?", loser.Voucher, store.OutboxCompensate).Pluck("status", &status).Error; err != nil || status != 2 {
		t.Fatalf("intent status=%d err=%v", status, err)
	}
	// The winner is still live, so End stays blocked by that ticket only; once it
	// is settled the activity can end.
	if err := st.DB().Exec("UPDATE seckill_orders SET status=? WHERE activity_id=?", store.SeckillTimeout, id).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Exec("DELETE FROM seckill_outbox WHERE kind=?", store.OutboxCreateOrder).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.End(ctx, rdb, id, time.Now()); err != nil {
		t.Fatalf("End after resolution: %v", err)
	}
}

func TestCompensationRetainsOrdinaryUncertainPending(t *testing.T) {
	ctx := context.Background()
	st, rdb, id, loser := buyerConflictFixture(t)
	h := consumer.NewHandler(st, rdb, logger(io.Discard))
	// An unrelated reservation for a different buyer is uncertain, not conflicted.
	other := event(id, '3')
	other.TenantID = loser.TenantID + 100
	if err := rdb.HSet(ctx, seckill.PendingKey(id), other.Voucher, string(message(other, 10).Value)).Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ResolveConflict(ctx, rdb, id, loser.Voucher, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := h.ProcessCompensate(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !rdb.HExists(ctx, seckill.PendingKey(id), other.Voucher).Val() {
		t.Fatal("unrelated uncertain pending was removed")
	}
	var compensations int64
	if err := st.DB().Table("seckill_outbox").Where("kind=?", store.OutboxCompensate).Count(&compensations).Error; err != nil || compensations != 1 {
		t.Fatalf("compensations=%d err=%v", compensations, err)
	}
}

func TestCompensationRefusesBeforeAnyRedisMutation(t *testing.T) {
	ctx := context.Background()
	st, rdb, id, loser := buyerConflictFixture(t)
	h := consumer.NewHandler(st, rdb, logger(io.Discard))
	// No intent yet: the worker must not act, even though a BuyerConflict exists.
	if err := h.ProcessCompensate(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := rdb.Get(ctx, seckill.StockKey(id)).Val(); got != "3" {
		t.Fatalf("worker acted without intent: %s", got)
	}
	if !rdb.HExists(ctx, seckill.PendingKey(id), loser.Voucher).Val() {
		t.Fatal("worker removed pending without intent")
	}
}

func TestCompensationMalformedIntentSpendsBudgetOnly(t *testing.T) {
	ctx := context.Background()
	st, rdb, id, loser := buyerConflictFixture(t)
	h := consumer.NewHandler(st, rdb, logger(io.Discard))
	// A payload whose embedded pending event no longer matches the row voucher is
	// corrupt: back it off without touching Redis. The payload is valid JSON so the
	// rejection comes from the identity/snapshot cross-check, not JSON parsing.
	badEvent := loser
	badEvent.Voucher = "M20261127120000000099"
	payload, err := json.Marshal(store.CompensationIntent{ActivityID: id, TenantID: loser.TenantID, Voucher: loser.Voucher, PendingEvent: string(message(badEvent, 1).Value)})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Exec("INSERT INTO seckill_outbox (voucher_no,kind,payload,status) VALUES (?,?,?,1)", loser.Voucher, store.OutboxCompensate, string(payload)).Error; err != nil {
		t.Fatal(err)
	}
	if err := h.ProcessCompensate(ctx, time.Now()); err == nil {
		t.Fatal("malformed intent hidden")
	}
	var row struct {
		Status     int8
		RetryCount int
		LastError  string
	}
	if err := st.DB().Table("seckill_outbox").Where("kind=?", store.OutboxCompensate).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Status != 1 || row.RetryCount != 1 || row.LastError == "" {
		t.Fatalf("malformed intent not backed off: %+v", row)
	}
	if got := rdb.Get(ctx, seckill.StockKey(id)).Val(); got != "3" {
		t.Fatalf("malformed intent mutated stock: %s", got)
	}
}

func TestRepublishSkipsCompensatingVoucher(t *testing.T) {
	ctx := context.Background()
	st, rdb, id, loser := buyerConflictFixture(t)
	// Age the pending event past the republish threshold, then authorize recovery.
	aged := loser
	aged.CreatedAtMs = time.Now().Add(-2 * time.Minute).UnixMilli()
	if err := rdb.HSet(ctx, seckill.PendingKey(id), loser.Voucher, string(message(aged, 9).Value)).Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ResolveConflict(ctx, rdb, id, loser.Voucher, time.Now()); err != nil {
		t.Fatal(err)
	}
	prod := &republisher{}
	h := consumer.NewHandler(st, rdb, logger(io.Discard))
	if err := h.ProcessRepublish(ctx, prod, time.Now()); err != nil {
		t.Fatal(err)
	}
	if prod.calls != 0 {
		t.Fatalf("republished a voucher under compensation: %d", prod.calls)
	}
	if !rdb.HExists(ctx, seckill.PendingKey(id), loser.Voucher).Val() {
		t.Fatal("republish removed the pending snapshot")
	}
}

func TestCompensationLoopCancelsAndLogsFailures(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h := consumer.NewHandler(nil, nil, logger(io.Discard))
	h.RunCompensateLoop(ctx, time.Hour)

	st, rdb, id, loser := buyerConflictFixture(t)
	var log bytes.Buffer
	h = consumer.NewHandler(st, rdb, logger(&log))
	// A valid intent whose pending event has already vanished is a checked
	// refusal, surfaced as an error rather than a silent skip.
	payload, err := json.Marshal(store.CompensationIntent{ActivityID: id, TenantID: loser.TenantID, Voucher: loser.Voucher, PendingEvent: string(message(loser, 9).Value)})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Exec("INSERT INTO seckill_outbox (voucher_no,kind,payload,status) VALUES (?,?,?,1)", loser.Voucher, store.OutboxCompensate, string(payload)).Error; err != nil {
		t.Fatal(err)
	}
	if err := rdb.HDel(context.Background(), seckill.PendingKey(id), loser.Voucher).Err(); err != nil {
		t.Fatal(err)
	}
	if err := h.ProcessCompensate(context.Background(), time.Now()); err == nil {
		t.Fatal("missing pending did not surface")
	}
	if !strings.Contains(log.String(), "compensation failed") {
		t.Fatalf("log=%s", log.String())
	}
}

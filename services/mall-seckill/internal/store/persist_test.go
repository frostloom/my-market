package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

func persistEvent(activity uint64) seckill.OrderEvent {
	return seckill.OrderEvent{Voucher: "M20261127120000000001", ActivityID: activity, TenantID: 920601, GoodsID: 9113, PriceCent: 123, FaceCent: 456, BonusCent: 78, ItemType: 2, CreatedAtMs: 1795771200123}
}
func counts(t *testing.T, s *store.Store, activity uint64, tickets, sold, intents int64) {
	t.Helper()
	var gotTickets, gotSold, gotIntents int64
	if err := s.DB().Table("seckill_orders").Count(&gotTickets).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Raw("SELECT sold_stock FROM seckill_activities WHERE id=?", activity).Scan(&gotSold).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Table("seckill_outbox").Count(&gotIntents).Error; err != nil {
		t.Fatal(err)
	}
	if gotTickets != tickets || gotSold != sold || gotIntents != intents {
		t.Fatalf("tickets/sold/intents=%d/%d/%d want %d/%d/%d", gotTickets, gotSold, gotIntents, tickets, sold, intents)
	}
}
func TestPersistOrderWritesTicketCounterAndOutbox(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	ev := persistEvent(storetest.SeedActivity(t, s, 3, 0))
	payload, _ := json.Marshal(ev)
	if err := rdb.HSet(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher, payload).Err(); err != nil {
		t.Fatal(err)
	}
	result, err := s.PersistOrder(ctx, ev)
	if err != nil || result != store.Persisted {
		t.Fatalf("result=%v err=%v", result, err)
	}
	counts(t, s, ev.ActivityID, 1, 1, 1)
	ticket, err := s.GetTicket(ctx, ev.Voucher)
	if err != nil || ticket == nil {
		t.Fatalf("ticket=%+v err=%v", ticket, err)
	}
	if ticket.Status != store.SeckillPendingPayment || ticket.CreatedAt.UnixMilli() != ev.CreatedAtMs {
		t.Fatalf("ticket=%+v", ticket)
	}
	rows, err := s.PullOutbox(ctx, store.OutboxCreateOrder, time.Now().Add(time.Hour), 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	var got seckill.OrderEvent
	if err := json.Unmarshal(rows[0].Payload, &got); err != nil {
		t.Fatal(err)
	}
	if got != ev {
		t.Fatalf("snapshot=%+v want %+v", got, ev)
	}
	// PersistOrder is SQL-only: pending cannot be removed before the handler observes commit.
	if !rdb.HExists(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher).Val() {
		t.Fatal("store removed Redis pending")
	}
}
func TestPersistOrderDuplicateDeliveryIsIdempotent(t *testing.T) {
	s, _, _ := storetest.New(t)
	ev := persistEvent(storetest.SeedActivity(t, s, 1, 0))
	ctx := context.Background()
	if _, err := s.PersistOrder(ctx, ev); err != nil {
		t.Fatal(err)
	}
	result, err := s.PersistOrder(ctx, ev)
	if err != nil || result != store.AlreadyPersisted {
		t.Fatalf("result=%v err=%v", result, err)
	}
	counts(t, s, ev.ActivityID, 1, 1, 1)
}
func TestPersistOrderDuplicateVoucherComparesFullSnapshot(t *testing.T) {
	s, _, _ := storetest.New(t)
	ev := persistEvent(storetest.SeedActivity(t, s, 20, 0))
	ctx := context.Background()
	if _, err := s.PersistOrder(ctx, ev); err != nil {
		t.Fatal(err)
	}
	mutations := map[string]func(*seckill.OrderEvent){
		"activity": func(e *seckill.OrderEvent) { e.ActivityID++ }, "tenant": func(e *seckill.OrderEvent) { e.TenantID++ }, "goods": func(e *seckill.OrderEvent) { e.GoodsID++ },
		"price": func(e *seckill.OrderEvent) { e.PriceCent++ }, "face": func(e *seckill.OrderEvent) { e.FaceCent++ }, "bonus": func(e *seckill.OrderEvent) { e.BonusCent++ }, "type": func(e *seckill.OrderEvent) { e.ItemType = 1 }, "created": func(e *seckill.OrderEvent) { e.CreatedAtMs++ },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			changed := ev
			mutate(&changed)
			_, err := s.PersistOrder(ctx, changed)
			if !errors.Is(err, store.ErrVoucherConflict) {
				t.Fatalf("err=%v", err)
			}
			counts(t, s, ev.ActivityID, 1, 1, 1)
		})
	}
	if err := s.DB().Exec("DELETE FROM seckill_outbox").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.PersistOrder(ctx, ev); !errors.Is(err, store.ErrVoucherConflict) {
		t.Fatalf("missing immutable intent: %v", err)
	}
}
func TestPersistOrderBuyerConflictDoesNotRestock(t *testing.T) {
	s, _, _ := storetest.New(t)
	ev := persistEvent(storetest.SeedActivity(t, s, 2, 1))
	row := store.SeckillOrderRow{VoucherNo: "M20261127120000000002", ActivityID: ev.ActivityID, TenantID: ev.TenantID, Status: store.SeckillTimeout, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := s.DB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	result, err := s.PersistOrder(context.Background(), ev)
	if err != nil || result != store.BuyerConflict {
		t.Fatalf("result=%v err=%v", result, err)
	}
	counts(t, s, ev.ActivityID, 1, 1, 0)
}
func TestPersistOrderRespectsStockCeiling(t *testing.T) {
	s, _, _ := storetest.New(t)
	ev := persistEvent(storetest.SeedActivity(t, s, 1, 1))
	if _, err := s.PersistOrder(context.Background(), ev); !errors.Is(err, store.ErrStockCeiling) {
		t.Fatalf("err=%v", err)
	}
	counts(t, s, ev.ActivityID, 0, 1, 0)
}
func TestPersistOrderOutboxFailureRollsBackAllWrites(t *testing.T) {
	s, _, _ := storetest.New(t)
	ev := persistEvent(storetest.SeedActivity(t, s, 2, 0))
	if err := s.DB().Exec("DROP TABLE seckill_outbox").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.PersistOrder(context.Background(), ev); err == nil {
		t.Fatal("outbox error swallowed")
	}
	var tickets, sold int64
	s.DB().Table("seckill_orders").Count(&tickets)
	s.DB().Raw("SELECT sold_stock FROM seckill_activities WHERE id=?", ev.ActivityID).Scan(&sold)
	if tickets != 0 || sold != 0 {
		t.Fatalf("partial commit %d/%d", tickets, sold)
	}
}
func TestPersistOrderConcurrentDuplicateWinner(t *testing.T) {
	s, _, _ := storetest.New(t)
	ev := persistEvent(storetest.SeedActivity(t, s, 2, 0))
	start := make(chan struct{})
	errs := make(chan error, 2)
	results := make(chan store.PersistResult, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			result, err := s.PersistOrder(context.Background(), ev)
			results <- result
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	a, b := <-results, <-results
	if a+b != store.Persisted+store.AlreadyPersisted || a == b {
		t.Fatalf("results %v/%v", a, b)
	}
	counts(t, s, ev.ActivityID, 1, 1, 1)
}
func TestOneCentReservationSnapshotPersistsUnchanged(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 27, 12, 0, 0, 123000000, time.UTC)
	activity := storetest.SeedActivity(t, s, 3, 0)
	if err := s.DB().Exec("UPDATE seckill_activities SET seckill_price_cent=1, start_at=?, end_at=? WHERE id=?", now.Add(-time.Minute), now.Add(time.Hour), activity).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.Warmup(ctx, rdb, activity, now); err != nil {
		t.Fatal(err)
	}
	res, code, err := seckill.Reserve(ctx, rdb, activity, 920601, "M"+now.Format("20060102150405"), now)
	if err != nil || code != seckill.ReserveOK {
		t.Fatalf("code=%d err=%v", code, err)
	}
	payload, err := rdb.HGet(ctx, seckill.PendingKey(activity), res.Voucher).Result()
	if err != nil {
		t.Fatal(err)
	}
	want := seckill.OrderEvent{Voucher: res.Voucher, ActivityID: activity, TenantID: 920601, GoodsID: 9113, PriceCent: 1, FaceCent: 0, BonusCent: 0, ItemType: 1, CreatedAtMs: now.UnixMilli()}
	decoded, err := store.DecodeOrderEvent([]byte(payload))
	if err != nil || decoded != want || res.Event != want {
		t.Fatalf("decoded=%+v reserve=%+v want=%+v err=%v", decoded, res.Event, want, err)
	}
	if err := store.ValidateOrderEvent(decoded); err != nil {
		t.Fatal(err)
	}
	// Changes after acceptance cannot enrich/reprice the immutable event.
	if err := s.DB().Exec("UPDATE goods SET price_cent=99, face_value_cent=88, bonus_cent=77 WHERE id=9113").Error; err != nil {
		t.Fatal(err)
	}
	result, err := s.PersistOrder(ctx, decoded)
	if err != nil || result != store.Persisted {
		t.Fatalf("result=%v err=%v", result, err)
	}
	counts(t, s, activity, 1, 1, 1)
	rows, err := s.PullOutbox(ctx, store.OutboxCreateOrder, time.Now().Add(time.Hour), 1)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	committed, err := store.DecodeOrderEvent(rows[0].Payload)
	if err != nil || committed != want {
		t.Fatalf("committed=%+v want=%+v err=%v", committed, want, err)
	}
	if pending, err := rdb.HGet(ctx, seckill.PendingKey(activity), res.Voucher).Result(); err != nil || pending != payload {
		t.Fatalf("SQL persistence changed pending: %q err=%v", pending, err)
	}
}

func TestPersistOrderSemanticValidationBeforeSQL(t *testing.T) {
	ev := persistEvent(1)
	cases := map[string]func(*seckill.OrderEvent){
		"voucher_length": func(e *seckill.OrderEvent) { e.Voucher = "bad" }, "voucher_date": func(e *seckill.OrderEvent) { e.Voucher = "M20260230120000000001" }, "voucher_zero_seq": func(e *seckill.OrderEvent) { e.Voucher = "M20261127120000000000" },
		"activity": func(e *seckill.OrderEvent) { e.ActivityID = 0 }, "tenant": func(e *seckill.OrderEvent) { e.TenantID = 1 << 53 }, "goods": func(e *seckill.OrderEvent) { e.GoodsID = 0 },
		"zero_credit": func(e *seckill.OrderEvent) { e.ItemType, e.FaceCent, e.BonusCent = 2, 0, 0 },
		"zero_price":  func(e *seckill.OrderEvent) { e.PriceCent = 0 }, "negative_price": func(e *seckill.OrderEvent) { e.PriceCent = -1 }, "large_face": func(e *seckill.OrderEvent) { e.FaceCent = 100000000000000 }, "negative_bonus": func(e *seckill.OrderEvent) { e.BonusCent = -1 }, "credit_overflow": func(e *seckill.OrderEvent) { e.FaceCent = 99999999999999 }, "type": func(e *seckill.OrderEvent) { e.ItemType = 3 }, "created": func(e *seckill.OrderEvent) { e.CreatedAtMs = 0 }, "created_range": func(e *seckill.OrderEvent) { e.CreatedAtMs = 253402300800000 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			changed := ev
			mutate(&changed)
			_, err := (*store.Store)(nil).PersistOrder(context.Background(), changed)
			if !errors.Is(err, store.ErrInvalidEvent) {
				t.Fatalf("%s: %v", name, err)
			}
		})
	}
	for i, raw := range []string{`null`, `{}`, `{"voucher":"x"}`, `{"activity_id":1.2}`, fmt.Sprintf(`{"voucher":%q}`, ev.Voucher)} {
		t.Run(fmt.Sprintf("decode_%d", i), func(t *testing.T) {
			if _, err := store.DecodeOrderEvent([]byte(raw)); err == nil {
				t.Fatal("invalid accepted")
			}
		})
	}
}

package consumer_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/consumer"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"gorm.io/gorm"
)

type republisher struct {
	calls    int
	payloads [][]byte
	err      error
}

func (p *republisher) Publish(ctx context.Context, key string, b []byte) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("publish unbounded")
	}
	p.calls++
	p.payloads = append(p.payloads, append([]byte(nil), b...))
	return p.err
}
func TestRepublishStalePending(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	ev := event(storetest.SeedActivity(t, s, 3, 0), '1')
	now := time.UnixMilli(ev.CreatedAtMs).Add(61 * time.Second)
	b, _ := json.Marshal(ev)
	if err := rdb.HSet(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher, b).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(ctx, seckill.BuyerKey(ev.ActivityID), ev.TenantID, ev.Voucher).Err(); err != nil {
		t.Fatal(err)
	}
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	p := &republisher{err: errors.New("uncertain")}
	for i := 0; i < 4; i++ {
		_ = h.ProcessRepublish(ctx, p, now)
	}
	if p.calls != 3 {
		t.Fatalf("calls=%d", p.calls)
	}
	for _, got := range p.payloads {
		if string(got) != string(b) {
			t.Fatal("changed original snapshot")
		}
	}
	if _, err := s.PersistOrder(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if err := h.ProcessRepublish(ctx, p, now); err != nil {
		t.Fatal(err)
	}
	if p.calls != 3 || rdb.HExists(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher).Val() || rdb.HExists(ctx, seckill.PendingTriesKey(ev.ActivityID), ev.Voucher).Val() {
		t.Fatal("persisted cleanup failed")
	}
}
func TestRepublishValidationCollisionAndFreshKeepPending(t *testing.T) {
	for _, kind := range []string{"fresh", "zero_price", "missingfield", "wrongactivity", "wrongvoucher", "collision"} {
		t.Run(kind, func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			ctx := context.Background()
			ev := event(storetest.SeedActivity(t, s, 3, 0), '1')
			now := time.UnixMilli(ev.CreatedAtMs).Add(61 * time.Second)
			key := seckill.PendingKey(ev.ActivityID)
			voucher := ev.Voucher
			if kind == "fresh" {
				now = time.UnixMilli(ev.CreatedAtMs).Add(59 * time.Second)
			}
			if kind == "collision" {
				if _, err := s.PersistOrder(ctx, ev); err != nil {
					t.Fatal(err)
				}
				ev.PriceCent++
			}
			if kind == "zero_price" {
				ev.PriceCent = 0
			}
			if kind == "wrongactivity" {
				ev.ActivityID++
			}
			if kind == "wrongvoucher" {
				voucher = "M20261127120000000002"
			}
			b, _ := json.Marshal(ev)
			if kind == "missingfield" {
				var fields map[string]any
				if err := json.Unmarshal(b, &fields); err != nil {
					t.Fatal(err)
				}
				delete(fields, "bonus_cent")
				b, _ = json.Marshal(fields)
			}
			if err := rdb.HSet(ctx, key, voucher, b).Err(); err != nil {
				t.Fatal(err)
			}
			h := consumer.NewHandler(s, rdb, logger(io.Discard))
			p := &republisher{}
			_ = h.ProcessRepublish(ctx, p, now)
			if p.calls != 0 || !rdb.HExists(ctx, key, voucher).Val() {
				t.Fatal("unsafe publish or cleanup")
			}
			if rdb.HExists(ctx, seckill.PendingTriesKey(ev.ActivityID), voucher).Val() {
				t.Fatal("invalid counted")
			}
		})
	}
}
func TestRestockTimeoutSweepAndSyncKeepBuyerExactlyOnce(t *testing.T) {
	for _, syncFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(syncFirst), func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			ctx := context.Background()
			ev := event(storetest.SeedWarmActivity(t, s, rdb, 1), '1')
			ev.CreatedAtMs = time.Now().Add(-16 * time.Minute).UnixMilli()
			if _, err := s.PersistOrder(ctx, ev); err != nil {
				t.Fatal(err)
			}
			if err := rdb.Set(ctx, seckill.StockKey(ev.ActivityID), 0, 0).Err(); err != nil {
				t.Fatal(err)
			}
			if err := rdb.HSet(ctx, seckill.BuyerKey(ev.ActivityID), ev.TenantID, ev.Voucher).Err(); err != nil {
				t.Fatal(err)
			}
			orders := &storetest.FakeOrderState{}
			if syncFirst {
				orders.StateFn = func(context.Context, *mallv1.GetSeckillOrderStateReq) (*mallv1.SeckillOrderStateReply, error) {
					return &mallv1.SeckillOrderStateReply{Exists: true, Kind: 3, Status: "closed", ClosedReason: "timeout"}, nil
				}
				if _, err := s.SyncTicketStates(ctx, orders, time.Now(), 100); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.CloseTimedOutSeckill(ctx, orders, time.Now(), 100); err != nil {
				t.Fatal(err)
			}
			h := consumer.NewHandler(s, rdb, logger(io.Discard))
			for i := 0; i < 2; i++ {
				if err := h.ProcessRestock(ctx, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if rdb.Get(ctx, seckill.StockKey(ev.ActivityID)).Val() != "1" || !rdb.HExists(ctx, seckill.BuyerKey(ev.ActivityID), fmt.Sprint(ev.TenantID)).Val() {
				t.Fatal("stock/buyer")
			}
			var count int64
			if err := s.DB().Table("seckill_outbox").Where("kind=2 AND status=2").Count(&count).Error; err != nil || count != 1 {
				t.Fatal(count, err)
			}
		})
	}
}
func TestRestockTransientTicketReadPreservesRetryBudget(t *testing.T) {
	for _, mode := range []string{"sql", "context"} {
		t.Run(mode, func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			ctx := context.Background()
			ev := event(storetest.SeedWarmActivity(t, s, rdb, 1), '1')
			ev.CreatedAtMs = time.Now().Add(-16 * time.Minute).UnixMilli()
			if _, err := s.PersistOrder(ctx, ev); err != nil {
				t.Fatal(err)
			}
			if _, err := s.CloseTimedOutSeckill(ctx, &storetest.FakeOrderState{}, time.Now(), 100); err != nil {
				t.Fatal(err)
			}
			if err := rdb.Set(ctx, seckill.StockKey(ev.ActivityID), 0, 0).Err(); err != nil {
				t.Fatal(err)
			}
			var before struct {
				Status     int8
				RetryCount int
				LastError  string
				NextRunAt  time.Time
			}
			if err := s.DB().Table("seckill_outbox").Where("kind=2").Take(&before).Error; err != nil {
				t.Fatal(err)
			}
			assertUnchanged := func() {
				t.Helper()
				after := before
				if err := s.DB().Table("seckill_outbox").Where("kind=2").Take(&after).Error; err != nil {
					t.Fatal(err)
				}
				if after.Status != 1 || after != before {
					t.Fatalf("transient consumed intent: before=%+v after=%+v", before, after)
				}
				if stock, err := rdb.Get(ctx, seckill.StockKey(ev.ActivityID)).Result(); err != nil || stock != "0" {
					t.Fatalf("stock=%s err=%v", stock, err)
				}
				if n, err := rdb.SCard(ctx, seckill.RestockKey(ev.ActivityID)).Result(); err != nil || n != 0 {
					t.Fatalf("anchor=%d err=%v", n, err)
				}
			}
			injected := errors.New("task7 transient ticket SQL read")
			if mode == "context" {
				injected = context.Canceled
			}
			calls := 0
			name := "test:task7-ticket-read"
			if err := s.DB().Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
				if tx.Statement.Table == "seckill_orders" {
					calls++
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
			h := consumer.NewHandler(s, rdb, logger(io.Discard))
			// Future pass time ensures even the old backoff would run every time,
			// rather than accidentally hiding its five-retry exhaustion.
			for i := 0; i < 7; i++ {
				if err := h.ProcessRestock(ctx, time.Now().Add(time.Hour)); !errors.Is(err, injected) {
					t.Fatalf("pass %d: %v", i, err)
				}
				assertUnchanged()
			}
			if calls != 7 || h.Stats().OutboxErrors != 7 {
				t.Fatalf("calls=%d stats=%+v", calls, h.Stats())
			}
			if err := s.DB().Callback().Query().Remove(name); err != nil {
				t.Fatal(err)
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if err := h.ProcessRestock(cancelled, time.Now()); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			assertUnchanged()
			for i := 0; i < 2; i++ {
				if err := h.ProcessRestock(ctx, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			after := before
			if err := s.DB().Table("seckill_outbox").Where("kind=2").Take(&after).Error; err != nil {
				t.Fatal(err)
			}
			if after.Status != 2 || after.RetryCount != before.RetryCount || after.LastError != before.LastError {
				t.Fatalf("recovery=%+v", after)
			}
			if stock, err := rdb.Get(ctx, seckill.StockKey(ev.ActivityID)).Result(); err != nil || stock != "1" {
				t.Fatalf("recovered stock=%s err=%v", stock, err)
			}
			if n, err := rdb.SCard(ctx, seckill.RestockKey(ev.ActivityID)).Result(); err != nil || n != 1 {
				t.Fatalf("recovered anchor=%d err=%v", n, err)
			}
		})
	}
}

func TestRestockFailureRecoveryAndValidation(t *testing.T) {
	for _, kind := range []string{"missing", "corrupt", "markdone", "invalid", "unauthorized"} {
		t.Run(kind, func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			ctx := context.Background()
			ev := event(storetest.SeedWarmActivity(t, s, rdb, 1), '1')
			ev.CreatedAtMs = time.Now().Add(-16 * time.Minute).UnixMilli()
			if _, err := s.PersistOrder(ctx, ev); err != nil {
				t.Fatal(err)
			}
			if _, err := s.CloseTimedOutSeckill(ctx, &storetest.FakeOrderState{}, time.Now(), 100); err != nil {
				t.Fatal(err)
			}
			if err := rdb.Set(ctx, seckill.StockKey(ev.ActivityID), 0, 0).Err(); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "missing":
				if err := rdb.Del(ctx, seckill.StockKey(ev.ActivityID)).Err(); err != nil {
					t.Fatal(err)
				}
			case "corrupt":
				if err := rdb.Set(ctx, seckill.StockKey(ev.ActivityID), "broken", 0).Err(); err != nil {
					t.Fatal(err)
				}
			case "markdone":
				if err := s.DB().Exec("CREATE TRIGGER task7_done BEFORE UPDATE ON seckill_outbox FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='mark injected'").Error; err != nil {
					t.Fatal(err)
				}
			case "invalid":
				if err := s.DB().Exec("UPDATE seckill_outbox SET payload=JSON_SET(payload,'$.activity_id','string') WHERE kind=2").Error; err != nil {
					t.Fatal(err)
				}
			case "unauthorized":
				if err := s.DB().Exec("UPDATE seckill_orders SET status=2 WHERE voucher_no=?", ev.Voucher).Error; err != nil {
					t.Fatal(err)
				}
			}
			h := consumer.NewHandler(s, rdb, logger(io.Discard))
			if err := h.ProcessRestock(ctx, time.Now()); err == nil {
				t.Fatal("failure hidden")
			}
			if kind == "markdone" {
				if err := s.DB().Exec("DROP TRIGGER task7_done").Error; err != nil {
					t.Fatal(err)
				}
				if err := h.ProcessRestock(ctx, time.Now()); err != nil {
					t.Fatal(err)
				}
				if rdb.Get(ctx, seckill.StockKey(ev.ActivityID)).Val() != "1" {
					t.Fatal("double restock")
				}
				return
			}
			var row struct {
				Status     int8
				RetryCount int
				LastError  string
			}
			if err := s.DB().Table("seckill_outbox").Where("kind=2").Take(&row).Error; err != nil {
				t.Fatal(err)
			}
			if row.LastError == "" || row.Status == 2 {
				t.Fatalf("failure not durable: %+v", row)
			}
			if kind == "missing" {
				if rdb.Exists(ctx, seckill.StockKey(ev.ActivityID)).Val() != 0 || !strings.Contains(row.LastError, "stock key missing") {
					t.Fatal("key recreated or failure lost")
				}
			}
		})
	}
}
func TestRepublishProgressAndAtomicMaxThree(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	id := storetest.SeedActivity(t, s, 200, 0)
	now := time.Now()
	for i := 1; i <= 121; i++ {
		ev := event(id, '1')
		ev.Voucher = fmt.Sprintf("M20261127120000%06d", i)
		ev.TenantID = 920700 + uint64(i)
		ev.CreatedAtMs = now.Add(-61 * time.Second).UnixMilli()
		b, _ := json.Marshal(ev)
		if err := rdb.HSet(ctx, seckill.PendingKey(id), ev.Voucher, b).Err(); err != nil {
			t.Fatal(err)
		}
		if err := rdb.HSet(ctx, seckill.BuyerKey(id), ev.TenantID, ev.Voucher).Err(); err != nil {
			t.Fatal(err)
		}
	}
	p := &republisher{}
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	for i := 0; i < 4; i++ {
		if err := h.ProcessRepublish(ctx, p, now); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for _, b := range p.payloads {
		var ev seckill.OrderEvent
		if err := json.Unmarshal(b, &ev); err != nil {
			t.Fatal(err)
		}
		seen[ev.Voucher] = true
	}
	if len(seen) != 121 {
		t.Fatalf("later pending starved: %d", len(seen))
	}
	// Independent workers share only Redis' claim, so the global count still caps.
	p2 := &republisher{}
	if err := consumer.NewHandler(s, rdb, logger(io.Discard)).ProcessRepublish(ctx, p2, now); err != nil {
		t.Fatal(err)
	}
	if p.calls+p2.calls > 121*3 {
		t.Fatal("cross-worker max exceeded")
	}
}

func TestRepublishWrongTypesAndOwnerNeverPublish(t *testing.T) {
	for _, kind := range []string{"tries_type", "tries_corrupt", "owner", "buyer_type"} {
		t.Run(kind, func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			ctx := context.Background()
			ev := event(storetest.SeedActivity(t, s, 1, 0), '1')
			b, _ := json.Marshal(ev)
			now := time.UnixMilli(ev.CreatedAtMs).Add(61 * time.Second)
			if err := rdb.HSet(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher, b).Err(); err != nil {
				t.Fatal(err)
			}
			if err := rdb.HSet(ctx, seckill.BuyerKey(ev.ActivityID), ev.TenantID, ev.Voucher).Err(); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "tries_type":
				if err := rdb.Set(ctx, seckill.PendingTriesKey(ev.ActivityID), "bad", 0).Err(); err != nil {
					t.Fatal(err)
				}
			case "tries_corrupt":
				if err := rdb.HSet(ctx, seckill.PendingTriesKey(ev.ActivityID), ev.Voucher, "NaN").Err(); err != nil {
					t.Fatal(err)
				}
			case "owner":
				if err := rdb.HSet(ctx, seckill.BuyerKey(ev.ActivityID), ev.TenantID, "different").Err(); err != nil {
					t.Fatal(err)
				}
			case "buyer_type":
				if err := rdb.Del(ctx, seckill.BuyerKey(ev.ActivityID)).Err(); err != nil {
					t.Fatal(err)
				}
				if err := rdb.Set(ctx, seckill.BuyerKey(ev.ActivityID), "bad", 0).Err(); err != nil {
					t.Fatal(err)
				}
			}
			p := &republisher{}
			if err := consumer.NewHandler(s, rdb, logger(io.Discard)).ProcessRepublish(ctx, p, now); err == nil {
				t.Fatal("bad state hidden")
			}
			if p.calls != 0 || !rdb.HExists(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher).Val() {
				t.Fatal("bad state published/released")
			}
		})
	}
}

func TestHandleTask7CleansTriesAndRetainsCollidingPending(t *testing.T) {
	for _, collision := range []bool{false, true} {
		t.Run(fmt.Sprint(collision), func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			ctx := context.Background()
			ev := event(storetest.SeedActivity(t, s, 1, 0), '1')
			pending := ev
			if collision {
				pending.BonusCent++
			}
			b, _ := json.Marshal(pending)
			if err := rdb.HSet(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher, b).Err(); err != nil {
				t.Fatal(err)
			}
			if err := rdb.HSet(ctx, seckill.PendingTriesKey(ev.ActivityID), ev.Voucher, 2).Err(); err != nil {
				t.Fatal(err)
			}
			h := consumer.NewHandler(s, rdb, logger(io.Discard))
			if err := h.Handle(ctx, message(ev, 1)); err != nil {
				t.Fatal(err)
			}
			if rdb.HExists(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher).Val() != collision || rdb.HExists(ctx, seckill.PendingTriesKey(ev.ActivityID), ev.Voucher).Val() != collision {
				t.Fatal("cleanup lost collision or retained successful tries")
			}
		})
	}
}

func TestTask7LoopsCancelledAndTypedNil(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h := consumer.NewHandler(nil, nil, logger(io.Discard))
	var wg sync.WaitGroup
	for _, run := range []func(){func() { h.RunRestockLoop(ctx, nil, time.Hour) }, func() { h.RunSyncLoop(ctx, nil, time.Hour) }, func() { h.RunTimeoutLoop(ctx, nil, time.Hour) }, func() { h.RunRepublishLoop(ctx, nil, time.Hour) }} {
		wg.Add(1)
		go func(run func()) { defer wg.Done(); run() }(run)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("loops did not cancel")
	}
	s, rdb, _ := storetest.New(t)
	h = consumer.NewHandler(s, rdb, logger(io.Discard))
	var p *republisher
	if err := h.ProcessRepublish(context.Background(), p, time.Now()); err == nil {
		t.Fatal("typed nil producer")
	}
}

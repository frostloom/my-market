package consumer_test

import (
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/consumer"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

// TestTask6b2bFix2ConsumerClockAdvancesBeyond30sAcrossPasses proves the consumer
// clock advances >30s between passes: a second ProcessManagedOutbox 35s later still
// grants a future lease (clock+30s), so a frozen pass-start clock would have handed
// item 2 an already-expired lease. Each item finishes within its own lease.
func TestTask6b2bFix2ConsumerClockAdvancesBeyond30sAcrossPasses(t *testing.T) {
	s, rdb, clean := storetest.New(t)
	defer clean()
	start := time.Now()
	f1 := storetest.SeedManagedIntent(t, s, rdb, 9771, 1, 0, 1000, 5, 8911, storetest.ManagedVoucher(171), start.Add(-30*time.Second))
	f1.AcceptManagedTicket(t, s)
	s.SetManagedTasksEnabled(true)

	clock := &atomic.Int64{}
	clock.Store(start.UnixMilli())
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	h.SetManagedClock(func() time.Time { return time.UnixMilli(clock.Load()) })
	s.SetManagedClock(func() time.Time { return time.UnixMilli(clock.Load()) })

	mkReply := func(r *mallv1.CreateSeckillOrderReq) *mallv1.OrderReply {
		return &mallv1.OrderReply{OrderNo: r.GetVoucher(), Status: "created", AmountCent: r.GetPriceCent(),
			Quote: &mallv1.OrderQuote{Version: 1, Phase: "promotion", AmountCent: r.GetPriceCent(), DiscountDeadlineMs: r.GetEndAtMs(), PaymentDeadlineMs: r.GetEndAtMs() + 1800000}}
	}
	orders := &storetest.FakeOrderState{CreateFn: func(_ context.Context, r *mallv1.CreateSeckillOrderReq) (*mallv1.OrderReply, error) {
		return mkReply(r), nil
	}}
	// Pass 1 at `start`.
	if err := h.ProcessManagedOutbox(context.Background(), orders, start); err != nil {
		t.Fatalf("pass1: %v", err)
	}
	// Advance the real clock 35s (past the first item's 30s lease) and seed a second
	// intent; a frozen pass-start clock would grant it an expired lease.
	clock.Store(start.Add(35 * time.Second).UnixMilli())
	f2 := storetest.SeedManagedIntent(t, s, rdb, 9772, 1, 0, 1000, 5, 8912, storetest.ManagedVoucher(172), start.Add(35*time.Second-30*time.Second))
	f2.AcceptManagedTicket(t, s)
	if err := h.ProcessManagedOutbox(context.Background(), orders, start.Add(35*time.Second)); err != nil {
		t.Fatalf("pass2: %v", err)
	}
	for _, v := range []string{f1.Event.Voucher, f2.Event.Voucher} {
		var status int8
		if err := s.DB().Raw("SELECT status FROM seckill_outbox WHERE voucher_no=? AND kind=1", v).Scan(&status).Error; err != nil {
			t.Fatal(err)
		}
		if status != 2 {
			t.Fatalf("intent %s status=%d want done", v, status)
		}
	}
}

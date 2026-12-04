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

// TestTask6b2bFix1ProcessManagedOutboxFreshClockPerItem proves the managed outbox
// samples a fresh clock per item: the claim for each item writes
// lease_until = actualClock+30s, not the pass-start clock. Under a constant
// pass-start clock item 2's lease would be in the past relative to real elapsed
// time; the fresh per-item clock keeps it valid.
func TestTask6b2bFix1ProcessManagedOutboxFreshClockPerItem(t *testing.T) {
	s, rdb, clean := storetest.New(t)
	defer clean()
	start := time.Now()
	f1 := storetest.SeedManagedIntent(t, s, rdb, 9701, 1, 0, 1000, 5, 8301, storetest.ManagedVoucher(101), start.Add(-30*time.Second))
	f1.AcceptManagedTicket(t, s)
	f2 := storetest.SeedManagedIntent(t, s, rdb, 9702, 1, 0, 1000, 5, 8302, storetest.ManagedVoucher(102), start.Add(-30*time.Second))
	f2.AcceptManagedTicket(t, s)
	s.SetManagedTasksEnabled(true)

	var calls int32
	clock := &atomic.Int64{}
	clock.Store(start.UnixMilli())
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	h.SetManagedClock(func() time.Time { return time.UnixMilli(clock.Load()) })
	s.SetManagedClock(func() time.Time { return time.UnixMilli(clock.Load()) })

	type observed struct {
		voucher                  string
		leaseUntil, clockAtClaim int64
	}
	var seen []observed
	orders := &storetest.FakeOrderState{CreateFn: func(_ context.Context, r *mallv1.CreateSeckillOrderReq) (*mallv1.OrderReply, error) {
		atomic.AddInt32(&calls, 1)
		// While the RPC is in flight the claim has committed: read the lease and the
		// clock at this instant. Each subsequent item advances the clock by 20s.
		var leaseUntil int64
		if err := s.DB().Raw("SELECT lease_until FROM seckill_outbox WHERE voucher_no=? AND kind=1", r.GetVoucher()).Scan(&leaseUntil).Error; err != nil {
			t.Error(err)
		}
		seen = append(seen, observed{voucher: r.GetVoucher(), leaseUntil: leaseUntil, clockAtClaim: clock.Load()})
		clock.Add(20_000)
		return &mallv1.OrderReply{
			OrderNo: r.GetVoucher(), Status: "created", AmountCent: r.GetPriceCent(),
			Quote: &mallv1.OrderQuote{Version: 1, Phase: "promotion", AmountCent: r.GetPriceCent(), DiscountDeadlineMs: r.GetEndAtMs(), PaymentDeadlineMs: r.GetEndAtMs() + 1800000},
		}, nil
	}}
	if err := h.ProcessManagedOutbox(context.Background(), orders, start); err != nil {
		t.Fatalf("managed outbox: %v", err)
	}
	if atomic.LoadInt32(&calls) != 2 {
		t.Fatalf("authority calls=%d want 2", calls)
	}
	for _, o := range seen {
		if o.leaseUntil != o.clockAtClaim+30_000 {
			t.Fatalf("voucher %s lease_until=%d want clockAtClaim(%d)+30000", o.voucher, o.leaseUntil, o.clockAtClaim)
		}
	}
	// The two claims used distinct clocks (second advanced by 20s), proving the
	// clock is sampled per item, not once per pass.
	if seen[0].clockAtClaim == seen[1].clockAtClaim {
		t.Fatal("per-item clock did not advance")
	}
	for _, voucher := range []string{f1.Event.Voucher, f2.Event.Voucher} {
		var status int8
		if err := s.DB().Raw("SELECT status FROM seckill_outbox WHERE voucher_no=? AND kind=1", voucher).Scan(&status).Error; err != nil {
			t.Fatal(err)
		}
		if status != 2 {
			t.Fatalf("intent %s status=%d want done", voucher, status)
		}
	}
}

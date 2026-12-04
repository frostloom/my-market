package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
)

// TestTask6b2bFix2FulfilledThenCancelledStatusOnly proves fulfilled→refunded is a
// status-only transition (Sold unchanged, Reserved 0) and a stale paid observation
// does not revive a Cancelled ticket.
func TestTask6b2bFix2FulfilledThenCancelledStatusOnly(t *testing.T) {
	f, s := task6b2bFixture(t, 9741, 5, 8701, 141)
	f.AcceptManagedTicket(t, s)
	task6b2bSyncUntil(t, s, task6b2bState("fulfilled", ""), f.Event.Voucher, store.SeckillFulfilled)
	fulfilled := task6b2bAllocation(t, s, f.Activity.ID)
	if fulfilled.Sold != 1 || fulfilled.Reserved != 0 {
		t.Fatalf("fulfilled settlement=%+v", fulfilled)
	}
	task6b2bSyncUntil(t, s, task6b2bState("refunded", ""), f.Event.Voucher, store.SeckillCancelled)
	if got := task6b2bTicketStatus(t, s, f.Event.Voucher); got != store.SeckillCancelled {
		t.Fatalf("fulfilled→refunded ticket=%d want cancelled", got)
	}
	if after := task6b2bAllocation(t, s, f.Activity.ID); after != fulfilled {
		t.Fatalf("fulfilled→cancelled moved counters: %+v vs %+v", after, fulfilled)
	}
	// A stale paid observation must not revive the Cancelled ticket.
	task6b2bSyncUntil(t, s, task6b2bState("paid", ""), f.Event.Voucher, store.SeckillCancelled)
	if got := task6b2bTicketStatus(t, s, f.Event.Voucher); got != store.SeckillCancelled {
		t.Fatalf("stale paid revived cancelled ticket: %d", got)
	}
}

// TestTask6b2bFix2ClockOutOfRangeRejected proves a zero/negative/epoch-overflow
// store clock is rejected before any write, leaving the valid intent unchanged.
func TestTask6b2bFix2ClockOutOfRangeRejected(t *testing.T) {
	for name, clock := range map[string]func() time.Time{
		"zero":     func() time.Time { return time.Time{} },
		"negative": func() time.Time { return time.UnixMilli(-1) },
		"overflow": func() time.Time { return time.UnixMilli(253402300799999) }, // +30s would overflow MaxEpochMS
	} {
		t.Run(name, func(t *testing.T) {
			f, s, c := task6b2bFixtureClock(t, 9742, 5, 8702, 142)
			f.AcceptManagedTicket(t, s)
			ctx := context.Background()
			now := time.Now()
			c.Set(now)
			beforeStatus, beforeGen, _, beforeRaw := task6b2bStatus(t, s, f.Event.Voucher)
			c.Set(clock())
			candidate := task6b2bCandidate(t, s, f.OutboxID)
			_, err := s.ClaimManagedCreate(ctx, candidate, now)
			if err == nil {
				t.Fatalf("%s clock accepted", name)
			}
			afterStatus, afterGen, afterOwner, afterRaw := task6b2bStatus(t, s, f.Event.Voucher)
			if afterStatus != beforeStatus || afterGen != beforeGen || afterOwner != "" || afterRaw != beforeRaw {
				t.Fatalf("%s clock mutated valid intent: status=%d gen=%d", name, afterStatus, afterGen)
			}
		})
	}
}

// TestTask6b2bFix2ScanLimitGuard proves scanManagedTickets rejects limit 101 and
// accepts 1 and 100 (enforced before any query via the public pass entry points).
func TestTask6b2bFix2ScanLimitGuard(t *testing.T) {
	f, s := task6b2bFixture(t, 9743, 5, 8703, 143)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	orders := task6b2bState("created", "")
	if _, err := s.SyncManagedTicketStates(ctx, orders, time.Now(), 101); err == nil {
		t.Fatal("sync limit 101 accepted")
	}
	if _, err := s.CloseManagedTimedOutSeckill(ctx, orders, time.Now(), 101); err == nil {
		t.Fatal("timeout limit 101 accepted")
	}
	if _, err := s.SyncManagedTicketStates(ctx, orders, time.Now(), 1); err != nil {
		t.Fatalf("sync limit 1 rejected: %v", err)
	}
	if _, err := s.SyncManagedTicketStates(ctx, orders, time.Now(), 100); err != nil {
		t.Fatalf("sync limit 100 rejected: %v", err)
	}
}

// TestTask6b2bFix2InvalidReplyStaysPending proves an invalid authority reply keeps
// the intent PENDING (not DONE), clears the lease, and sets a future backoff.
func TestTask6b2bFix2InvalidReplyStaysPending(t *testing.T) {
	for name, mutate := range map[string]func(*mallv1.OrderReply){
		"nil_quote": func(r *mallv1.OrderReply) { r.Quote = nil },
		"amount_mismatch": func(r *mallv1.OrderReply) {
			r.Quote.AmountCent = r.Quote.AmountCent + 1
		},
		"wrong_phase":  func(r *mallv1.OrderReply) { r.Quote.Phase = "bogus" },
		"version_zero": func(r *mallv1.OrderReply) { r.Quote.Version = 0 },
		"wrong_window": func(r *mallv1.OrderReply) { r.Quote.PaymentDeadlineMs = r.Quote.DiscountDeadlineMs + 1 },
	} {
		t.Run(name, func(t *testing.T) {
			f, s, clock := task6b2bFixtureClock(t, 9744, 5, 8704, 144)
			f.AcceptManagedTicket(t, s)
			ctx := context.Background()
			now := time.Now()
			clock.Set(now)
			receipt, err := s.ClaimManagedCreate(ctx, task6b2bPull(t, s, now)[0], now)
			if err != nil || receipt == nil {
				t.Fatalf("claim: %v", err)
			}
			reply := task6b2bReply(t, f.Event)
			mutate(reply)
			finishNow := now.Add(5 * time.Second)
			clock.Set(finishNow)
			if err := s.FinishManagedCreate(ctx, receipt, reply, nil, finishNow); err != nil {
				t.Fatalf("finish: %v", err)
			}
			var status int8
			var owner string
			var nextRun time.Time
			if err := s.DB().Raw("SELECT status,lease_owner,next_run_at FROM seckill_outbox WHERE voucher_no=? AND kind=1", f.Event.Voucher).Row().Scan(&status, &owner, &nextRun); err != nil {
				t.Fatal(err)
			}
			if status != 1 || owner != "" {
				t.Fatalf("%s invalid reply not left pending/cleared: status=%d owner=%q", name, status, owner)
			}
			if !nextRun.After(finishNow) {
				t.Fatalf("%s backoff not in the future: next=%v finish=%v", name, nextRun, finishNow)
			}
		})
	}
}

// TestTask6b2bFix2ValidReplyStillDone proves a valid reply still completes.
func TestTask6b2bFix2ValidReplyStillDone(t *testing.T) {
	f, s, clock := task6b2bFixtureClock(t, 9745, 5, 8705, 145)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	now := time.Now()
	clock.Set(now)
	receipt, err := s.ClaimManagedCreate(ctx, task6b2bPull(t, s, now)[0], now)
	if err != nil || receipt == nil {
		t.Fatalf("claim: %v", err)
	}
	if err := s.FinishManagedCreate(ctx, receipt, task6b2bReply(t, f.Event), nil, now); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if _, _, _, _, status, _ := task6b2bLeaseRow(t, s, f.Event.Voucher); status != 2 {
		t.Fatalf("valid reply status=%d want done", status)
	}
	_ = errors.Is
}

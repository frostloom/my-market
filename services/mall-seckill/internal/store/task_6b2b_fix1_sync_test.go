package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

func task6b2bState(status, reason string) *storetest.FakeOrderState {
	return &storetest.FakeOrderState{StateFn: func(context.Context, *mallv1.GetSeckillOrderStateReq) (*mallv1.SeckillOrderStateReply, error) {
		return &mallv1.SeckillOrderStateReply{Exists: true, Kind: 3, Status: status, ClosedReason: reason}, nil
	}}
}

// task6b2bSyncUntil runs the managed sync repeatedly (the keyset cursor only wraps
// on an empty page) until the ticket reaches want or a bound is hit.
func task6b2bSyncUntil(t *testing.T, s *store.Store, orders *storetest.FakeOrderState, voucher string, want int8) {
	t.Helper()
	for i := 0; i < 5; i++ {
		if _, err := s.SyncManagedTicketStates(context.Background(), orders, time.Now(), 100); err != nil {
			t.Fatalf("sync: %v", err)
		}
		if task6b2bTicketStatus(t, s, voucher) == want {
			return
		}
	}
	t.Fatalf("ticket %s never reached status %d", voucher, want)
}

// TestTask6b2bFix1RefundAndUserCloseReachCancelled proves refunded and explicit
// user-close advance a pending ticket to SeckillCancelled (not Paid) with the
// reserved→sold move exactly once; paid/fulfilled→cancelled is status-only.
func TestTask6b2bFix1RefundAndUserCloseReachCancelled(t *testing.T) {
	for _, tc := range []struct {
		name, status, reason string
	}{
		{"refunded", "refunded", ""},
		{"user_close", "closed", "user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, s := task6b2bFixture(t, 9681, 5, 7901, 81)
			f.AcceptManagedTicket(t, s)
			ctx := context.Background()
			before := task6b2bAllocation(t, s, f.Activity.ID)
			task6b2bSyncUntil(t, s, task6b2bState(tc.status, tc.reason), f.Event.Voucher, store.SeckillCancelled)
			if got := task6b2bTicketStatus(t, s, f.Event.Voucher); got != store.SeckillCancelled {
				t.Fatalf("%s ticket status=%d want cancelled", tc.name, got)
			}
			after := task6b2bAllocation(t, s, f.Activity.ID)
			if after.Reserved != before.Reserved-1 || after.Sold != before.Sold+1 || after.Version != before.Version+1 {
				t.Fatalf("%s settlement before=%+v after=%+v", tc.name, before, after)
			}
			// Repeat is a no-op.
			if _, err := s.SyncManagedTicketStates(ctx, task6b2bState(tc.status, tc.reason), time.Now(), 100); err != nil {
				t.Fatal(err)
			}
			if again := task6b2bAllocation(t, s, f.Activity.ID); again != after {
				t.Fatal("repeat moved counters")
			}
		})
	}
}

// TestTask6b2bFix1PaidThenCancelledStatusOnly proves an already-paid ticket moving
// to refunded/cancelled is a status-only transition with no extra allocation move.
func TestTask6b2bFix1PaidThenCancelledStatusOnly(t *testing.T) {
	f, s := task6b2bFixture(t, 9682, 5, 7902, 82)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	if _, err := s.SyncManagedTicketStates(ctx, task6b2bState("paid", ""), time.Now(), 100); err != nil {
		t.Fatal(err)
	}
	paid := task6b2bAllocation(t, s, f.Activity.ID)
	if paid.Sold != 1 || paid.Reserved != 0 {
		t.Fatalf("paid settlement=%+v", paid)
	}
	task6b2bSyncUntil(t, s, task6b2bState("refunded", ""), f.Event.Voucher, store.SeckillCancelled)
	if got := task6b2bTicketStatus(t, s, f.Event.Voucher); got != store.SeckillCancelled {
		t.Fatalf("paid→refunded ticket=%d want cancelled", got)
	}
	if after := task6b2bAllocation(t, s, f.Activity.ID); after != paid {
		t.Fatalf("paid→cancelled moved counters: %+v vs %+v", after, paid)
	}
}

// TestTask6b2bFix1UnknownCloseReasonRejected proves an unknown closed reason is
// rejected with zero effect, not blanket-refunded.
func TestTask6b2bFix1UnknownCloseReasonRejected(t *testing.T) {
	f, s := task6b2bFixture(t, 9683, 5, 7903, 83)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	before := task6b2bAllocation(t, s, f.Activity.ID)
	if _, err := s.SyncManagedTicketStates(ctx, task6b2bState("closed", "weird"), time.Now(), 100); err == nil {
		t.Fatal("unknown close reason accepted")
	}
	if got := task6b2bTicketStatus(t, s, f.Event.Voucher); got != store.SeckillPendingPayment {
		t.Fatalf("unknown close mutated ticket: %d", got)
	}
	if after := task6b2bAllocation(t, s, f.Activity.ID); after != before {
		t.Fatal("unknown close mutated counters")
	}
}

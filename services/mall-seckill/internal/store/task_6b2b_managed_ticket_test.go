package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

// task6b2bAuthority returns a fake authority whose state/expire are scripted.
func task6b2bAuthority(status, reason string, expired bool) *storetest.FakeOrderState {
	return &storetest.FakeOrderState{
		StateFn: func(context.Context, *mallv1.GetSeckillOrderStateReq) (*mallv1.SeckillOrderStateReply, error) {
			return &mallv1.SeckillOrderStateReply{Exists: true, Kind: 3, Status: status, ClosedReason: reason}, nil
		},
		ExpireFn: func(context.Context, *mallv1.ExpireSeckillOrderReq) (*mallv1.ExpireSeckillOrderReply, error) {
			if !expired {
				return &mallv1.ExpireSeckillOrderReply{Expired: false, Status: "created"}, nil
			}
			return &mallv1.ExpireSeckillOrderReply{Expired: true, Status: "closed", ClosedReason: "timeout"}, nil
		},
	}
}

func task6b2bAllocation(t *testing.T, s *store.Store, activityID uint64) store.AllocationRow {
	t.Helper()
	var row store.AllocationRow
	if err := s.DB().Where("activity_id=?", activityID).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func task6b2bTicketStatus(t *testing.T, s *store.Store, voucher string) int8 {
	t.Helper()
	ticket, err := s.GetTicket(context.Background(), voucher)
	if err != nil || ticket == nil {
		t.Fatalf("ticket %s: %+v %v", voucher, ticket, err)
	}
	return ticket.Status
}

func task6b2bSoldStock(t *testing.T, s *store.Store, activityID uint64) int32 {
	t.Helper()
	var sold int32
	if err := s.DB().Raw("SELECT sold_stock FROM seckill_activities WHERE id=?", activityID).Scan(&sold).Error; err != nil {
		t.Fatal(err)
	}
	return sold
}

// task6b2bUnitReturns counts only the per-voucher kind1 unit returns, never the
// single kind2 stop budget return.
func task6b2bUnitReturns(t *testing.T, s *store.Store, allocationID uint64) int64 {
	t.Helper()
	var n int64
	if err := s.DB().Table("mall_inventory_returns").Where("allocation_id=? AND kind=1", allocationID).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

// TestTask6b2bManagedTimeoutReturnsUnitOnce proves the late cross-D close returns
// exactly one unit: ticket→timeout, sold_stock decremented once, kind1 terminal
// return, and a repeated pass is a ledger-only no-op.
func TestTask6b2bManagedTimeoutReturnsUnitOnce(t *testing.T) {
	f, s := task6b2bFixture(t, 9631, 5, 7401, 11)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	if sold := task6b2bSoldStock(t, s, f.Activity.ID); sold != 1 {
		t.Fatalf("accepted sold=%d", sold)
	}
	orders := task6b2bAuthority("closed", "timeout", true)
	// Force the window closed so the unit routes terminally (ordinary_goods).
	if err := s.StopPromotion(ctx, f.Activity.ID, 1, time.Now()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	before := task6b2bAllocation(t, s, f.Activity.ID)
	n, err := s.CloseManagedTimedOutSeckill(ctx, orders, time.Now(), 100)
	if err != nil {
		t.Fatalf("managed timeout: %v", err)
	}
	if n != 1 {
		t.Fatalf("timeout transitions=%d", n)
	}
	if status := task6b2bTicketStatus(t, s, f.Event.Voucher); status != store.SeckillTimeout {
		t.Fatalf("ticket status=%d", status)
	}
	if sold := task6b2bSoldStock(t, s, f.Activity.ID); sold != 0 {
		t.Fatalf("sold_stock=%d want 0", sold)
	}
	after := task6b2bAllocation(t, s, f.Activity.ID)
	if after.Reserved != before.Reserved-1 || after.Returned != before.Returned+1 || after.Version != before.Version+1 {
		t.Fatalf("allocation before=%+v after=%+v", before, after)
	}
	if got := task6b2bUnitReturns(t, s, after.ID); got != 1 {
		t.Fatalf("return ledger=%d", got)
	}
	// Repeat: no second decrement or return.
	beforeRepeat := task6b2bAllocation(t, s, f.Activity.ID)
	n, err = s.CloseManagedTimedOutSeckill(ctx, orders, time.Now(), 100)
	if err != nil {
		t.Fatalf("repeat timeout: %v", err)
	}
	if n != 0 {
		t.Fatalf("repeat transitions=%d", n)
	}
	afterRepeat := task6b2bAllocation(t, s, f.Activity.ID)
	if afterRepeat != beforeRepeat {
		t.Fatalf("repeat changed allocation: %+v vs %+v", afterRepeat, beforeRepeat)
	}
	if sold := task6b2bSoldStock(t, s, f.Activity.ID); sold != 0 {
		t.Fatalf("repeat sold_stock=%d", sold)
	}
}

// TestTask6b2bManagedTimeoutRequiresAuthoritativeClose rejects paid/absent/unknown
// observations and an unexpired deadline: none may return inventory.
func TestTask6b2bManagedTimeoutRequiresAuthoritativeClose(t *testing.T) {
	for name, orders := range map[string]*storetest.FakeOrderState{
		"paid":      task6b2bAuthority("paid", "", false),
		"fulfilled": task6b2bAuthority("fulfilled", "", false),
		"absent": {StateFn: func(context.Context, *mallv1.GetSeckillOrderStateReq) (*mallv1.SeckillOrderStateReply, error) {
			return &mallv1.SeckillOrderStateReply{Exists: false}, nil
		}},
		"created":    task6b2bAuthority("created", "", false),
		"user_close": task6b2bAuthority("closed", "user", false),
		"not_expire": task6b2bAuthority("closed", "timeout", false),
	} {
		t.Run(name, func(t *testing.T) {
			f, s := task6b2bFixture(t, 9632, 5, 7402, 12)
			f.AcceptManagedTicket(t, s)
			ctx := context.Background()
			if err := s.StopPromotion(ctx, f.Activity.ID, 1, time.Now()); err != nil {
				t.Fatalf("stop: %v", err)
			}
			before := task6b2bAllocation(t, s, f.Activity.ID)
			n, err := s.CloseManagedTimedOutSeckill(ctx, orders, time.Now(), 100)
			if err != nil {
				t.Fatalf("timeout pass: %v", err)
			}
			if n != 0 {
				t.Fatalf("unauthorized close transitioned=%d", n)
			}
			if status := task6b2bTicketStatus(t, s, f.Event.Voucher); status != store.SeckillPendingPayment {
				t.Fatalf("ticket mutated to %d", status)
			}
			after := task6b2bAllocation(t, s, f.Activity.ID)
			if after != before {
				t.Fatalf("unauthorized close changed allocation")
			}
			if task6b2bUnitReturns(t, s, after.ID) != 0 {
				t.Fatal("unauthorized close wrote a return")
			}
		})
	}
}

// TestTask6b2bManagedPaidMovesReservedToSoldOnce proves paid sync settles the
// accepted unit exactly once; paid→fulfilled does not move counters again.
func TestTask6b2bManagedPaidMovesReservedToSoldOnce(t *testing.T) {
	f, s := task6b2bFixture(t, 9633, 5, 7403, 13)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	before := task6b2bAllocation(t, s, f.Activity.ID)
	orders := task6b2bAuthority("paid", "", false)
	n, err := s.SyncManagedTicketStates(ctx, orders, time.Now(), 100)
	if err != nil {
		t.Fatalf("sync paid: %v", err)
	}
	if n != 1 {
		t.Fatalf("paid transitions=%d", n)
	}
	after := task6b2bAllocation(t, s, f.Activity.ID)
	if after.Reserved != before.Reserved-1 || after.Sold != before.Sold+1 || after.Version != before.Version+1 {
		t.Fatalf("paid settlement before=%+v after=%+v", before, after)
	}
	if status := task6b2bTicketStatus(t, s, f.Event.Voucher); status != store.SeckillPaid {
		t.Fatalf("ticket status=%d", status)
	}
	// Repeat paid is a no-op on counters.
	n, err = s.SyncManagedTicketStates(ctx, orders, time.Now(), 100)
	if err != nil || n != 0 {
		t.Fatalf("repeat paid n=%d err=%v", n, err)
	}
	if repeat := task6b2bAllocation(t, s, f.Activity.ID); repeat != after {
		t.Fatalf("repeat paid moved counters")
	}
	// fulfilled does not move counters again.
	orders = task6b2bAuthority("fulfilled", "", false)
	n, err = s.SyncManagedTicketStates(ctx, orders, time.Now(), 100)
	if err != nil {
		t.Fatalf("sync fulfilled: %v", err)
	}
	if status := task6b2bTicketStatus(t, s, f.Event.Voucher); status != store.SeckillFulfilled {
		t.Fatalf("fulfilled ticket status=%d", status)
	}
	if again := task6b2bAllocation(t, s, f.Activity.ID); again != after {
		t.Fatalf("fulfilled moved counters: %+v vs %+v", again, after)
	}
}

// TestTask6b2bStopCensusHoldsUnsettledPaidUnit proves the conservative census:
// a local pending ticket (paid authority not yet synced) is held as live, so Stop
// never returns its budget as unused.
func TestTask6b2bStopCensusHoldsUnsettledPaidUnit(t *testing.T) {
	f, s := task6b2bFixture(t, 9634, 5, 7404, 14)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	// Paid authority exists, but the local sync has not run yet.
	if err := s.StopPromotion(ctx, f.Activity.ID, 1, time.Now()); err != nil {
		t.Fatalf("stop with unsettled unit: %v", err)
	}
	after := task6b2bAllocation(t, s, f.Activity.ID)
	// 5 total: 1 accepted-live held, 4 unused returned.
	if after.Returned != 4 {
		t.Fatalf("returned=%d want 4 (accepted unit held)", after.Returned)
	}
	// The accepted unit is still reserved/live; its eventual paid settlement
	// moves reserved→sold without touching the stop budget.
	orders := task6b2bAuthority("paid", "", false)
	if _, err := s.SyncManagedTicketStates(ctx, orders, time.Now(), 100); err != nil {
		t.Fatalf("post-stop paid sync: %v", err)
	}
	settled := task6b2bAllocation(t, s, f.Activity.ID)
	if settled.Sold != 1 || settled.Reserved != 0 || settled.Returned != 4 {
		t.Fatalf("post-stop settlement=%+v", settled)
	}
}

// TestTask6b2bManagedMissingIntentIsNotLegacy proves a managed activity whose
// ticket has no durable create intent is reported unsafe, never silently routed
// through the legacy 15-minute authority path.
func TestTask6b2bManagedMissingIntentIsNotLegacy(t *testing.T) {
	f, s := task6b2bFixture(t, 9635, 5, 7405, 15)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	if err := s.DB().Exec("DELETE FROM seckill_outbox WHERE voucher_no=?", f.Event.Voucher).Error; err != nil {
		t.Fatal(err)
	}
	orders := task6b2bAuthority("closed", "timeout", true)
	if _, err := s.CloseManagedTimedOutSeckill(ctx, orders, time.Now(), 100); !errors.Is(err, store.ErrManagedNotReady) {
		t.Fatalf("managed missing intent err=%v", err)
	}
	if _, err := s.SyncManagedTicketStates(ctx, orders, time.Now(), 100); !errors.Is(err, store.ErrManagedNotReady) {
		t.Fatalf("managed missing intent sync err=%v", err)
	}
	if status := task6b2bTicketStatus(t, s, f.Event.Voucher); status != store.SeckillPendingPayment {
		t.Fatalf("missing intent mutated ticket: %d", status)
	}
}

// TestTask6b2bLegacyTicketRetainsLegacyPath proves an ordinary legacy ticket
// (activity policy0, no managed intent) is skipped by the managed loops.
func TestTask6b2bLegacyTicketRetainsLegacyPath(t *testing.T) {
	s, _, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	id := storetest.SeedActivity(t, s, 5, 1)
	row := store.SeckillOrderRow{VoucherNo: "M20261130120000000099", ActivityID: id, TenantID: 7501, Status: store.SeckillPendingPayment, CreatedAt: time.Now().Add(-time.Hour)}
	if err := s.DB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	orders := task6b2bAuthority("closed", "timeout", true)
	n, err := s.CloseManagedTimedOutSeckill(ctx, orders, time.Now(), 100)
	if err != nil || n != 0 {
		t.Fatalf("legacy ticket handled by managed timeout: n=%d err=%v", n, err)
	}
	if status := task6b2bTicketStatus(t, s, row.VoucherNo); status != store.SeckillPendingPayment {
		t.Fatalf("legacy ticket mutated: %d", status)
	}
}

// TestTask6b2bLateCreateInsideWindowStillScans proves the managed scan does not
// apply the legacy created_at-15min age filter: a fresh ticket is still visited.
func TestTask6b2bLateCreateInsideWindowStillScans(t *testing.T) {
	f, s := task6b2bFixture(t, 9636, 5, 7406, 16)
	// Accept a ticket created moments ago (well inside 15 minutes).
	if err := s.DB().Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status,created_at) VALUES (?,?,?,?,?)",
		f.Event.Voucher, f.Activity.ID, f.Event.TenantID, store.SeckillPendingPayment, time.Now()).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE mall_inventory_allocations SET reserved=reserved+1 WHERE id=?", f.Allocation.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE seckill_activities SET sold_stock=sold_stock+1 WHERE id=?", f.Activity.ID).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// paid authority settles the young ticket despite the 15-minute legacy filter.
	orders := task6b2bAuthority("paid", "", false)
	n, err := s.SyncManagedTicketStates(ctx, orders, time.Now(), 100)
	if err != nil {
		t.Fatalf("young managed sync: %v", err)
	}
	if n != 1 {
		t.Fatalf("young managed ticket skipped: %d", n)
	}
}

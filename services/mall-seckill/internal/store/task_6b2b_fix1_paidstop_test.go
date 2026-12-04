package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
)

// TestTask6b2bFix1PaidFirstThenStopConserves proves the paid-first ordering: the
// authority reports paid, sync settles reserved→sold once, THEN Stop runs its
// census. The paid unit is held (Sold), only total-1 unused budget is returned as
// a single kind2 row, no kind1 return covers the paid voucher, and duplicate
// sync/Stop are no-ops. The authority is a stub (clear label: not a real payment
// RPC).
func TestTask6b2bFix1PaidFirstThenStopConserves(t *testing.T) {
	f, s := task6b2bFixture(t, 9721, 5, 8501, 121)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	// Paid authority observed first (stub, not a real payment).
	task6b2bSyncUntil(t, s, task6b2bState("paid", ""), f.Event.Voucher, store.SeckillPaid)
	settled := task6b2bAllocation(t, s, f.Activity.ID)
	if settled.Sold != 1 || settled.Reserved != 0 {
		t.Fatalf("paid settlement=%+v", settled)
	}
	if got := task6b2bTicketStatus(t, s, f.Event.Voucher); got != store.SeckillPaid {
		t.Fatalf("ticket=%d want paid", got)
	}
	// Now Stop: the paid unit is held; unused = total-1 returned once as kind2.
	// Capture finite goods stock before Stop; the unused return adds it back.
	goodsBefore := task6b2bGoodsStock(t, s, f.Event.GoodsID)
	if err := s.StopPromotion(ctx, f.Activity.ID, 1, time.Now()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	after := task6b2bAllocation(t, s, f.Activity.ID)
	if after.Returned != 4 || after.Sold != 1 || after.Reserved != 0 || after.Total != 5 {
		t.Fatalf("post-stop allocation=%+v want returned=4 sold=1 reserved=0 total=5", after)
	}
	// Conservation for the finite source: the 4 unused units return to ordinary
	// goods stock; the paid unit stays sold. total = sold + reserved + returned + live.
	if got := task6b2bGoodsStock(t, s, f.Event.GoodsID); got != goodsBefore+4 {
		t.Fatalf("goods stock=%d want %d (unused returned)", got, goodsBefore+4)
	}
	if after.Sold+after.Reserved+after.Returned != after.Total {
		t.Fatalf("allocation parts do not conserve: sold=%d reserved=%d returned=%d total=%d", after.Sold, after.Reserved, after.Returned, after.Total)
	}
	// Exactly one kind2 stop row, quantity 4; no kind1 return covers the paid voucher.
	var kind2, kind1 int64
	s.DB().Table("mall_inventory_returns").Where("allocation_id=? AND kind=2", after.ID).Count(&kind2)
	s.DB().Table("mall_inventory_returns").Where("allocation_id=? AND kind=1 AND return_key=?", after.ID, f.Event.Voucher).Count(&kind1)
	if kind2 != 1 || kind1 != 0 {
		t.Fatalf("returns kind2=%d kind1(paid)=%d", kind2, kind1)
	}
	var stopQty int64
	s.DB().Raw("SELECT quantity FROM mall_inventory_returns WHERE allocation_id=? AND kind=2", after.ID).Scan(&stopQty)
	if stopQty != 4 {
		t.Fatalf("stop qty=%d want 4", stopQty)
	}
	// Duplicate sync (paid) and duplicate Stop are no-ops.
	task6b2bSyncUntil(t, s, task6b2bState("paid", ""), f.Event.Voucher, store.SeckillPaid)
	if again := task6b2bAllocation(t, s, f.Activity.ID); again != after {
		t.Fatal("duplicate paid sync moved counters")
	}
	if err := s.StopPromotion(ctx, f.Activity.ID, 2, time.Now()); err != nil {
		t.Fatalf("repeat stop: %v", err)
	}
	if again := task6b2bAllocation(t, s, f.Activity.ID); again != after {
		t.Fatal("repeat stop moved counters")
	}
}

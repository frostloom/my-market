package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"gorm.io/gorm"
)

func task6b2bReturnUnit(t *testing.T, s *store.Store, allocationID uint64, voucher string, now time.Time) error {
	t.Helper()
	return s.DB().Transaction(func(tx *gorm.DB) error {
		return s.ReturnAllocationUnitTx(context.Background(), tx, allocationID, voucher, now)
	})
}

func task6b2bGoodsStock(t *testing.T, s *store.Store, goodsID uint64) int {
	t.Helper()
	var stock int
	if err := s.DB().Table("goods").Select("stock").Where("id=?", goodsID).Scan(&stock).Error; err != nil {
		t.Fatal(err)
	}
	return stock
}

// TestTask6b2bReturnOldActivityAfterNewPointer proves an accepted unit of an old
// activity still returns after the goods pointer moved to a new activity; the
// current pointer is not the unit's source identity and is never overwritten.
func TestTask6b2bReturnOldActivityAfterNewPointer(t *testing.T) {
	s, rdb, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	old := storetest.SeedManagedIntent(t, s, rdb, 9641, 1, 0, 1000, 4, 7601, storetest.ManagedVoucher(21), time.Now().Add(-2*time.Minute))
	old.AcceptManagedTicket(t, s)
	// Merchant stops the old promotion while the accepted unit is still local
	// pending; Stop conservatively holds it (ClosedAwaiting) rather than returning
	// it as unused.
	if err := s.StopPromotion(ctx, old.Activity.ID, 1, time.Now()); err != nil {
		t.Fatalf("stop old: %v", err)
	}
	// The delayed authority timeout then closes the ticket with its intent intact.
	if err := s.DB().Exec("UPDATE seckill_orders SET status=? WHERE voucher_no=?", store.SeckillTimeout, old.Event.Voucher).Error; err != nil {
		t.Fatal(err)
	}
	var afterStop struct{ SaleModeVersion uint64 }
	if err := s.DB().Raw("SELECT sale_mode_version FROM goods WHERE id=?", 9641).Scan(&afterStop).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	next, err := s.ConfigurePromotion(ctx, 9641, afterStop.SaleModeVersion, store.PromotionConfig{SeckillPriceCent: 95, Quantity: 3, StartAt: now.Add(-time.Minute), EndAt: now.Add(time.Hour)}, "merchant")
	if err != nil {
		t.Fatalf("configure next: %v", err)
	}
	var goods struct {
		ActivePromotionID uint64
	}
	if err := s.DB().Raw("SELECT active_promotion_id FROM goods WHERE id=?", 9641).Scan(&goods).Error; err != nil {
		t.Fatal(err)
	}
	if goods.ActivePromotionID != next.ID {
		t.Fatalf("pointer=%d want %d", goods.ActivePromotionID, next.ID)
	}
	beforeStock := task6b2bGoodsStock(t, s, 9641)
	// The old unit must still return to ordinary finite stock (window ended).
	if err := task6b2bReturnUnit(t, s, old.Allocation.ID, old.Event.Voucher, time.Now().Add(2*time.Hour)); err != nil {
		t.Fatalf("old-activity return after new pointer: %v", err)
	}
	if got := task6b2bGoodsStock(t, s, 9641); got != beforeStock+1 {
		t.Fatalf("return stock=%d want %d", got, beforeStock+1)
	}
	// The pointer/new activity budget are untouched.
	var pointer uint64
	if err := s.DB().Raw("SELECT active_promotion_id FROM goods WHERE id=?", 9641).Scan(&pointer).Error; err != nil {
		t.Fatal(err)
	}
	if pointer != next.ID {
		t.Fatalf("return rewrote pointer to %d", pointer)
	}
	var nextAllocation store.AllocationRow
	if err := s.DB().Where("activity_id=?", next.ID).Take(&nextAllocation).Error; err != nil {
		t.Fatal(err)
	}
	if nextAllocation.Reserved != 0 || nextAllocation.Returned != 0 || nextAllocation.Total != 3 {
		t.Fatalf("return touched new allocation: %+v", nextAllocation)
	}
}

// TestTask6b2bPoolReturnReplayAcrossDNoDouble proves an identical kind1 pool
// return replays as a no-op even after now crosses D: the original destination
// must not be re-routed to ordinary_goods.
func TestTask6b2bPoolReturnReplayAcrossDNoDouble(t *testing.T) {
	s, rdb, clean := storetest.New(t)
	defer clean()
	f := storetest.SeedManagedIntent(t, s, rdb, 9642, 1, 0, 1000, 4, 7602, storetest.ManagedVoucher(22), time.Now().Add(-2*time.Minute))
	f.AcceptManagedTicket(t, s)
	if err := s.DB().Exec("UPDATE seckill_orders SET status=? WHERE voucher_no=?", store.SeckillTimeout, f.Event.Voucher).Error; err != nil {
		t.Fatal(err)
	}
	// Inside the window: pool return (kind1 activity_pool) + durable restock.
	inside := time.Now()
	if err := task6b2bReturnUnit(t, s, f.Allocation.ID, f.Event.Voucher, inside); err != nil {
		t.Fatalf("pool return: %v", err)
	}
	var first struct{ Destination string }
	if err := s.DB().Table("mall_inventory_returns").Where("allocation_id=? AND return_key=? AND kind=1", f.Allocation.ID, f.Event.Voucher).Take(&first).Error; err != nil {
		t.Fatal(err)
	}
	if first.Destination != "activity_pool" {
		t.Fatalf("first destination=%q", first.Destination)
	}
	// Cross D: the identical replay must remain a no-op (no ordinary_goods reroute,
	// no second stock write, no conflict).
	after := task6b2bAllocation(t, s, f.Activity.ID)
	stockBefore := task6b2bGoodsStock(t, s, 9642)
	if err := task6b2bReturnUnit(t, s, f.Allocation.ID, f.Event.Voucher, inside.Add(48*time.Hour)); err != nil {
		t.Fatalf("post-D replay: %v", err)
	}
	if got := task6b2bUnitReturns(t, s, f.Allocation.ID); got != 1 {
		t.Fatalf("replay ledger=%d", got)
	}
	if got := task6b2bGoodsStock(t, s, 9642); got != stockBefore {
		t.Fatalf("replay wrote ordinary stock: %d->%d", stockBefore, got)
	}
	if again := task6b2bAllocation(t, s, f.Activity.ID); again != after {
		t.Fatalf("replay moved allocation counters")
	}
}

// TestTask6b2bPoolReturnStopLateRestockNoDouble proves the pooled return followed
// by Stop settles the unit once: the kind2 stop return covers the remaining
// unused budget, and a later restock intent is suppressed.
func TestTask6b2bPoolReturnStopLateRestockNoDouble(t *testing.T) {
	s, rdb, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	f := storetest.SeedManagedIntent(t, s, rdb, 9643, 1, 0, 1000, 4, 7603, storetest.ManagedVoucher(23), time.Now().Add(-2*time.Minute))
	f.AcceptManagedTicket(t, s)
	if err := s.DB().Exec("UPDATE seckill_orders SET status=? WHERE voucher_no=?", store.SeckillTimeout, f.Event.Voucher).Error; err != nil {
		t.Fatal(err)
	}
	if err := task6b2bReturnUnit(t, s, f.Allocation.ID, f.Event.Voucher, time.Now()); err != nil {
		t.Fatalf("pool return: %v", err)
	}
	if err := s.StopPromotion(ctx, f.Activity.ID, 1, time.Now()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	allocation := task6b2bAllocation(t, s, f.Activity.ID)
	// 4 total: the pooled unit is back in budget (reserved-1), so unused=4 after
	// the stop census (1 accepted unit was timed out and returned to pool).
	if allocation.Returned != 4 {
		t.Fatalf("stop returned=%d want 4", allocation.Returned)
	}
	decision, err := s.ManagedRestockDecision(ctx, f.Activity.ID, f.Event.Voucher, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !decision.Managed || !decision.Suppress {
		t.Fatalf("late restock not suppressed: %+v", decision)
	}
	// Repeat Stop is a ledger-verified no-op.
	if err := s.StopPromotion(ctx, f.Activity.ID, 2, time.Now()); err != nil {
		t.Fatalf("repeat stop: %v", err)
	}
	if again := task6b2bAllocation(t, s, f.Activity.ID); again != allocation {
		t.Fatalf("repeat stop moved counters: %+v vs %+v", again, allocation)
	}
}

// TestTask6b2bRecoveryBlockedRefusesReturn proves a recovery_blocked gate blocks a
// new return and preserves all inventory evidence.
func TestTask6b2bRecoveryBlockedRefusesReturn(t *testing.T) {
	s, rdb, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	f := storetest.SeedManagedIntent(t, s, rdb, 9644, 1, 0, 1000, 4, 7604, storetest.ManagedVoucher(24), time.Now().Add(-2*time.Minute))
	f.AcceptManagedTicket(t, s)
	if err := s.DB().Exec("UPDATE seckill_orders SET status=? WHERE voucher_no=?", store.SeckillTimeout, f.Event.Voucher).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE seckill_activities SET promotion_state=4 WHERE id=?", f.Activity.ID).Error; err != nil {
		t.Fatal(err)
	}
	before := task6b2bAllocation(t, s, f.Activity.ID)
	if err := task6b2bReturnUnit(t, s, f.Allocation.ID, f.Event.Voucher, time.Now()); !errors.Is(err, store.ErrPromotionState) {
		t.Fatalf("recovery-blocked return err=%v", err)
	}
	if after := task6b2bAllocation(t, s, f.Activity.ID); after != before {
		t.Fatalf("blocked return moved counters")
	}
	if task6b2bUnitReturns(t, s, f.Allocation.ID) != 0 {
		t.Fatal("blocked return wrote a ledger row")
	}
	_ = ctx
}

// TestTask6b2bManagedTimeoutRollsBackOnSQLFailure proves a failed return write
// rolls the whole transition back: no ticket status, counter or ledger change.
func TestTask6b2bManagedTimeoutRollsBackOnSQLFailure(t *testing.T) {
	f, s := task6b2bFixture(t, 9645, 5, 7605, 25)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	if err := s.StopPromotion(ctx, f.Activity.ID, 1, time.Now()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	before := task6b2bAllocation(t, s, f.Activity.ID)
	beforeSold := task6b2bSoldStock(t, s, f.Activity.ID)
	if err := s.DB().Exec("CREATE TRIGGER task6b2b_return_fail BEFORE INSERT ON mall_inventory_returns FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='task6b2b injected'").Error; err != nil {
		t.Fatal(err)
	}
	orders := task6b2bAuthority("closed", "timeout", true)
	if _, err := s.CloseManagedTimedOutSeckill(ctx, orders, time.Now(), 100); err == nil {
		t.Fatal("SQL failure hidden")
	}
	if status := task6b2bTicketStatus(t, s, f.Event.Voucher); status != store.SeckillPendingPayment {
		t.Fatalf("rollback left ticket status=%d", status)
	}
	if after := task6b2bAllocation(t, s, f.Activity.ID); after != before {
		t.Fatalf("rollback changed allocation: %+v vs %+v", after, before)
	}
	if sold := task6b2bSoldStock(t, s, f.Activity.ID); sold != beforeSold {
		t.Fatalf("rollback changed sold_stock: %d vs %d", sold, beforeSold)
	}
	if err := s.DB().Exec("DROP TRIGGER task6b2b_return_fail").Error; err != nil {
		t.Fatal(err)
	}
	// After the trigger is gone the same pass converges exactly once.
	// The keyset wraps on an empty page, so the second pass after a wrap visits it.
	for i := 0; i < 2; i++ {
		if _, err := s.CloseManagedTimedOutSeckill(ctx, orders, time.Now(), 100); err != nil {
			t.Fatalf("recovery timeout %d: %v", i, err)
		}
	}
	if status := task6b2bTicketStatus(t, s, f.Event.Voucher); status != store.SeckillTimeout {
		t.Fatalf("recovery ticket status=%d", status)
	}
	if task6b2bUnitReturns(t, s, before.ID) != 1 {
		t.Fatalf("recovery ledger=%d", task6b2bUnitReturns(t, s, before.ID))
	}
}

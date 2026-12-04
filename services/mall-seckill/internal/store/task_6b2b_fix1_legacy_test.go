package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"google.golang.org/grpc"
)

// countingAuthority counts every authority call so a test can prove the legacy
// loops never touched the authority for a managed-activity ticket.
type countingAuthority struct {
	stateCalls, expireCalls int
}

func (c *countingAuthority) CreateSeckillOrder(context.Context, *mallv1.CreateSeckillOrderReq, ...grpc.CallOption) (*mallv1.OrderReply, error) {
	return nil, nil
}
func (c *countingAuthority) GetSeckillOrderState(context.Context, *mallv1.GetSeckillOrderStateReq, ...grpc.CallOption) (*mallv1.SeckillOrderStateReply, error) {
	c.stateCalls++
	return &mallv1.SeckillOrderStateReply{Exists: true, Kind: 3, Status: "closed", ClosedReason: "timeout"}, nil
}
func (c *countingAuthority) ExpireSeckillOrder(context.Context, *mallv1.ExpireSeckillOrderReq, ...grpc.CallOption) (*mallv1.ExpireSeckillOrderReply, error) {
	c.expireCalls++
	return &mallv1.ExpireSeckillOrderReply{Expired: true, Status: "closed", ClosedReason: "timeout"}, nil
}

var _ store.OrderStateClient = (*countingAuthority)(nil)

// TestTask6b2bFix1LegacyLoopsRefuseManagedActivity proves the legacy 15-minute
// timeout/sync loops refuse a policy2-activity ticket even when it has no intent
// or a legacy intent, with zero authority calls and zero inventory change.
func TestTask6b2bFix1LegacyLoopsRefuseManagedActivity(t *testing.T) {
	for _, intent := range []string{"missing", "legacy"} {
		t.Run(intent, func(t *testing.T) {
			s, rdb, clean := storetest.New(t)
			defer clean()
			ctx := context.Background()
			accepted := time.Now().Add(-2 * time.Minute).Truncate(time.Millisecond)
			f := storetest.SeedManagedIntent(t, s, rdb, 9691, 1, 0, 1000, 4, 8001, storetest.ManagedVoucher(91), accepted)
			f.AcceptManagedTicket(t, s)
			// Age the ticket past the legacy 15-minute window so the legacy loops pick it up.
			if err := s.DB().Exec("UPDATE seckill_orders SET created_at=? WHERE voucher_no=?", time.Now().Add(-30*time.Minute), f.Event.Voucher).Error; err != nil {
				t.Fatal(err)
			}
			switch intent {
			case "missing":
				if err := s.DB().Exec("DELETE FROM seckill_outbox WHERE voucher_no=?", f.Event.Voucher).Error; err != nil {
					t.Fatal(err)
				}
			case "legacy":
				legacy := f.Event
				legacy.PolicyVersion = 0
				legacy.EventID = ""
				legacy.TransportVersion = 0
				legacy.OrdinaryPriceCent = 0
				legacy.DiscountDeadlineMs = 0
				legacy.AllocationID = 0
				legacy.PromotionVersion = 0
				legacy.StartAtMs = 0
				legacy.EndAtMs = 0
				b := mustJSON(t, legacy)
				if err := s.DB().Exec("UPDATE seckill_outbox SET payload=? WHERE voucher_no=?", string(b), f.Event.Voucher).Error; err != nil {
					t.Fatal(err)
				}
			}
			beforeAlloc := task6b2bAllocation(t, s, f.Activity.ID)
			beforeSold := task6b2bSoldStock(t, s, f.Activity.ID)
			beforeReturns := task6b2bUnitReturns(t, s, f.Activity.ID)
			auth := &countingAuthority{}
			// Both legacy loops must refuse the managed activity.
			if _, err := s.CloseTimedOutSeckill(ctx, auth, time.Now(), 100); err == nil {
				t.Fatal("legacy timeout did not refuse managed activity")
			}
			if _, err := s.SyncTicketStates(ctx, auth, time.Now(), 100); err == nil {
				t.Fatal("legacy sync did not refuse managed activity")
			}
			if auth.stateCalls != 0 || auth.expireCalls != 0 {
				t.Fatalf("legacy loops called authority: state=%d expire=%d", auth.stateCalls, auth.expireCalls)
			}
			if got := task6b2bTicketStatus(t, s, f.Event.Voucher); got != store.SeckillPendingPayment {
				t.Fatalf("legacy loops mutated managed ticket: %d", got)
			}
			if afterAlloc := task6b2bAllocation(t, s, f.Activity.ID); afterAlloc != beforeAlloc {
				t.Fatal("legacy loops mutated allocation")
			}
			if task6b2bSoldStock(t, s, f.Activity.ID) != beforeSold {
				t.Fatal("legacy loops mutated sold_stock")
			}
			if task6b2bUnitReturns(t, s, f.Activity.ID) != beforeReturns {
				t.Fatal("legacy loops wrote a return")
			}
		})
	}
}

// TestTask6b2bFix1TrueLegacyTicketStillWorks proves a genuine legacy activity
// ticket (policy0) still flows through the legacy loop unchanged.
func TestTask6b2bFix1TrueLegacyTicketStillWorks(t *testing.T) {
	s, _, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	id := storetest.SeedActivity(t, s, 5, 1)
	row := store.SeckillOrderRow{VoucherNo: "M20261130120000000097", ActivityID: id, TenantID: 8101, Status: store.SeckillPendingPayment, CreatedAt: time.Now().Add(-30 * time.Minute)}
	if err := s.DB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	auth := &countingAuthority{}
	n, err := s.CloseTimedOutSeckill(ctx, auth, time.Now(), 100)
	if err != nil {
		t.Fatalf("legacy timeout: %v", err)
	}
	if n != 1 || auth.stateCalls == 0 {
		t.Fatalf("legacy ticket not handled: n=%d calls=%d", n, auth.stateCalls)
	}
	if got := task6b2bTicketStatus(t, s, row.VoucherNo); got != store.SeckillTimeout {
		t.Fatalf("legacy ticket status=%d want timeout", got)
	}
}

var _ = seckill.PolicyPromotionDeadline

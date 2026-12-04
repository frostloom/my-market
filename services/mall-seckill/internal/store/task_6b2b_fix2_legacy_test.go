package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

// task6b2bDropToPre007 removes the additive promotion/quote/lease columns and the
// managed tables from an owned fresh schema, producing a physical pre-alter-007
// (14-table) layout with seckill_outbox intact. Only the owned schema is touched.
func task6b2bDropToPre007(t *testing.T, s *store.Store) {
	t.Helper()
	for _, q := range []string{
		"DROP TABLE mall_inventory_returns", "DROP TABLE mall_inventory_allocations",
		"DROP TABLE mall_order_quotes", "DROP TABLE mall_order_origins",
		"ALTER TABLE mall_orders DROP COLUMN current_quote_version",
		"ALTER TABLE payment_records DROP COLUMN quote_version",
		"ALTER TABLE goods DROP COLUMN sale_mode, DROP COLUMN sale_mode_version, DROP COLUMN active_promotion_id",
		"ALTER TABLE seckill_activities DROP COLUMN policy_version, DROP COLUMN promotion_version, DROP COLUMN ordinary_price_cent, DROP COLUMN effective_deadline_ms, DROP COLUMN stop_at_ms, DROP COLUMN promotion_state, DROP COLUMN allocation_id, DROP COLUMN allocation_source",
		"ALTER TABLE seckill_outbox DROP INDEX idx_lease_generation, DROP COLUMN generation, DROP COLUMN lease_owner, DROP COLUMN lease_until, DROP COLUMN dependency_attempts",
	} {
		if err := s.DB().Exec(q).Error; err != nil {
			t.Fatalf("drop to pre-007: %s: %v", q, err)
		}
	}
}

// TestTask6b2bFix2LegacyLoopsOnPhysicalOldSchema proves the legacy 15-minute loops
// still work on a physical pre-007 layout (no policy_version column). Before the
// fix, legacyAuthorityPolicy's unconditional SELECT policy_version returned MySQL
// 1054 for every ticket; now a SELECT * activity read tolerates the missing column
// and a historical legacy ticket converges.
func TestTask6b2bFix2LegacyLoopsOnPhysicalOldSchema(t *testing.T) {
	s, _, clean := storetest.New(t)
	defer clean()
	task6b2bDropToPre007(t, s)
	ctx := context.Background()
	// A historical legacy activity (no policy column) and an old ticket.
	if err := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,stock) VALUES (9151,1,0,'old',100,1000)").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("INSERT INTO seckill_activities (goods_id,seckill_price_cent,total_stock,sold_stock,start_at,end_at,status) VALUES (9151,100,10,1,?,?,2)", time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	var activityID uint64
	if err := s.DB().Raw("SELECT id FROM seckill_activities WHERE goods_id=9151").Scan(&activityID).Error; err != nil {
		t.Fatal(err)
	}
	row := store.SeckillOrderRow{VoucherNo: "M20261130120000000088", ActivityID: activityID, TenantID: 8201, Status: store.SeckillPendingPayment, CreatedAt: time.Now().Add(-30 * time.Minute)}
	if err := s.DB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	// Legacy timeout must succeed (no 1054) and close the ticket.
	auth := &countingAuthority{}
	n, err := s.CloseTimedOutSeckill(ctx, auth, time.Now(), 100)
	if err != nil {
		t.Fatalf("legacy timeout on old schema: %v", err)
	}
	if n != 1 {
		t.Fatalf("legacy timeout transitions=%d", n)
	}
	if got := task6b2bTicketStatus(t, s, row.VoucherNo); got != store.SeckillTimeout {
		t.Fatalf("old-schema ticket status=%d want timeout", got)
	}
	// Sync must also succeed on the old schema.
	if _, err := s.SyncTicketStates(ctx, auth, time.Now(), 100); err != nil {
		t.Fatalf("legacy sync on old schema: %v", err)
	}
}

// TestTask6b2bFix2CompletePolicy2RefusedByLegacy proves a managed (policy2)
// activity on the full schema is refused by both legacy loops with zero authority
// calls, regardless of the managed worker flag.
func TestTask6b2bFix2CompletePolicy2RefusedByLegacy(t *testing.T) {
	s, rdb, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	accepted := time.Now().Add(-2 * time.Minute).Truncate(time.Millisecond)
	f := storetest.SeedManagedIntent(t, s, rdb, 9152, 1, 0, 1000, 4, 8202, storetest.ManagedVoucher(88), accepted)
	f.AcceptManagedTicket(t, s)
	if err := s.DB().Exec("UPDATE seckill_orders SET created_at=? WHERE voucher_no=?", time.Now().Add(-30*time.Minute), f.Event.Voucher).Error; err != nil {
		t.Fatal(err)
	}
	auth := &countingAuthority{}
	if _, err := s.CloseTimedOutSeckill(ctx, auth, time.Now(), 100); err == nil {
		t.Fatal("legacy timeout accepted policy2 activity")
	}
	if _, err := s.SyncTicketStates(ctx, auth, time.Now(), 100); err == nil {
		t.Fatal("legacy sync accepted policy2 activity")
	}
	if auth.stateCalls != 0 || auth.expireCalls != 0 {
		t.Fatalf("legacy loops called authority on policy2: %d/%d", auth.stateCalls, auth.expireCalls)
	}
}

var _ = seckill.PolicyPromotionDeadline

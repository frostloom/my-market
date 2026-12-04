package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"
)

// TestTask6b2bReturnCensusBudgetBound pins the load-bearing return-ledger ceiling:
// the maximum finite quantity (1,000,000) yields 1,000,000 per-voucher unit
// returns plus one kind2 stop-budget return, so only the return walker widens to
// 1,000,001. Tickets/restocks stay at the original 1,000,000.
func TestTask6b2bReturnCensusBudgetBound(t *testing.T) {
	if censusBudget != 1000000 || returnCensusBudget != censusBudget+1 {
		t.Fatalf("censusBudget=%d want 1000000", censusBudget)
	}
	if returnCensusBudget != 1000001 {
		t.Fatalf("returnCensusBudget=%d want 1000001", returnCensusBudget)
	}
	// The walker accepts exactly `budget` rows and rejects budget+1; this is the
	// same bounded semantics the production budget relies on (small numbers keep
	// the test fast without seeding a million rows).
	s, _, clean := fix2Fixture(t)
	defer clean()
	if err := s.DB().Exec("INSERT INTO mall_inventory_allocations (activity_id,goods_id,source,total,created_at_ms,updated_at_ms) VALUES (1,1,'unlimited',10,1,1)").Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if err := s.DB().Exec("INSERT INTO mall_inventory_returns (allocation_id,return_key,kind,quantity,destination,version,created_at_ms) VALUES (1,?,1,1,'unlimited',1,1)", string(rune('a'+i))).Error; err != nil {
			t.Fatal(err)
		}
	}
	walk := func(budget int) error {
		return s.DB().Transaction(func(tx *gorm.DB) error {
			return eachReturnBudget(context.Background(), tx, 1, 2, budget, func(InventoryReturnRow) error { return nil })
		})
	}
	if err := walk(4); err != nil {
		t.Fatalf("exact budget rejected: %v", err)
	}
	if err := walk(3); !errors.Is(err, ErrPromotionRecoveryBlocked) {
		t.Fatalf("over-budget accepted: %v", err)
	}
	_ = time.Now
}

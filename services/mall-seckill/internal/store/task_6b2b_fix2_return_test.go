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

// TestTask6b2bFix2DamagedReturnDestinationConflict proves a replay whose stored
// destination does not match the allocation source is refused with
// ErrPromotionReturnConflict, leaving stock/counter/ledger unchanged; a correct
// original replay is still a no-op across D.
func TestTask6b2bFix2DamagedReturnDestinationConflict(t *testing.T) {
	for name, tc := range map[string]struct {
		source, destination string
		wantConflict        bool
	}{
		"finite_to_unlimited":   {"finite_goods", "unlimited", true},
		"unlimited_to_ordinary": {"unlimited", "ordinary_goods", true},
		"finite_pool_ok":        {"finite_goods", "activity_pool", false},
		"finite_ordinary_ok":    {"finite_goods", "ordinary_goods", false},
		"unlimited_pool_ok":     {"unlimited", "activity_pool", false},
	} {
		t.Run(name, func(t *testing.T) {
			s, rdb, clean := storetest.New(t)
			defer clean()
			ctx := context.Background()
			// finite vs unlimited allocation source.
			limited := 0
			if tc.source == "unlimited" {
				limited = 0 // goods type1 with limited0 → unlimited source
			}
			f := storetest.SeedManagedIntent(t, s, rdb, 9751, 1, limited, 1000, 4, 8801, storetest.ManagedVoucher(151), time.Now().Add(-2*time.Minute))
			// Force the allocation source to the test's source (fixture may pick finite).
			if err := s.DB().Exec("UPDATE mall_inventory_allocations SET source=? WHERE id=?", tc.source, f.Allocation.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB().Exec("UPDATE seckill_activities SET allocation_source=? WHERE id=?", tc.source, f.Activity.ID).Error; err != nil {
				t.Fatal(err)
			}
			f.AcceptManagedTicket(t, s)
			if err := s.DB().Exec("UPDATE seckill_orders SET status=? WHERE voucher_no=?", store.SeckillTimeout, f.Event.Voucher).Error; err != nil {
				t.Fatal(err)
			}
			// Seed a stored return ledger row with the (possibly damaged) destination.
			if err := s.DB().Exec("INSERT INTO mall_inventory_returns (allocation_id,return_key,kind,quantity,destination,version,created_at_ms) VALUES (?,?,1,1,?,1,?)",
				f.Allocation.ID, f.Event.Voucher, tc.destination, time.Now().UnixMilli()).Error; err != nil {
				t.Fatal(err)
			}
			before := task6b2bAllocation(t, s, f.Activity.ID)
			beforeStock := task6b2bGoodsStock(t, s, f.Event.GoodsID)
			err := s.DB().Transaction(func(tx *gorm.DB) error {
				return s.ReturnAllocationUnitTx(ctx, tx, f.Allocation.ID, f.Event.Voucher, time.Now())
			})
			if tc.wantConflict {
				if !errors.Is(err, store.ErrPromotionReturnConflict) {
					t.Fatalf("%s want conflict, got %v", name, err)
				}
				if after := task6b2bAllocation(t, s, f.Activity.ID); after != before {
					t.Fatalf("%s conflict moved counters", name)
				}
				if task6b2bGoodsStock(t, s, f.Event.GoodsID) != beforeStock {
					t.Fatalf("%s conflict moved stock", name)
				}
			} else {
				if err != nil {
					t.Fatalf("%s correct replay err=%v", name, err)
				}
				if after := task6b2bAllocation(t, s, f.Activity.ID); after != before {
					t.Fatalf("%s correct replay moved counters", name)
				}
			}
		})
	}
}

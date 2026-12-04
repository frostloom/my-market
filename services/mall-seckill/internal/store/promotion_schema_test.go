package store_test

import (
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"os"
	"testing"
)

func TestSchemaTask5aPartialAndIncompatibleRejectBeforeWrites(t *testing.T) {
	for _, mutation := range []string{
		"ALTER TABLE goods DROP COLUMN sale_mode_version",
		"ALTER TABLE seckill_activities DROP COLUMN allocation_source",
		"DROP TABLE mall_inventory_returns",
		"ALTER TABLE goods MODIFY sale_mode BIGINT NOT NULL DEFAULT 0",
		"ALTER TABLE mall_inventory_allocations MODIFY source VARCHAR(32) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL",
		"ALTER TABLE mall_inventory_allocations DROP INDEX uk_activity",
		"ALTER TABLE mall_inventory_allocations DROP CHECK chk_allocation_counts",
		"ALTER TABLE mall_inventory_returns DROP CHECK chk_return_quantity",
		"ALTER TABLE mall_inventory_returns DROP CHECK chk_return_kind, ADD CONSTRAINT chk_return_kind CHECK (kind IN (1,2,3))",
	} {
		t.Run(mutation, func(t *testing.T) {
			s, _, clean := storetest.New(t)
			defer clean()
			if e := s.DB().Exec(mutation).Error; e != nil {
				t.Fatal(e)
			}
			var name string
			s.DB().Raw("SELECT DATABASE()").Scan(&name)
			out, writes, e := task2SQLScript(t, name)
			if e == nil {
				t.Fatalf("incompatible accepted: %s", out)
			}
			if _, e := os.Stat(writes); !os.IsNotExist(e) {
				t.Fatalf("rejected layout attempted DDL: %v %s", e, out)
			}
		})
	}
}

func TestSchemaTask5aAllocationConstraintsAndReturnsIdentity(t *testing.T) {
	s, _, clean := storetest.New(t)
	defer clean()
	if e := s.DB().Exec("INSERT INTO mall_inventory_allocations (activity_id,goods_id,source,total,created_at_ms,updated_at_ms) VALUES (1,1,'finite_goods',10,1,1)").Error; e != nil {
		t.Fatal(e)
	}
	for _, q := range []string{
		"UPDATE mall_inventory_allocations SET reserved=11",
		"UPDATE mall_inventory_allocations SET reserved=5,sold=6",
		"UPDATE mall_inventory_allocations SET reserved=5,sold=4,returned=2",
		"UPDATE mall_inventory_allocations SET reserved=18446744073709551615",
		"UPDATE mall_inventory_allocations SET total=1000001",
		"UPDATE mall_inventory_allocations SET source='unknown'",
		"INSERT INTO mall_inventory_allocations (activity_id,goods_id,source,total,created_at_ms,updated_at_ms) VALUES (1,1,'unlimited',10,1,1)",
	} {
		if e := s.DB().Exec(q).Error; e == nil {
			t.Errorf("invalid allocation accepted: %s", q)
		}
	}
	if e := s.DB().Exec("UPDATE mall_inventory_allocations SET reserved=5,sold=4,returned=1").Error; e != nil {
		t.Fatal(e)
	}
	insert := "INSERT INTO mall_inventory_returns (allocation_id,return_key,kind,quantity,destination,version,created_at_ms) VALUES (1,'voucher',1,1,'ordinary_goods',1,1)"
	if e := s.DB().Exec(insert).Error; e != nil {
		t.Fatal(e)
	}
	if e := s.DB().Exec(insert).Error; e == nil {
		t.Fatal("duplicate return identity accepted")
	}
	for _, q := range []string{
		"UPDATE mall_inventory_returns SET quantity=0",
		"UPDATE mall_inventory_returns SET quantity=1000001",
		"UPDATE mall_inventory_returns SET kind=3",
		"UPDATE mall_inventory_returns SET destination='unknown'",
	} {
		if e := s.DB().Exec(q).Error; e == nil {
			t.Errorf("invalid return accepted: %s", q)
		}
	}
}

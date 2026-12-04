package store_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/redis/go-redis/v9"
)

// TestTask9aReconcileIndexReadOnly proves the read-only reconcile reports
// missing_index / orphan_index / wrong_mapping without repairing or deleting any
// Redis state.
func TestTask9aReconcileIndexReadOnly(t *testing.T) {
	s, rdb, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	f := storetest.SeedManagedIntent(t, s, rdb, 9761, 1, 0, 1000, 5, 7961, storetest.ManagedVoucher(71), time.Now().Add(-30*time.Second))
	// A live accepted reservation has both pending and index. A second pending
	// without an index is a missing_index; an index without a live pending and
	// without a ticket is an orphan; a wrong value is a wrong_mapping.
	res, code, err := seckill.ReserveManaged(ctx, rdb, f.Activity.ID, 7961)
	if err != nil || code != seckill.ReserveOK {
		t.Fatalf("reserve code=%d err=%v", code, err)
	}
	orphanVoucher := res.Voucher[:15] + "000002"
	wrongVoucher := res.Voucher[:15] + "000003"
	missingVoucher := res.Voucher[:15] + "000004"
	if err := rdb.HSet(ctx, seckill.VoucherIndexKey(orphanVoucher[:15]), orphanVoucher, f.Activity.ID).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(ctx, seckill.VoucherIndexKey(wrongVoucher[:15]), wrongVoucher, f.Activity.ID+1).Err(); err != nil {
		t.Fatal(err)
	}
	// wrong mapping: index value says another activity while the pending event
	// belongs to this one.
	pendingRaw, err := rdb.HGet(ctx, seckill.PendingKey(f.Activity.ID), res.Voucher).Result()
	if err != nil {
		t.Fatal(err)
	}
	// Each synthetic voucher needs its own exact event identity; reuse a clone
	// whose voucher field matches the key, otherwise the strict decode rejects it.
	makeRaw := func(voucher string) string {
		var ev = struct {
			Voucher      string `json:"voucher"`
			ActivityID   uint64 `json:"activity_id"`
			TenantID     uint64 `json:"tenant_id"`
			GoodsID      uint64 `json:"goods_id"`
			PriceCent    int64  `json:"price_cent"`
			FaceCent     int64  `json:"face_cent"`
			BonusCent    int64  `json:"bonus_cent"`
			ItemType     int8   `json:"item_type"`
			CreatedMs    int64  `json:"created_ms"`
			EventID      string `json:"event_id"`
			Transport    uint32 `json:"transport_version"`
			Policy       uint32 `json:"policy_version"`
			Ordinary     int64  `json:"ordinary_price_cent"`
			Deadline     int64  `json:"discount_deadline_ms"`
			AllocationID uint64 `json:"allocation_id"`
			Version      uint64 `json:"promotion_version"`
			StartAtMs    int64  `json:"start_at_ms"`
			EndAtMs      int64  `json:"end_at_ms"`
		}{}
		if err := json.Unmarshal([]byte(pendingRaw), &ev); err != nil {
			t.Fatal(err)
		}
		ev.Voucher = voucher
		ev.EventID = "seckill.reservation:" + voucher
		out, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if err := rdb.HSet(ctx, seckill.PendingKey(f.Activity.ID), wrongVoucher, makeRaw(wrongVoucher)).Err(); err != nil {
		t.Fatal(err)
	}
	// missing index: a pending event with no index field for its prefix.
	if err := rdb.HSet(ctx, seckill.PendingKey(f.Activity.ID), missingVoucher, makeRaw(missingVoucher)).Err(); err != nil {
		t.Fatal(err)
	}
	before := map[string]string{}
	for _, key := range []string{seckill.PendingKey(f.Activity.ID), seckill.VoucherIndexKey(res.Voucher[:15])} {
		values, err := rdb.HGetAll(ctx, key).Result()
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range values {
			before[key+"|"+k] = v
		}
	}
	discrepancies, err := s.Reconcile(ctx, rdb, time.Now(), 5*time.Minute)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	found := map[string]bool{}
	for _, d := range discrepancies {
		found[d.Kind] = true
	}
	for _, kind := range []string{"missing_index", "orphan_index", "wrong_mapping"} {
		if !found[kind] {
			t.Fatalf("missing %s in %+v", kind, discrepancies)
		}
	}
	// The reconcile is read-only: every key/value is unchanged.
	for _, key := range []string{seckill.PendingKey(f.Activity.ID), seckill.VoucherIndexKey(res.Voucher[:15])} {
		values, err := rdb.HGetAll(ctx, key).Result()
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range values {
			if before[key+"|"+k] != v {
				t.Fatalf("reconcile mutated %s|%s", key, k)
			}
		}
	}
}

var _ = store.Discrepancy{}
var _ = redis.Nil

// TestTask9aFix1ValidateManagedSchemaInventoryClosure proves the read-only schema
// validator refuses a layout missing any managed inventory capability (goods mode,
// activity columns, allocation/return ledger, indexes or CHECK enforcement).
func TestTask9aFix1ValidateManagedSchemaInventoryClosure(t *testing.T) {
	for name, mutation := range map[string]string{
		"drop_goods_sale_mode":            "ALTER TABLE goods DROP COLUMN sale_mode",
		"goods_sale_mode_nullable":        "ALTER TABLE goods MODIFY sale_mode TINYINT NULL DEFAULT 0",
		"drop_activity_allocation":        "ALTER TABLE seckill_activities DROP COLUMN allocation_id",
		"activity_source_wrong_collation": "ALTER TABLE seckill_activities MODIFY allocation_source VARCHAR(32) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL DEFAULT 'legacy_independent'",
		"drop_allocation_table":           "DROP TABLE mall_inventory_allocations",
		"drop_return_table":               "DROP TABLE mall_inventory_returns",
		"allocation_source_nullable":      "ALTER TABLE mall_inventory_allocations MODIFY source VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NULL",
		"allocation_version_default":      "ALTER TABLE mall_inventory_allocations ALTER COLUMN version SET DEFAULT 0",
		"drop_allocation_unique":          "ALTER TABLE mall_inventory_allocations DROP INDEX uk_activity",
		"return_index_prefix":             "ALTER TABLE mall_inventory_returns DROP INDEX uk_allocation_return, ADD UNIQUE KEY uk_allocation_return (allocation_id,return_key(8),kind)",
		"drop_allocation_check":           "ALTER TABLE mall_inventory_allocations DROP CHECK chk_allocation_counts",
		"drop_return_check":               "ALTER TABLE mall_inventory_returns DROP CHECK chk_return_quantity",
	} {
		t.Run(name, func(t *testing.T) {
			s, _, clean := storetest.New(t)
			defer clean()
			ctx := context.Background()
			if err := s.ValidateManagedSchema(ctx); err != nil {
				t.Fatalf("fresh valid schema rejected: %v", err)
			}
			if err := s.DB().Exec(mutation).Error; err != nil {
				t.Fatalf("fixture mutation: %v", err)
			}
			if err := s.ValidateManagedSchema(ctx); err == nil {
				t.Fatalf("partial inventory layout accepted: %s", mutation)
			}
		})
	}
}

package consumer_test

import (
	"context"
	"testing"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

// TestTask6b2bFix1ValidateManagedSchemaRefusesPartialLayout proves the real
// validator (not a fake error) refuses each dropped capability column / bad
// index / wrong default / collation, and that ValidateManagedTasksStartup with
// the actual validator error refuses to enable.
func TestTask6b2bFix1ValidateManagedSchemaRefusesPartialLayout(t *testing.T) {
	for name, mutation := range map[string]string{
		"drop_mall_orders_quote_version":  "ALTER TABLE mall_orders DROP COLUMN current_quote_version",
		"drop_payment_quote_version":      "ALTER TABLE payment_records DROP COLUMN quote_version",
		"drop_origin_start_at":            "ALTER TABLE mall_order_origins DROP COLUMN start_at_ms",
		"drop_quote_payment_deadline":     "ALTER TABLE mall_order_quotes DROP COLUMN payment_deadline_ms",
		"quote_version_nullable":          "ALTER TABLE mall_orders MODIFY current_quote_version BIGINT UNSIGNED NULL DEFAULT 0",
		"origin_event_id_wrong_collation": "ALTER TABLE mall_order_origins MODIFY event_id VARCHAR(128) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL",
		"origin_unique_to_plain":          "ALTER TABLE mall_order_origins DROP INDEX uk_order_no, ADD KEY uk_order_no (order_no)",
		"quote_version_wrong_default":     "ALTER TABLE mall_orders ALTER COLUMN current_quote_version SET DEFAULT 1",
		"lease_until_nullable":            "ALTER TABLE seckill_outbox MODIFY lease_until BIGINT NULL DEFAULT 0",
		"lease_owner_wrong_collation":     "ALTER TABLE seckill_outbox MODIFY lease_owner VARCHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL DEFAULT ''",
		"lease_index_wrong_order":         "ALTER TABLE seckill_outbox DROP INDEX idx_lease_generation, ADD KEY idx_lease_generation (generation,lease_until)",
		"quote_version_wrong_type":        "ALTER TABLE mall_orders MODIFY current_quote_version BIGINT NOT NULL DEFAULT 0",
		"origin_item_type_wrong_type":     "ALTER TABLE mall_order_origins MODIFY item_type SMALLINT NOT NULL",
		"lease_until_wrong_type":          "ALTER TABLE seckill_outbox MODIFY lease_until INT NOT NULL DEFAULT 0",
		"quote_table_wrong_collation":     "ALTER TABLE mall_order_quotes COLLATE utf8mb4_general_ci",
		"origin_table_engine_myisam":      "ALTER TABLE mall_order_origins ENGINE=MyISAM",
		"quote_table_engine_myisam":       "ALTER TABLE mall_order_quotes ENGINE=MyISAM",
		"origin_uk_order_no_prefix":       "ALTER TABLE mall_order_origins DROP INDEX uk_order_no, ADD UNIQUE KEY uk_order_no (order_no(4))",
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
			err := s.ValidateManagedSchema(ctx)
			if err == nil {
				t.Fatal("partial schema accepted")
			}
			if startupErr := seckill.ValidateManagedTasksStartup(true, "rocketmq", true, err); startupErr == nil {
				t.Fatal("startup enabled with invalid schema")
			}
			// For the engine/prefix mutants, prove the physical mutation actually
			// landed (not a silent no-op the validator happened to reject).
			switch name {
			case "origin_table_engine_myisam":
				var engine string
				if err := s.DB().Raw("SELECT engine FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='mall_order_origins'").Scan(&engine).Error; err != nil || engine != "MyISAM" {
					t.Fatalf("origin engine not MyISAM: %q %v", engine, err)
				}
			case "quote_table_engine_myisam":
				var engine string
				if err := s.DB().Raw("SELECT engine FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='mall_order_quotes'").Scan(&engine).Error; err != nil || engine != "MyISAM" {
					t.Fatalf("quote engine not MyISAM: %q %v", engine, err)
				}
			case "origin_uk_order_no_prefix":
				var subPart int
				if err := s.DB().Raw("SELECT COALESCE(MAX(sub_part),0) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='mall_order_origins' AND index_name='uk_order_no'").Scan(&subPart).Error; err != nil || subPart == 0 {
					t.Fatalf("uk_order_no not prefixed: sub_part=%d %v", subPart, err)
				}
			}
		})
	}
}

// TestTask6b2bFix1ValidateManagedSchemaAcceptsFresh proves the fresh authoritative
// layout passes the real validator, and startup enables only with it.
func TestTask6b2bFix1ValidateManagedSchemaAcceptsFresh(t *testing.T) {
	s, _, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	if err := s.ValidateManagedSchema(ctx); err != nil {
		t.Fatalf("fresh schema rejected: %v", err)
	}
	if err := seckill.ValidateManagedTasksStartup(true, "rocketmq", true, s.ValidateManagedSchema(ctx)); err != nil {
		t.Fatalf("startup refused fresh valid layout: %v", err)
	}
}

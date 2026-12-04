package main

import (
	"context"
	"fmt"
)

// provider_refund_schema.go: read-only Task7a layout validation.
//
// ValidateProviderRefundSchema never runs DDL and never backfills; operators
// apply alter-010 separately. It requires both explicit switches so a deployment
// cannot validate refund tables it does not own. It checks the complete column
// set/types/NOT NULL/defaults, explicit ASCII identity collations, InnoDB and
// utf8mb4_0900_ai_ci, and exact index descriptors (full columns, no prefixes,
// correct uniqueness).

type refundSchemaColumn struct {
	ColumnName       string
	ColumnType       string
	IsNullable       string
	CharacterSetName string
	CollationName    string
	ColumnDefault    *string
	Extra            string
}

type refundIndexSpec struct {
	Columns   string
	NonUnique int
}

func (s *Store) ValidateProviderRefundSchema(ctx context.Context) error {
	if !s.providerRefundReady() {
		return ErrProviderRefundNotReady
	}
	columns := map[string]map[string]string{
		"mall_provider_refunds":      providerRefundColumnTypes(),
		"mall_mock_provider_refunds": mockProviderRefundColumnTypes(),
	}
	for table, want := range columns {
		var rows []refundSchemaColumn
		if err := s.db.WithContext(ctx).Raw("SELECT column_name,column_type,is_nullable,COALESCE(character_set_name,'') character_set_name,COALESCE(collation_name,'') collation_name,column_default,extra FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name=?", table).Scan(&rows).Error; err != nil {
			return err
		}
		found := make(map[string]refundSchemaColumn, len(rows))
		for _, r := range rows {
			found[r.ColumnName] = r
		}
		for name, typ := range want {
			c, ok := found[name]
			if !ok {
				return fmt.Errorf("provider refund schema missing %s.%s", table, name)
			}
			if c.ColumnType != typ || c.IsNullable != "NO" {
				return fmt.Errorf("provider refund schema incompatible %s.%s", table, name)
			}
		}
		var engine, collation string
		if err := s.db.WithContext(ctx).Raw("SELECT engine,COALESCE(table_collation,'') FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name=?", table).Row().Scan(&engine, &collation); err != nil {
			return err
		}
		if engine != "InnoDB" {
			return fmt.Errorf("provider refund schema requires InnoDB %s", table)
		}
		if collation != "utf8mb4_0900_ai_ci" {
			return fmt.Errorf("provider refund schema requires utf8mb4_0900_ai_ci %s", table)
		}
	}
	// Exact NOT NULL defaults for the additive-looking columns (old INSERTs and
	// manual rows rely on them).
	for _, col := range []struct {
		table, name, def string
	}{
		{"mall_provider_refunds", "status", "1"},
		{"mall_provider_refunds", "generation", "0"},
		{"mall_provider_refunds", "attempt_count", "0"},
		{"mall_provider_refunds", "lease_owner", ""},
		{"mall_provider_refunds", "lease_until", "0"},
		{"mall_provider_refunds", "last_error", ""},
	} {
		var def *string
		if err := s.db.WithContext(ctx).Raw("SELECT column_default FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name=? AND column_name=?", col.table, col.name).Scan(&def).Error; err != nil {
			return err
		}
		if def == nil || *def != col.def {
			return fmt.Errorf("provider refund schema incompatible default %s.%s", col.table, col.name)
		}
	}
	// Explicit ASCII identity collations.
	for table, names := range map[string][]string{
		"mall_provider_refunds":      {"refund_id", "order_no", "provider", "provider_trade_no", "reason", "lease_owner"},
		"mall_mock_provider_refunds": {"refund_id", "provider_trade_no"},
	} {
		for _, name := range names {
			var row struct {
				CharacterSetName string
				CollationName    string
			}
			if err := s.db.WithContext(ctx).Raw("SELECT COALESCE(character_set_name,'') character_set_name,COALESCE(collation_name,'') collation_name FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name=? AND column_name=?", table, name).Scan(&row).Error; err != nil {
				return err
			}
			if row.CharacterSetName != "ascii" || row.CollationName != "ascii_bin" {
				return fmt.Errorf("provider refund schema non-ASCII identity %s.%s", table, name)
			}
		}
	}
	indexes := map[string]map[string]refundIndexSpec{
		"mall_provider_refunds": {
			"PRIMARY":              {"id", 0},
			"uk_refund_id":         {"refund_id", 0},
			"uk_provider_trade":    {"provider,provider_trade_no", 0},
			"idx_status_next":      {"status,next_run_at,id", 1},
			"idx_lease_generation": {"lease_until,generation", 1},
			"idx_order":            {"order_no,id", 1},
		},
		"mall_mock_provider_refunds": {
			"PRIMARY":           {"id", 0},
			"uk_refund_id":      {"refund_id", 0},
			"uk_provider_trade": {"provider_trade_no", 0},
		},
	}
	for table, expected := range indexes {
		var rows []struct {
			IndexName string
			Columns   string
			NonUnique int
			Partial   int
		}
		if err := s.db.WithContext(ctx).Raw("SELECT index_name,GROUP_CONCAT(column_name ORDER BY seq_in_index SEPARATOR ',') AS columns,MAX(non_unique) non_unique,SUM(sub_part IS NOT NULL) partial FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name=? GROUP BY index_name", table).Scan(&rows).Error; err != nil {
			return err
		}
		found := map[string]refundIndexSpec{}
		for _, r := range rows {
			if r.Partial == 0 {
				found[r.IndexName] = refundIndexSpec{r.Columns, r.NonUnique}
			}
		}
		for name, want := range expected {
			if found[name] != want {
				return fmt.Errorf("provider refund schema missing/incompatible index %s.%s", table, name)
			}
		}
	}
	return nil
}

func providerRefundColumnTypes() map[string]string {
	return map[string]string{
		"id": "bigint unsigned", "refund_id": "varchar(128)", "order_no": "varchar(21)",
		"tenant_id": "bigint unsigned", "payment_record_id": "bigint unsigned", "quote_version": "bigint unsigned",
		"provider": "varchar(16)", "provider_trade_no": "varchar(128)", "amount_cent": "bigint",
		"reason": "varchar(64)", "callback_raw": "longblob", "status": "tinyint",
		"generation": "bigint unsigned", "attempt_count": "bigint unsigned", "lease_owner": "varchar(64)",
		"lease_until": "bigint", "next_run_at": "bigint", "last_error": "varchar(512)",
		"created_at": "bigint", "updated_at": "bigint",
	}
}

func mockProviderRefundColumnTypes() map[string]string {
	return map[string]string{
		"id": "bigint unsigned", "refund_id": "varchar(128)", "provider_trade_no": "varchar(128)",
		"amount_cent": "bigint", "created_at_ms": "bigint",
	}
}

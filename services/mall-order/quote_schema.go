package main

import (
	"context"
	"fmt"
)

// ValidateQuoteSchema is read-only. Operators apply alter-008 separately; this
// validator never runs DDL or backfills legacy origins. It requires both explicit
// switches so a deployment cannot validate quote tables it does not own.
func (s *Store) ValidateQuoteSchema(ctx context.Context) error {
	if !s.managedReady() {
		return ErrQuoteNotReady
	}
	columns := map[string]map[string]string{
		"mall_orders":        {"current_quote_version": "bigint unsigned"},
		"payment_records":    {"quote_version": "bigint unsigned"},
		"mall_order_origins": originColumnTypes(),
		"mall_order_quotes":  quoteColumnTypes(),
	}
	for table, want := range columns {
		var rows []quoteSchemaColumn
		if err := s.db.WithContext(ctx).Raw("SELECT column_name,column_type,is_nullable,COALESCE(character_set_name,'') character_set_name,COALESCE(collation_name,'') collation_name,column_default,extra FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name=?", table).Scan(&rows).Error; err != nil {
			return err
		}
		found := make(map[string]quoteSchemaColumn, len(rows))
		for _, r := range rows {
			found[r.ColumnName] = r
		}
		for name, typ := range want {
			c, ok := found[name]
			if !ok {
				return fmt.Errorf("quote schema missing %s.%s", table, name)
			}
			if c.ColumnType != typ || c.IsNullable != "NO" {
				return fmt.Errorf("quote schema incompatible %s.%s", table, name)
			}
		}
		var engine, collation string
		if err := s.db.WithContext(ctx).Raw("SELECT engine,COALESCE(table_collation,'') FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name=?", table).Row().Scan(&engine, &collation); err != nil {
			return err
		}
		if engine != "InnoDB" {
			return fmt.Errorf("quote schema requires InnoDB %s", table)
		}
		if collation != "utf8mb4_0900_ai_ci" {
			return fmt.Errorf("quote schema requires utf8mb4_0900_ai_ci %s", table)
		}
	}
	// The additive columns must keep DEFAULT 0 so old INSERTs stay valid.
	for _, col := range []struct{ table, name string }{{"mall_orders", "current_quote_version"}, {"payment_records", "quote_version"}} {
		var def *string
		if err := s.db.WithContext(ctx).Raw("SELECT column_default FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name=? AND column_name=?", col.table, col.name).Scan(&def).Error; err != nil {
			return err
		}
		if def == nil || *def != "0" {
			return fmt.Errorf("quote schema incompatible default %s.%s", col.table, col.name)
		}
	}
	// Identity columns must be explicit ASCII.
	for table, names := range asciiQuoteColumns() {
		for _, name := range names {
			var row struct {
				CharacterSetName string
				CollationName    string
			}
			if err := s.db.WithContext(ctx).Raw("SELECT COALESCE(character_set_name,'') character_set_name,COALESCE(collation_name,'') collation_name FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name=? AND column_name=?", table, name).Scan(&row).Error; err != nil {
				return err
			}
			if row.CharacterSetName != "ascii" || row.CollationName != "ascii_bin" {
				return fmt.Errorf("quote schema non-ASCII identity %s.%s", table, name)
			}
		}
	}
	// Exact expected index descriptors: ordered full columns (no prefixes) AND
	// uniqueness. PRIMARY/uk_* must be unique (non_unique=0); idx_* are plain
	// keys (non_unique=1). A uk_* recreated as a same-column KEY is rejected.
	indexes := map[string]map[string]quoteIndexSpec{
		"mall_order_origins": {
			"PRIMARY":      {"id", 0},
			"uk_order_no":  {"order_no", 0},
			"uk_event_id":  {"event_id", 0},
			"idx_activity": {"activity_id,id", 1},
		},
		"mall_order_quotes": {
			"PRIMARY":              {"id", 0},
			"uk_order_version":     {"order_no,quote_version", 0},
			"idx_payment_deadline": {"payment_deadline_ms,id", 1},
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
		found := map[string]quoteIndexSpec{}
		for _, r := range rows {
			if r.Partial == 0 {
				found[r.IndexName] = quoteIndexSpec{r.Columns, r.NonUnique}
			}
		}
		for name, want := range expected {
			if found[name] != want {
				return fmt.Errorf("quote schema missing/incompatible index %s.%s", table, name)
			}
		}
	}
	return nil
}

// quoteIndexSpec is the exact expected shape of one index: ordered full column
// list plus MySQL non_unique (0 unique, 1 plain key).
type quoteIndexSpec struct {
	Columns   string
	NonUnique int
}

func originColumnTypes() map[string]string {
	return map[string]string{
		"id": "bigint unsigned", "order_no": "varchar(21)", "event_id": "varchar(128)",
		"tenant_id": "bigint unsigned", "activity_id": "bigint unsigned", "allocation_id": "bigint unsigned",
		"goods_id": "bigint unsigned", "promotion_version": "bigint unsigned", "policy_version": "int unsigned",
		"accepted_at_ms": "bigint", "start_at_ms": "bigint", "end_at_ms": "bigint",
		"ordinary_price_cent": "bigint", "seckill_price_cent": "bigint", "face_value_cent": "bigint",
		"bonus_cent": "bigint", "item_type": "tinyint", "created_at_ms": "bigint",
	}
}

func quoteColumnTypes() map[string]string {
	return map[string]string{
		"id": "bigint unsigned", "order_no": "varchar(21)", "quote_version": "bigint unsigned",
		"price_phase": "varchar(16)", "amount_cent": "bigint", "discount_deadline_ms": "bigint",
		"payment_deadline_ms": "bigint", "repriced_at_ms": "bigint", "created_at_ms": "bigint",
	}
}

func asciiQuoteColumns() map[string][]string {
	return map[string][]string{
		"mall_order_origins": {"order_no", "event_id"},
		"mall_order_quotes":  {"order_no", "price_phase"},
	}
}

// quoteSchemaColumn is the exact information_schema projection used above.
type quoteSchemaColumn struct {
	ColumnName       string
	ColumnType       string
	IsNullable       string
	CharacterSetName string
	CollationName    string
	ColumnDefault    *string
	Extra            string
}

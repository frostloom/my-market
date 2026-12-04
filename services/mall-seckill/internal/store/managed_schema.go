package store

import (
	"context"
	"fmt"
)

// ValidateManagedSchema is read-only. It verifies the complete managed create
// layout the worker depends on: the quote tables/columns (the same capability the
// order service's create/managed read relies on, expressed here without importing
// its Store), the goods mode pointer, the managed seckill_activities columns and
// the inventory allocation/return ledger, plus the seckill_outbox lease columns +
// index. It never runs DDL or backfills legacy origins. Additive tables are
// allowed; every required capability must be present. A partial/incompatible
// layout is a startup error.
func (s *Store) ValidateManagedSchema(ctx context.Context) error {
	if err := s.validateQuoteLayout(ctx); err != nil {
		return err
	}
	if err := s.validateInventoryLayout(ctx); err != nil {
		return err
	}
	return s.validateLeaseLayout(ctx)
}

type managedColumnSpec struct {
	typ, nullable string
	def           *string
	ascii         bool
}

// validateQuoteLayout checks the complete managed quote capability the worker's
// authority call relies on, mirroring the order-side quote schema checks: exact
// column types + NOT NULL for every field, DEFAULT 0 on the two additive columns,
// ASCII identity columns, InnoDB engine, utf8mb4_0900_ai_ci table collation and
// the exact unique/plain index shapes (no prefixes).
func (s *Store) validateQuoteLayout(ctx context.Context) error {
	zero := "0"
	columns := map[string]map[string]managedColumnSpec{
		"mall_orders": {
			"current_quote_version": {"bigint unsigned", "NO", &zero, false},
		},
		"payment_records": {
			"quote_version": {"bigint unsigned", "NO", &zero, false},
		},
		"mall_order_origins": {
			"order_no": {"varchar(21)", "NO", nil, true}, "event_id": {"varchar(128)", "NO", nil, true},
			"tenant_id": {"bigint unsigned", "NO", nil, false}, "activity_id": {"bigint unsigned", "NO", nil, false},
			"allocation_id": {"bigint unsigned", "NO", nil, false}, "goods_id": {"bigint unsigned", "NO", nil, false},
			"promotion_version": {"bigint unsigned", "NO", nil, false}, "policy_version": {"int unsigned", "NO", nil, false},
			"accepted_at_ms": {"bigint", "NO", nil, false}, "start_at_ms": {"bigint", "NO", nil, false},
			"end_at_ms": {"bigint", "NO", nil, false}, "ordinary_price_cent": {"bigint", "NO", nil, false},
			"seckill_price_cent": {"bigint", "NO", nil, false}, "face_value_cent": {"bigint", "NO", nil, false},
			"bonus_cent": {"bigint", "NO", nil, false}, "item_type": {"tinyint", "NO", nil, false},
			"created_at_ms": {"bigint", "NO", nil, false},
		},
		"mall_order_quotes": {
			"order_no": {"varchar(21)", "NO", nil, true}, "quote_version": {"bigint unsigned", "NO", nil, false},
			"price_phase": {"varchar(16)", "NO", nil, true}, "amount_cent": {"bigint", "NO", nil, false},
			"discount_deadline_ms": {"bigint", "NO", nil, false}, "payment_deadline_ms": {"bigint", "NO", nil, false},
			"repriced_at_ms": {"bigint", "NO", nil, false}, "created_at_ms": {"bigint", "NO", nil, false},
		},
	}
	for table, want := range columns {
		if err := s.verifyColumns(ctx, table, want); err != nil {
			return err
		}
		if err := s.verifyTableShape(ctx, table); err != nil {
			return err
		}
	}
	// Exact expected index descriptors: ordered full columns (no prefixes) AND
	// uniqueness. PRIMARY/uk_* unique (non_unique=0); idx_* plain (non_unique=1).
	indexes := map[string]map[string]managedIndexSpec{
		"mall_order_origins": {
			"PRIMARY": {"id", 0}, "uk_order_no": {"order_no", 0}, "uk_event_id": {"event_id", 0},
			"idx_activity": {"activity_id,id", 1},
		},
		"mall_order_quotes": {
			"PRIMARY": {"id", 0}, "uk_order_version": {"order_no,quote_version", 0},
			"idx_payment_deadline": {"payment_deadline_ms,id", 1},
		},
	}
	for table, expected := range indexes {
		if err := s.verifyIndexes(ctx, table, expected); err != nil {
			return err
		}
	}
	return nil
}

// validateInventoryLayout checks the goods sale-mode pointer, the managed
// seckill_activities columns and the allocation/return budget ledger that
// PersistManagedOrder and Stop depend on. Exact types, NOT NULL, defaults,
// ASCII identity columns, table engine/collation, index shapes and the
// enforcement of the CHECK constraints are required.
func (s *Store) validateInventoryLayout(ctx context.Context) error {
	zero := "0"
	columns := map[string]map[string]managedColumnSpec{
		"goods": {
			"sale_mode":           {"tinyint", "NO", &zero, false},
			"sale_mode_version":   {"bigint unsigned", "NO", &zero, false},
			"active_promotion_id": {"bigint unsigned", "NO", &zero, false},
		},
		"seckill_activities": {
			"goods_id":              {"bigint unsigned", "NO", nil, false},
			"seckill_price_cent":    {"bigint", "NO", nil, false},
			"total_stock":           {"int", "NO", nil, false},
			"sold_stock":            {"int", "NO", &zero, false},
			"start_at":              {"datetime(3)", "NO", nil, false},
			"end_at":                {"datetime(3)", "NO", nil, false},
			"status":                {"tinyint", "NO", strPtr("1"), false},
			"policy_version":        {"int unsigned", "NO", &zero, false},
			"promotion_version":     {"bigint unsigned", "NO", &zero, false},
			"ordinary_price_cent":   {"bigint", "NO", &zero, false},
			"effective_deadline_ms": {"bigint", "NO", &zero, false},
			"stop_at_ms":            {"bigint", "NO", &zero, false},
			"promotion_state":       {"tinyint", "NO", &zero, false},
			"allocation_id":         {"bigint unsigned", "NO", &zero, false},
			"allocation_source":     {"varchar(32)", "NO", strPtr("legacy_independent"), true},
		},
		"mall_inventory_allocations": {
			"activity_id":   {"bigint unsigned", "NO", nil, false},
			"goods_id":      {"bigint unsigned", "NO", nil, false},
			"source":        {"varchar(32)", "NO", nil, true},
			"total":         {"bigint unsigned", "NO", nil, false},
			"reserved":      {"bigint unsigned", "NO", &zero, false},
			"sold":          {"bigint unsigned", "NO", &zero, false},
			"returned":      {"bigint unsigned", "NO", &zero, false},
			"version":       {"bigint unsigned", "NO", strPtr("1"), false},
			"created_at_ms": {"bigint", "NO", nil, false},
			"updated_at_ms": {"bigint", "NO", nil, false},
		},
		"mall_inventory_returns": {
			"allocation_id": {"bigint unsigned", "NO", nil, false},
			"return_key":    {"varchar(128)", "NO", nil, true},
			"kind":          {"tinyint", "NO", nil, false},
			"quantity":      {"bigint unsigned", "NO", nil, false},
			"destination":   {"varchar(32)", "NO", nil, true},
			"version":       {"bigint unsigned", "NO", nil, false},
			"created_at_ms": {"bigint", "NO", nil, false},
		},
	}
	for table, want := range columns {
		if err := s.verifyColumns(ctx, table, want); err != nil {
			return err
		}
		if err := s.verifyTableShape(ctx, table); err != nil {
			return err
		}
	}
	indexes := map[string]map[string]managedIndexSpec{
		"seckill_activities": {
			"PRIMARY": {"id", 0}, "idx_status_window": {"status,start_at,end_at", 1}, "idx_goods": {"goods_id", 1},
		},
		"mall_inventory_allocations": {
			"PRIMARY": {"id", 0}, "uk_activity": {"activity_id", 0}, "idx_goods": {"goods_id,id", 1},
		},
		"mall_inventory_returns": {
			"PRIMARY": {"id", 0}, "uk_allocation_return": {"allocation_id,return_key,kind", 0}, "idx_allocation": {"allocation_id,id", 1},
		},
	}
	for table, expected := range indexes {
		if err := s.verifyIndexes(ctx, table, expected); err != nil {
			return err
		}
	}
	checks := map[string][]string{
		"mall_inventory_allocations": {"chk_allocation_counts", "chk_allocation_source"},
		"mall_inventory_returns":     {"chk_return_quantity", "chk_return_kind", "chk_return_destination"},
	}
	for table, want := range checks {
		if err := s.verifyChecks(ctx, table, want); err != nil {
			return err
		}
	}
	return nil
}

// verifyChecks proves the named CHECK constraints exist and are enforced
// (information_schema.check_constraints + ENFORCED state).
func (s *Store) verifyChecks(ctx context.Context, table string, want []string) error {
	var rows []struct {
		Name     string `gorm:"column:constraint_name"`
		Enforced string `gorm:"column:enforced"`
	}
	if err := s.db.WithContext(ctx).Raw("SELECT constraint_name,enforced FROM information_schema.table_constraints WHERE table_schema=DATABASE() AND table_name=? AND constraint_type='CHECK'", table).Scan(&rows).Error; err != nil {
		return err
	}
	found := map[string]string{}
	for _, r := range rows {
		found[r.Name] = r.Enforced
	}
	for _, name := range want {
		if found[name] != "YES" {
			return fmt.Errorf("managed schema missing/enforced check %s.%s", table, name)
		}
	}
	return nil
}

// validateLeaseLayout checks the four lease columns and the lease index on
// seckill_outbox with exact types, defaults, nullability, ASCII collation, InnoDB
// engine/collation and a non-unique, non-prefixed index.
func (s *Store) validateLeaseLayout(ctx context.Context) error {
	expected := map[string]managedColumnSpec{
		"generation":          {"bigint unsigned", "NO", strPtr("0"), false},
		"lease_owner":         {"varchar(64)", "NO", strPtr(""), true},
		"lease_until":         {"bigint", "NO", strPtr("0"), false},
		"dependency_attempts": {"bigint unsigned", "NO", strPtr("0"), false},
	}
	if err := s.verifyColumns(ctx, "seckill_outbox", expected); err != nil {
		return err
	}
	if err := s.verifyTableShape(ctx, "seckill_outbox"); err != nil {
		return err
	}
	indexes := map[string]managedIndexSpec{"idx_lease_generation": {"lease_until,generation", 1}}
	return s.verifyIndexes(ctx, "seckill_outbox", indexes)
}

func strPtr(v string) *string { return &v }

type managedIndexSpec struct {
	columns   string
	nonUnique int
}

func (s *Store) verifyColumns(ctx context.Context, table string, want map[string]managedColumnSpec) error {
	var rows []struct {
		ColumnName    string  `gorm:"column:column_name"`
		ColumnType    string  `gorm:"column:column_type"`
		IsNullable    string  `gorm:"column:is_nullable"`
		ColumnDeflt   *string `gorm:"column:column_default"`
		CharacterSet  *string `gorm:"column:character_set_name"`
		CollationName *string `gorm:"column:collation_name"`
	}
	if err := s.db.WithContext(ctx).Raw("SELECT column_name,column_type,is_nullable,column_default,character_set_name,collation_name FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name=?", table).Scan(&rows).Error; err != nil {
		return err
	}
	found := map[string]int{}
	for _, r := range rows {
		w, ok := want[r.ColumnName]
		if !ok {
			continue
		}
		found[r.ColumnName]++
		if r.ColumnType != w.typ || r.IsNullable != w.nullable {
			return fmt.Errorf("managed schema incompatible %s.%s", table, r.ColumnName)
		}
		if w.def != nil {
			def := ""
			if r.ColumnDeflt != nil {
				def = *r.ColumnDeflt
			}
			if def != *w.def {
				return fmt.Errorf("managed schema incompatible default %s.%s", table, r.ColumnName)
			}
		}
		if w.ascii {
			if r.CharacterSet == nil || *r.CharacterSet != "ascii" || r.CollationName == nil || *r.CollationName != "ascii_bin" {
				return fmt.Errorf("managed schema non-ASCII identity %s.%s", table, r.ColumnName)
			}
		}
	}
	for name := range want {
		if found[name] != 1 {
			return fmt.Errorf("managed schema missing/incompatible %s.%s", table, name)
		}
	}
	return nil
}

func (s *Store) verifyTableShape(ctx context.Context, table string) error {
	var row struct {
		Engine    string
		Collation string
	}
	if err := s.db.WithContext(ctx).Raw("SELECT engine,COALESCE(table_collation,'') AS collation FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name=?", table).Row().Scan(&row.Engine, &row.Collation); err != nil {
		return fmt.Errorf("managed schema missing table %s", table)
	}
	if row.Engine != "InnoDB" || row.Collation != "utf8mb4_0900_ai_ci" {
		return fmt.Errorf("managed schema incompatible table %s engine/collation", table)
	}
	return nil
}

func (s *Store) verifyIndexes(ctx context.Context, table string, expected map[string]managedIndexSpec) error {
	var rows []struct {
		IndexName string `gorm:"column:index_name"`
		Columns   string `gorm:"column:columns"`
		NonUnique int    `gorm:"column:non_unique"`
		Partial   int    `gorm:"column:partial"`
	}
	if err := s.db.WithContext(ctx).Raw("SELECT index_name,GROUP_CONCAT(column_name ORDER BY seq_in_index SEPARATOR ',') AS columns,MAX(non_unique) non_unique,SUM(sub_part IS NOT NULL) partial FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name=? GROUP BY index_name", table).Scan(&rows).Error; err != nil {
		return err
	}
	found := map[string]managedIndexSpec{}
	for _, r := range rows {
		if r.Partial == 0 {
			found[r.IndexName] = managedIndexSpec{r.Columns, r.NonUnique}
		}
	}
	for name, want := range expected {
		if found[name] != want {
			return fmt.Errorf("managed schema missing/incompatible index %s.%s", table, name)
		}
	}
	return nil
}

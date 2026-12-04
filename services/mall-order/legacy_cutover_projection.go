package main

// legacy_cutover_projection.go: the order-local, read-only projection of the
// seckill authority's mall_legacy_cutovers row. The order service never imports
// the seckill Store (cross-service boundary): it reads the shared SQL row through
// this narrow, strictly validated struct. The canonical cutover id is the only
// thing policy-3 origins persist in promotion_version; nothing here writes the
// table, and a missing table keeps old physical schemas working.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/frostloom/my-market/pkg/mallsale"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Legacy cutover phase values, mirrored from the seckill authority contract.
const (
	cutoverPhaseFrozenUnconfirmed int8 = 1
	cutoverPhaseMigrating         int8 = 2
	cutoverPhaseNormalizedReady   int8 = 3
)

// legacyCutoverRow is the exact projection of mall_legacy_cutovers the order
// authority needs. No field is inferred; every one is validated before use.
type legacyCutoverRow struct {
	ID                    uint64 `gorm:"column:id"`
	ActivityID            uint64 `gorm:"column:activity_id"`
	GoodsID               uint64 `gorm:"column:goods_id"`
	OriginalPriceCent     int64  `gorm:"column:original_price_cent"`
	OrdinaryPriceCent     int64  `gorm:"column:ordinary_price_cent"`
	StartAtMs             int64  `gorm:"column:start_at_ms"`
	EndAtMs               int64  `gorm:"column:end_at_ms"`
	EffectiveDeadlineMs   int64  `gorm:"column:effective_deadline_ms"`
	Phase                 int8   `gorm:"column:phase"`
	Confirmed             int8   `gorm:"column:confirmed"`
	MigrationAfterOrderID uint64 `gorm:"column:migration_after_order_id"`
	Operator              string `gorm:"column:operator"`
	Reason                string `gorm:"column:reason"`
	KafkaTopic            string `gorm:"column:kafka_topic"`
	KafkaGroup            string `gorm:"column:kafka_group"`
	KafkaBoundaryRaw      []byte `gorm:"column:kafka_boundary_raw"`
	KafkaBoundaryJSON     []byte `gorm:"column:kafka_boundary_json"`
	CreatedAtMs           int64  `gorm:"column:created_at_ms"`
	UpdatedAtMs           int64  `gorm:"column:updated_at_ms"`
}

func (legacyCutoverRow) TableName() string { return "mall_legacy_cutovers" }

// cutoverTablePresent caches the one-time information_schema capability read. A
// missing table is "no cutover" for legacy compatibility, never a query error.
func (s *Store) cutoverTablePresent(ctx context.Context) (bool, error) {
	s.cutoverMu.Lock()
	defer s.cutoverMu.Unlock()
	if s.cutoverKnown {
		return s.cutoverTable, nil
	}
	var count int
	if err := s.db.WithContext(ctx).Raw(
		"SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='mall_legacy_cutovers'").
		Scan(&count).Error; err != nil {
		return false, err
	}
	s.cutoverKnown = true
	s.cutoverTable = count == 1
	return s.cutoverTable, nil
}

// legacyCutoverByActivity returns the cutover row for one activity, (nil,nil) when
// the table is absent or the activity has no record. A capability/read error
// propagates and is never coerced into "no cutover".
func (s *Store) legacyCutoverByActivity(ctx context.Context, db *gorm.DB, activityID uint64) (*legacyCutoverRow, error) {
	present, err := s.cutoverTablePresent(ctx)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, nil
	}
	var row legacyCutoverRow
	err = db.WithContext(ctx).Where("activity_id=?", activityID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// lockLegacyCutoverByID locks and reads the cutover row for one exact id. It is
// the FIRST statement of the normalization transaction after the goods/activity
// prefix (goods -> activity -> cutover -> order -> origin/quote/payment/task).
func (s *Store) lockLegacyCutoverByID(tx *gorm.DB, cutoverID uint64) (*legacyCutoverRow, error) {
	present, err := s.cutoverTablePresent(tx.Statement.Context)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, fmt.Errorf("%w: cutover table absent", ErrQuoteCorrupt)
	}
	var row legacyCutoverRow
	err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", cutoverID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("%w: cutover %d missing", ErrQuoteNoOrigin, cutoverID)
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// cutoverColumnSpec is the exact expected shape of one cutover column:
// information_schema column_type, IS_NULLABLE, optional column_default, optional
// EXTRA, and whether the identity column must be explicit ASCII.
type cutoverColumnSpec struct {
	Type, Nullable, Default, Extra string
	ASCII                          bool
}

// ValidateLegacyCutoverLayout is a read-only, order-local validator of the complete
// mall_legacy_cutovers capability the normalizer depends on. It checks every actual
// column's type/nullability/default/extra, the two ASCII identity columns, the
// InnoDB engine + utf8mb4_0900_ai_ci table collation, and the exact PRIMARY /
// uk_activity (unique) / idx_phase_id (plain, no prefix) index shapes. It does not
// count the global table set (extra unrelated additive tables are allowed); a
// missing/malformed canonical column or index is a hard error. It runs under a
// single bounded 5s validation context and never runs DDL or caches a partial
// result.
func (s *Store) ValidateLegacyCutoverLayout(ctx context.Context) error {
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	present, err := s.cutoverTablePresent(check)
	if err != nil {
		return err
	}
	if !present {
		return fmt.Errorf("%w: cutover table absent", ErrLegacyNotReady)
	}
	expected := map[string]cutoverColumnSpec{
		"id":                       {"bigint unsigned", "NO", "", "auto_increment", false},
		"activity_id":              {"bigint unsigned", "NO", "", "", false},
		"goods_id":                 {"bigint unsigned", "NO", "", "", false},
		"original_price_cent":      {"bigint", "NO", "", "", false},
		"ordinary_price_cent":      {"bigint", "NO", "0", "", false},
		"start_at_ms":              {"bigint", "NO", "", "", false},
		"end_at_ms":                {"bigint", "NO", "", "", false},
		"effective_deadline_ms":    {"bigint", "NO", "", "", false},
		"phase":                    {"tinyint", "NO", "1", "", false},
		"confirmed":                {"tinyint", "NO", "0", "", false},
		"migration_after_order_id": {"bigint unsigned", "NO", "0", "", false},
		"operator":                 {"varchar(128)", "NO", "", "", false},
		"reason":                   {"varchar(512)", "NO", "", "", false},
		"kafka_topic":              {"varchar(127)", "NO", "", "", true},
		"kafka_group":              {"varchar(120)", "NO", "", "", true},
		"kafka_boundary_raw":       {"longblob", "NO", "", "", false},
		"kafka_boundary_json":      {"json", "NO", "", "", false},
		"created_at_ms":            {"bigint", "NO", "", "", false},
		"updated_at_ms":            {"bigint", "NO", "", "", false},
	}
	var rows []struct {
		ColumnName    string
		ColumnType    string
		IsNullable    string
		ColumnDefault *string
		Extra         string
		CharacterSet  string
		Collation     string
	}
	if err := s.db.WithContext(check).Raw(
		"SELECT column_name,column_type,is_nullable,column_default,extra,COALESCE(character_set_name,'') character_set,COALESCE(collation_name,'') collation FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='mall_legacy_cutovers'").
		Scan(&rows).Error; err != nil {
		return err
	}
	found := make(map[string]struct {
		ColumnType    string
		IsNullable    string
		ColumnDefault *string
		Extra         string
		CharacterSet  string
		Collation     string
	}, len(rows))
	for _, r := range rows {
		found[r.ColumnName] = struct {
			ColumnType    string
			IsNullable    string
			ColumnDefault *string
			Extra         string
			CharacterSet  string
			Collation     string
		}{r.ColumnType, r.IsNullable, r.ColumnDefault, r.Extra, r.CharacterSet, r.Collation}
	}
	for name, want := range expected {
		got, ok := found[name]
		if !ok {
			return fmt.Errorf("%w: cutover column %s missing", ErrLegacyNotReady, name)
		}
		if got.ColumnType != want.Type || got.IsNullable != want.Nullable {
			return fmt.Errorf("%w: cutover column %s incompatible", ErrLegacyNotReady, name)
		}
		if want.Default != "" && (got.ColumnDefault == nil || *got.ColumnDefault != want.Default) {
			return fmt.Errorf("%w: cutover column %s default", ErrLegacyNotReady, name)
		}
		if want.Default == "" && got.ColumnDefault != nil {
			return fmt.Errorf("%w: cutover column %s unexpected default", ErrLegacyNotReady, name)
		}
		if want.Extra != "" && !strings.Contains(got.Extra, want.Extra) {
			return fmt.Errorf("%w: cutover column %s extra", ErrLegacyNotReady, name)
		}
		if want.ASCII && (got.CharacterSet != "ascii" || got.Collation != "ascii_bin") {
			return fmt.Errorf("%w: cutover column %s non-ASCII", ErrLegacyNotReady, name)
		}
	}
	var engine, collation string
	if err := s.db.WithContext(check).Raw(
		"SELECT engine,COALESCE(table_collation,'') FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='mall_legacy_cutovers'").
		Row().Scan(&engine, &collation); err != nil {
		return err
	}
	if engine != "InnoDB" {
		return fmt.Errorf("%w: cutover table requires InnoDB", ErrLegacyNotReady)
	}
	if collation != "utf8mb4_0900_ai_ci" {
		return fmt.Errorf("%w: cutover table requires utf8mb4_0900_ai_ci", ErrLegacyNotReady)
	}
	// Exact index shapes: ordered full columns (no prefixes) + uniqueness.
	indexes := map[string]struct {
		Columns   string
		NonUnique int
	}{
		"PRIMARY":      {"id", 0},
		"uk_activity":  {"activity_id", 0},
		"idx_phase_id": {"phase,id", 1},
	}
	var idxRows []struct {
		IndexName string
		Columns   string
		NonUnique int
		Partial   int
	}
	if err := s.db.WithContext(check).Raw(
		"SELECT index_name,GROUP_CONCAT(column_name ORDER BY seq_in_index SEPARATOR ',') AS columns,MAX(non_unique) non_unique,SUM(sub_part IS NOT NULL) partial FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='mall_legacy_cutovers' GROUP BY index_name").
		Scan(&idxRows).Error; err != nil {
		return err
	}
	gotIdx := map[string]struct {
		Columns   string
		NonUnique int
	}{}
	for _, r := range idxRows {
		if r.Partial == 0 {
			gotIdx[r.IndexName] = struct {
				Columns   string
				NonUnique int
			}{r.Columns, r.NonUnique}
		}
	}
	for name, want := range indexes {
		if gotIdx[name] != want {
			return fmt.Errorf("%w: cutover index %s missing/incompatible", ErrLegacyNotReady, name)
		}
	}
	return nil
}

// cutoverPartition is the exact stored boundary object shape.
type cutoverPartition struct {
	Partition       int   `json:"partition"`
	HighWatermark   int64 `json:"high_watermark"`
	CommittedOffset int64 `json:"committed_offset"`
}

// cutoverPartitionFields is the exact ordered field set of one stored partition.
var cutoverPartitionFields = []string{"partition", "high_watermark", "committed_offset"}

// maxCutoverBoundaryRaw bounds the stored raw proof (256 KiB) and the partition
// count (1024).
const (
	maxCutoverBoundaryRaw = 256 * 1024
	maxCutoverPartitions  = 1024
)

// validateCutoverBoundaryRaw strictly decodes the authoritative stored boundary
// raw: a non-empty canonical JSON ARRAY of 1..1024 objects with EXACTLY the three
// fields partition/high_watermark/committed_offset. Duplicate/unknown/null/
// fraction/exponent/overflow fields, holes, out-of-order or duplicate partition
// ids, and a non-canonical byte layout are all rejected. It returns the decoded
// partitions so the caller can prove drain. This is an order-local decoder: it
// never imports the seckill Store, and it never uses json float64.
func validateCutoverBoundaryRaw(raw []byte) ([]cutoverPartition, error) {
	corrupt := func(format string, a ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrQuoteCorrupt}, a...)...)
	}
	if len(raw) == 0 || len(raw) > maxCutoverBoundaryRaw {
		return nil, corrupt("cutover boundary size")
	}
	parts, err := decodeCutoverPartitions(raw)
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		// The empty "[]" sentinel is frozen-but-unproven, never a drain proof.
		return nil, corrupt("cutover boundary empty sentinel")
	}
	// Canonical byte layout: the decoded partitions must re-encode to the EXACT same
	// compact bytes (sorted ids, fixed key order, decimal integers).
	canonical, err := encodeCutoverPartitions(parts)
	if err != nil {
		return nil, err
	}
	if string(canonical) != string(raw) {
		return nil, corrupt("cutover boundary non-canonical bytes")
	}
	for i, p := range parts {
		if p.Partition != i {
			return nil, corrupt("cutover boundary partition order/hole")
		}
		if p.HighWatermark < 0 || p.CommittedOffset < 0 || p.CommittedOffset < p.HighWatermark {
			return nil, corrupt("cutover boundary not drained")
		}
	}
	return parts, nil
}

// decodeCutoverPartitions strictly token-walks the raw JSON array and rejects
// duplicate object keys, unknown keys, nulls, non-integer/fraction/exponent/
// overflow numbers and trailing JSON.
func decodeCutoverPartitions(raw []byte) ([]cutoverPartition, error) {
	corrupt := func(format string, a ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrQuoteCorrupt}, a...)...)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, corrupt("cutover boundary JSON")
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return nil, corrupt("cutover boundary not an array")
	}
	parts := make([]cutoverPartition, 0, 4)
	for dec.More() {
		if len(parts) >= maxCutoverPartitions {
			return nil, corrupt("cutover boundary partition count")
		}
		p, err := decodeCutoverPartition(dec, corrupt)
		if err != nil {
			return nil, err
		}
		parts = append(parts, p)
	}
	if tok, err = dec.Token(); err != nil {
		return nil, corrupt("cutover boundary array not closed")
	} else if d, ok := tok.(json.Delim); !ok || d != ']' {
		return nil, corrupt("cutover boundary array not closed")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, corrupt("cutover boundary trailing JSON")
	}
	return parts, nil
}

func decodeCutoverPartition(dec *json.Decoder, corrupt func(string, ...any) error) (cutoverPartition, error) {
	var p cutoverPartition
	tok, err := dec.Token()
	if err != nil {
		return p, corrupt("cutover boundary object")
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return p, corrupt("cutover boundary entry not an object")
	}
	seen := map[string]bool{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return p, corrupt("cutover boundary key")
		}
		key, ok := keyTok.(string)
		if !ok || seen[key] || !isCutoverPartitionField(key) {
			return p, corrupt("cutover boundary duplicate/unknown key")
		}
		seen[key] = true
		var num json.Number
		if err := dec.Decode(&num); err != nil {
			return p, corrupt("cutover boundary non-integer value")
		}
		token := string(num)
		if strings.ContainsAny(token, ".eE") {
			return p, corrupt("cutover boundary fraction/exponent")
		}
		v, perr := strconv.ParseInt(token, 10, 64)
		if perr != nil {
			return p, corrupt("cutover boundary integer overflow")
		}
		switch key {
		case "partition":
			p.Partition = int(v)
		case "high_watermark":
			p.HighWatermark = v
		case "committed_offset":
			p.CommittedOffset = v
		}
	}
	if tok, err := dec.Token(); err != nil {
		return p, corrupt("cutover boundary object not closed")
	} else if d, ok := tok.(json.Delim); !ok || d != '}' {
		return p, corrupt("cutover boundary object not closed")
	}
	if len(seen) != len(cutoverPartitionFields) {
		return p, corrupt("cutover boundary field set")
	}
	return p, nil
}

func isCutoverPartitionField(key string) bool {
	for _, f := range cutoverPartitionFields {
		if f == key {
			return true
		}
	}
	return false
}

// encodeCutoverPartitions renders the canonical compact byte layout (the same
// field order the seckill authority's EncodeLegacyBoundary produces).
func encodeCutoverPartitions(parts []cutoverPartition) ([]byte, error) {
	if len(parts) > maxCutoverPartitions {
		return nil, fmt.Errorf("%w: cutover boundary partition count", ErrQuoteCorrupt)
	}
	var buf bytes.Buffer
	buf.WriteByte('[')
	for i, p := range parts {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(`{"partition":`)
		buf.WriteString(strconv.Itoa(p.Partition))
		buf.WriteString(`,"high_watermark":`)
		buf.WriteString(strconv.FormatInt(p.HighWatermark, 10))
		buf.WriteString(`,"committed_offset":`)
		buf.WriteString(strconv.FormatInt(p.CommittedOffset, 10))
		buf.WriteByte('}')
	}
	buf.WriteByte(']')
	return buf.Bytes(), nil
}

// validCutoverGroup requires 1..120 printable ASCII bytes (no spaces/control).
func validCutoverGroup(g string) bool {
	if len(g) < 1 || len(g) > 120 {
		return false
	}
	for _, b := range []byte(g) {
		if b < 33 || b > 126 {
			return false
		}
	}
	return true
}

// validateStoredCutoverProof proves the stored drain proof of ONE locked cutover
// row: a valid Kafka group, the fixed topic, a canonical+drained raw boundary, and
// a JSON projection semantically equal to the raw (MySQL normalizes JSON
// whitespace/key order, so compare via the exact-number semantic decoder, never
// bytes). A malformed/tampered row is a visible ErrQuoteCorrupt.
func validateStoredCutoverProof(c *legacyCutoverRow) error {
	corrupt := func(format string, a ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrQuoteCorrupt}, a...)...)
	}
	if c == nil {
		return corrupt("cutover missing")
	}
	if c.KafkaTopic != "seckill.orders" {
		return corrupt("cutover kafka topic")
	}
	if !validCutoverGroup(c.KafkaGroup) {
		return corrupt("cutover kafka group")
	}
	if _, err := validateCutoverBoundaryRaw(c.KafkaBoundaryRaw); err != nil {
		return err
	}
	if len(c.KafkaBoundaryJSON) == 0 || len(c.KafkaBoundaryJSON) > maxCutoverBoundaryRaw {
		return corrupt("cutover boundary JSON projection size")
	}
	// The projection must be a valid array too (no null/duplicate/unknown shape).
	if _, err := decodeCutoverPartitions(c.KafkaBoundaryJSON); err != nil {
		return err
	}
	// Semantic equality (whitespace/key-order insensitive, exact numbers).
	if !equalPayload(string(c.KafkaBoundaryRaw), string(c.KafkaBoundaryJSON)) {
		return corrupt("cutover boundary raw/projection mismatch")
	}
	return nil
}

// validateCutoverShape checks every immutable cutover field the order authority
// depends on. It never re-derives D from the mutable activity: the frozen row is
// the authority. A confirmed phase2 (migrating) or phase3 (normalized_ready)
// record is required for any normalization. It also proves the stored drain proof
// (group/topic/canonical raw/JSON) so a tampered cutover row is rejected.
func validateCutoverShape(c *legacyCutoverRow) error {
	corrupt := func(format string, a ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrQuoteCorrupt}, a...)...)
	}
	if c == nil {
		return corrupt("cutover missing")
	}
	if c.ID == 0 || c.ID > seckillMaxExactID || c.ActivityID == 0 || c.ActivityID > seckillMaxExactID || c.GoodsID == 0 || c.GoodsID > seckillMaxExactID {
		return corrupt("cutover identity")
	}
	if c.Phase != cutoverPhaseMigrating && c.Phase != cutoverPhaseNormalizedReady {
		return corrupt("cutover phase %d", c.Phase)
	}
	if c.Confirmed != 1 {
		return corrupt("cutover not confirmed")
	}
	if c.OriginalPriceCent < 1 || c.OriginalPriceCent > seckillMaxCent || c.OrdinaryPriceCent < 1 || c.OrdinaryPriceCent > seckillMaxCent {
		return corrupt("cutover price")
	}
	if c.StartAtMs <= 0 || c.EndAtMs <= c.StartAtMs || c.EndAtMs > mallsale.MaxEpochMS ||
		c.EffectiveDeadlineMs <= 0 || c.EffectiveDeadlineMs > c.EndAtMs {
		return corrupt("cutover window")
	}
	if c.EffectiveDeadlineMs > mallsale.MaxEpochMS-int64(quotePaymentWindow/time.Millisecond) {
		return corrupt("cutover final deadline overflow")
	}
	if c.KafkaTopic != "seckill.orders" {
		return corrupt("cutover kafka topic")
	}
	if c.CreatedAtMs <= 0 || c.CreatedAtMs > mallsale.MaxEpochMS || c.UpdatedAtMs < c.CreatedAtMs {
		return corrupt("cutover instants")
	}
	// The stored drain proof (group/topic/canonical raw/JSON) is part of the source
	// identity; a tampered row is corruption, never a valid policy3 source.
	if err := validateStoredCutoverProof(c); err != nil {
		return err
	}
	return nil
}

// pendingLegacyMigration reports whether a kind3 order of this activity must be
// refused as "migration in progress" rather than processed by legacy semantics.
// It is consulted only for an order that has no immutable origin yet: once an
// origin exists the controlled core owns the order. A cutover in phase1/2 (or a
// phase3 record with the order still unmigrated) is a retryable migration block.
func (s *Store) pendingLegacyMigration(ctx context.Context, activityID uint64) (bool, error) {
	cutover, err := s.legacyCutoverByActivity(ctx, s.db, activityID)
	if err != nil {
		return false, err
	}
	if cutover == nil {
		return false, nil
	}
	switch cutover.Phase {
	case cutoverPhaseFrozenUnconfirmed, cutoverPhaseMigrating:
		return true, nil
	case cutoverPhaseNormalizedReady:
		// Phase3 means every eligible order was normalized; a created order with
		// no origin now is source corruption, not a legacy fallback. Report it as
		// a migration block so the caller never silently expires/pays it.
		return true, nil
	default:
		return false, fmt.Errorf("%w: cutover phase %d", ErrQuoteCorrupt, cutover.Phase)
	}
}

package main

// Task9b2b fix round 2 focused tests (order): the residual I3/I9 cutover canonical
// layout + stored drain-proof source guard, and the I8 policy-version-1-only intent
// triple. These are written BEFORE the production patch and must fail against the
// current implementation (real RED), not a post-code baseline rollback.
//
// Every fixture runs only in the explicitly owned random schema and writes only its
// own rows; no live market/private resource is touched.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
)

// ---------------------------------------------------------------------------
// I8: policy_version is 1 ONLY when the optional triple is present.

func TestTask9b2bFix2IntentRejectsPolicyZeroTriple(t *testing.T) {
	s := normalizeStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	// Build the exact triple the real producer emits, but with policy_version=0: the
	// existing consumer rejects it, so the normalizer must too.
	var ticketCreated time.Time
	if err := s.db.Raw("SELECT created_at FROM seckill_orders WHERE voucher_no=?", f.voucher).Scan(&ticketCreated).Error; err != nil {
		t.Fatal(err)
	}
	m := map[string]any{
		"voucher": f.voucher, "activity_id": f.activityID, "tenant_id": f.tenant, "goods_id": f.goodsID,
		"price_cent": f.oldPrice, "face_cent": 0, "bonus_cent": 0, "item_type": 1,
		"created_ms": ticketCreated.UnixMilli(),
		"event_id":   "seckill.reservation:" + f.voucher, "transport_version": 2, "policy_version": 0,
	}
	raw, _ := json.Marshal(m)
	if err := s.db.Exec("UPDATE seckill_outbox SET payload=? WHERE voucher_no=? AND kind=1", string(raw), f.voucher).Error; err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
	_, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID)
	if !errors.Is(err, ErrQuoteCorrupt) {
		t.Fatalf("pv0 triple err=%v, want ErrQuoteCorrupt", err)
	}
	if countNormalizedOrigins(t, s, f.voucher) != 0 || quoteRowCount(t, s, f.voucher) != 0 {
		t.Fatal("pv0 triple wrote origin/quote")
	}
	var status int8
	if err := s.db.Raw("SELECT status FROM mall_orders WHERE order_no=?", f.voucher).Scan(&status).Error; err != nil || status != orderStatusCreated {
		t.Fatalf("pv0 triple changed status=%d err=%v", status, err)
	}
	if n := countRows(t, s, "payment_records", f.voucher); n != 0 {
		t.Fatalf("pv0 triple wrote %d payment rows", n)
	}
}

func TestTask9b2bFix2IntentAcceptsPolicyOneTripleAndPlainLegacy(t *testing.T) {
	t.Run("policy1-triple", func(t *testing.T) {
		s := normalizeStore(t)
		f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
		var ticketCreated time.Time
		if err := s.db.Raw("SELECT created_at FROM seckill_orders WHERE voucher_no=?", f.voucher).Scan(&ticketCreated).Error; err != nil {
			t.Fatal(err)
		}
		m := map[string]any{
			"voucher": f.voucher, "activity_id": f.activityID, "tenant_id": f.tenant, "goods_id": f.goodsID,
			"price_cent": f.oldPrice, "face_cent": 0, "bonus_cent": 0, "item_type": 1,
			"created_ms": ticketCreated.UnixMilli(),
			"event_id":   "seckill.reservation:" + f.voucher, "transport_version": 2, "policy_version": 1,
		}
		raw, _ := json.Marshal(m)
		if err := s.db.Exec("UPDATE seckill_outbox SET payload=? WHERE voucher_no=? AND kind=1", string(raw), f.voucher).Error; err != nil {
			t.Fatal(err)
		}
		s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
		if _, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID); err != nil {
			t.Fatalf("pv1 triple rejected: %v", err)
		}
		if countNormalizedOrigins(t, s, f.voucher) != 1 {
			t.Fatal("pv1 triple did not normalize")
		}
	})
	t.Run("plain-legacy-9", func(t *testing.T) {
		// The default fixture intent is the pure 9-field legacy raw (no metadata).
		s := normalizeStore(t)
		f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
		s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
		if _, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID); err != nil {
			t.Fatalf("plain legacy rejected: %v", err)
		}
		if countNormalizedOrigins(t, s, f.voucher) != 1 {
			t.Fatal("plain legacy did not normalize")
		}
	})
}

// ---------------------------------------------------------------------------
// I3/I9: canonical cutover layout readiness (typed not-ready, zero writes).

func TestTask9b2bFix2ReadinessRejectsMalformedCutoverLayout(t *testing.T) {
	for name, ddl := range map[string]string{
		"missing-column":    "ALTER TABLE mall_legacy_cutovers DROP COLUMN kafka_boundary_json",
		"wrong-type":        "ALTER TABLE mall_legacy_cutovers MODIFY effective_deadline_ms BIGINT UNSIGNED NOT NULL",
		"wrong-default":     "ALTER TABLE mall_legacy_cutovers ALTER COLUMN phase SET DEFAULT 2",
		"nonunique-uk":      "ALTER TABLE mall_legacy_cutovers DROP INDEX uk_activity, ADD KEY uk_activity (activity_id)",
		"index-wrong-order": "ALTER TABLE mall_legacy_cutovers DROP INDEX idx_phase_id, ADD KEY idx_phase_id (id,phase)",
		"non-ascii-group":   "ALTER TABLE mall_legacy_cutovers MODIFY kafka_group VARCHAR(120) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL",
		"id-not-autoinc":    "ALTER TABLE mall_legacy_cutovers MODIFY id BIGINT UNSIGNED NOT NULL",
	} {
		t.Run(name, func(t *testing.T) {
			// Each case gets its OWN dedicated schema so a mutated table never
			// poisons another case.
			s := normalizeStore(t)
			f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
			if err := s.db.Exec(ddl).Error; err != nil {
				t.Fatalf("apply mutation %q: %v", ddl, err)
			}
			s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
			_, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID)
			if err == nil {
				t.Fatalf("malformed cutover layout %q accepted", name)
			}
			var me *mallerr.Error
			if !errors.As(err, &me) || me.Code != mallerr.CodeUpstreamUnavailable || !me.Retryable {
				t.Fatalf("layout %q must be typed retryable MALL_50003, got %v", name, err)
			}
			if countNormalizedOrigins(t, s, f.voucher) != 0 || quoteRowCount(t, s, f.voucher) != 0 {
				t.Fatalf("layout %q wrote origin/quote", name)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// I9: stored drain-proof source guard on the canonical cutover row.

// TestTask9b2bFix2CutoverRowProofRejectsBadBoundaries proves a tampered/malformed
// stored boundary (empty sentinel, lagging partition, duplicate/gap/out-of-order,
// JSON projection mismatch) is a visible ErrQuoteCorrupt with ZERO writes.
func TestTask9b2bFix2CutoverRowProofRejectsBadBoundaries(t *testing.T) {
	type tc struct {
		name       string
		raw        string
		projection string
		group      string
	}
	cases := []tc{
		{name: "empty-sentinel", raw: "[]", projection: "[]", group: "seckill-persist"},
		{name: "lagging", raw: `[{"partition":0,"high_watermark":4,"committed_offset":3}]`, projection: `[{"partition":0,"high_watermark":4,"committed_offset":3}]`, group: "seckill-persist"},
		{name: "duplicate-partition", raw: `[{"partition":0,"high_watermark":4,"committed_offset":4},{"partition":0,"high_watermark":4,"committed_offset":4}]`, projection: `[{"partition":0,"high_watermark":4,"committed_offset":4},{"partition":0,"high_watermark":4,"committed_offset":4}]`, group: "seckill-persist"},
		{name: "gap", raw: `[{"partition":0,"high_watermark":4,"committed_offset":4},{"partition":2,"high_watermark":4,"committed_offset":4}]`, projection: `[{"partition":0,"high_watermark":4,"committed_offset":4},{"partition":2,"high_watermark":4,"committed_offset":4}]`, group: "seckill-persist"},
		{name: "json-mismatch", raw: `[{"partition":0,"high_watermark":4,"committed_offset":4}]`, projection: `[{"partition":0,"high_watermark":5,"committed_offset":5}]`, group: "seckill-persist"},
		{name: "blank-group", raw: `[{"partition":0,"high_watermark":4,"committed_offset":4}]`, projection: `[{"partition":0,"high_watermark":4,"committed_offset":4}]`, group: ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := normalizeStore(t)
			f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
			if err := s.db.Exec("UPDATE mall_legacy_cutovers SET kafka_boundary_raw=?,kafka_boundary_json=?,kafka_group=? WHERE id=?",
				c.raw, c.projection, c.group, f.cutoverID).Error; err != nil {
				t.Fatal(err)
			}
			s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
			_, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID)
			if !errors.Is(err, ErrQuoteCorrupt) {
				t.Fatalf("bad boundary %q err=%v, want ErrQuoteCorrupt", c.name, err)
			}
			if countNormalizedOrigins(t, s, f.voucher) != 0 || quoteRowCount(t, s, f.voucher) != 0 {
				t.Fatalf("bad boundary %q wrote origin/quote", c.name)
			}
			var status int8
			if err := s.db.Raw("SELECT status FROM mall_orders WHERE order_no=?", f.voucher).Scan(&status).Error; err != nil || status != orderStatusCreated {
				t.Fatalf("bad boundary %q changed status=%d err=%v", c.name, status, err)
			}
		})
	}
}

// TestTask9b2bFix2CutoverRowProofAcceptsMySQLNormalizedJSON proves a VALID stored
// proof survives MySQL JSON normalization (whitespace/key order) and large exact
// integers (no float rounding): raw and projection compare semantically, not by
// bytes.
func TestTask9b2bFix2CutoverRowProofAcceptsMySQLNormalizedJSON(t *testing.T) {
	s := normalizeStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	// A large exact high watermark (beyond float53) with a reordered/whitespace
	// JSON projection: MySQL stores JSON normalized, so raw != projection bytes.
	const hw = int64(9007199254740993) // 2^53 + 1, not exactly representable as float64
	raw := `[{"partition":0,"high_watermark":9007199254740993,"committed_offset":9007199254740993}]`
	projection := `[{"high_watermark": 9007199254740993, "committed_offset": 9007199254740993, "partition": 0}]`
	if err := s.db.Exec("UPDATE mall_legacy_cutovers SET kafka_boundary_raw=?,kafka_boundary_json=? WHERE id=?",
		raw, projection, f.cutoverID).Error; err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
	if _, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID); err != nil {
		t.Fatalf("valid MySQL-normalized proof rejected: %v", err)
	}
	if countNormalizedOrigins(t, s, f.voucher) != 1 {
		t.Fatal("valid proof did not normalize")
	}
	// Sanity: the constant really exceeds float53 exactness.
	if int64(float64(hw)) == hw {
		t.Fatal("test constant must exceed float64 exact integer range")
	}
}

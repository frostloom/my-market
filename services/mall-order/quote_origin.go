package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallsale"
	"gorm.io/gorm"
)

// Managed quotation phase vocabulary. Only these two values are ever written;
// no fuzzy string state is accepted from callers or stored history.
const (
	quotePhasePromotion = "promotion"
	quotePhaseOrdinary  = "ordinary"
)

// quotePaymentWindow is the fixed payment window after the promotion deadline
// D. It is applied to the SQL deadline, never to message-processing time.
const quotePaymentWindow = 30 * time.Minute

var (
	// ErrQuoteNotReady reports that the managed quote core was invoked without
	// both explicit SQL-ownership switches. Legacy mode keeps every old path.
	ErrQuoteNotReady = errors.New("mall-order: managed quotes require managedQuotes and rocketMQTasks")
	// ErrQuoteNoOrigin reports a managed order without its immutable origin.
	// Missing anchors are never inferred from mutable goods/order fields.
	ErrQuoteNoOrigin = errors.New("mall-order: managed order origin missing")
	// ErrQuoteCorrupt reports an anchor/prepare/history row that cannot be the
	// authoritative accepted snapshot.
	ErrQuoteCorrupt = errors.New("mall-order: managed order quote metadata corrupt")
	// ErrQuoteFutureVersion rejects a deadline wake whose quote version is newer
	// than the SQL current version; it must not commit any refresh.
	ErrQuoteFutureVersion = errors.New("mall-order: future quote version wake rejected")
	// ErrQuoteClockBackward rejects an adjudication whose business clock moved
	// back behind an already-applied ordinary quote; the promotion price must
	// never be resurrected by a clock regression.
	ErrQuoteClockBackward = errors.New("mall-order: quote adjudication clock moved backward")
)

// ManagedSeckillSnapshot is the trusted immutable acceptance snapshot supplied
// by the seckill authority. It is never re-derived from mutable goods rows.
type ManagedSeckillSnapshot struct {
	EventID, Voucher                                              string
	TenantID, ActivityID, AllocationID, GoodsID, PromotionVersion uint64
	PolicyVersion                                                 uint32
	AcceptedAtMS, StartAtMS, EndAtMS                              int64
	OrdinaryPriceCent, SeckillPriceCent, FaceValueCent, BonusCent int64
	ItemType                                                      int8
}

// quoteOriginRow is the append-only mall_order_origins row.
type quoteOriginRow struct {
	ID                uint64
	OrderNo           string
	EventID           string
	TenantID          uint64
	ActivityID        uint64
	AllocationID      uint64
	GoodsID           uint64
	PromotionVersion  uint64
	PolicyVersion     uint32
	AcceptedAtMS      int64
	StartAtMS         int64
	EndAtMS           int64
	OrdinaryPriceCent int64
	SeckillPriceCent  int64
	FaceValueCent     int64
	BonusCent         int64
	ItemType          int8
	CreatedAtMS       int64
}

func (quoteOriginRow) TableName() string { return "mall_order_origins" }

func (r quoteOriginRow) matchesSnapshot(m ManagedSeckillSnapshot) bool {
	return r.OrderNo == m.Voucher && r.EventID == m.EventID && r.TenantID == m.TenantID &&
		r.ActivityID == m.ActivityID && r.AllocationID == m.AllocationID && r.GoodsID == m.GoodsID &&
		r.PromotionVersion == m.PromotionVersion && r.PolicyVersion == m.PolicyVersion &&
		r.AcceptedAtMS == m.AcceptedAtMS && r.StartAtMS == m.StartAtMS && r.EndAtMS == m.EndAtMS &&
		r.OrdinaryPriceCent == m.OrdinaryPriceCent && r.SeckillPriceCent == m.SeckillPriceCent &&
		r.FaceValueCent == m.FaceValueCent && r.BonusCent == m.BonusCent && r.ItemType == m.ItemType
}

// prepareSnapshot is the strict projection of the durable promotion.prepare
// payload frozen by Task5b. It intentionally mirrors only the fields the order
// authority needs; no seckill internal type is imported.
type prepareSnapshot struct {
	SchemaVersion       uint32 `json:"schema_version"`
	ActivityID          uint64 `json:"activity_id"`
	GoodsID             uint64 `json:"goods_id"`
	AllocationID        uint64 `json:"allocation_id"`
	AllocationSource    string `json:"allocation_source"`
	Quantity            int32  `json:"quantity"`
	OrdinaryPriceCent   int64  `json:"ordinary_price_cent"`
	SeckillPriceCent    int64  `json:"seckill_price_cent"`
	StartAtMS           int64  `json:"start_at_ms"`
	EndAtMS             int64  `json:"end_at_ms"`
	EffectiveDeadlineMS int64  `json:"effective_deadline_ms"`
	PromotionVersion    uint64 `json:"promotion_version"`
	ItemType            int8   `json:"item_type"`
	FaceCent            int64  `json:"face_cent"`
	BonusCent           int64  `json:"bonus_cent"`
	Operator            string `json:"operator"`
}

var prepareFields = []string{
	"schema_version", "activity_id", "goods_id", "allocation_id", "allocation_source", "quantity",
	"ordinary_price_cent", "seckill_price_cent", "start_at_ms", "end_at_ms", "effective_deadline_ms",
	"promotion_version", "item_type", "face_cent", "bonus_cent", "operator",
}

func validQuoteInstant(now time.Time) bool {
	if now.IsZero() {
		return false
	}
	ms := now.UnixMilli()
	return ms > 0 && ms <= mallsale.MaxEpochMS
}

// validateManagedSnapshot rejects an untrusted acceptance snapshot before SQL.
func validateManagedSnapshot(m ManagedSeckillSnapshot) error {
	invalid := func(format string, a ...any) error {
		return mallerr.E(mallerr.CodeInvalidParam, false, format, a...)
	}
	if !taskASCII(m.EventID, 128) {
		return invalid("秒杀受理事件 ID 非法")
	}
	if !validSeckillVoucher(m.Voucher) {
		return invalid("秒杀凭证格式非法")
	}
	ids := []struct {
		name string
		v    uint64
	}{{"tenant", m.TenantID}, {"activity", m.ActivityID}, {"allocation", m.AllocationID}, {"goods", m.GoodsID}}
	for _, id := range ids {
		if id.v == 0 || id.v > seckillMaxExactID {
			return invalid("秒杀受理 %s ID 非法", id.name)
		}
	}
	if m.PolicyVersion != mallsale.PolicyManaged {
		return invalid("秒杀受理策略版本非法")
	}
	if m.PromotionVersion == 0 || m.PromotionVersion > seckillMaxExactID {
		return invalid("秒杀受理促销版本非法")
	}
	if m.StartAtMS <= 0 || m.EndAtMS <= m.StartAtMS || m.EndAtMS > mallsale.MaxEpochMS {
		return invalid("秒杀受理活动窗口非法")
	}
	if m.AcceptedAtMS < m.StartAtMS || m.AcceptedAtMS >= m.EndAtMS || m.AcceptedAtMS > mallsale.MaxEpochMS {
		return invalid("秒杀受理时刻非法")
	}
	if m.OrdinaryPriceCent < 1 || m.OrdinaryPriceCent > seckillMaxCent || m.SeckillPriceCent < 1 || m.SeckillPriceCent > m.OrdinaryPriceCent {
		return invalid("秒杀受理价格非法")
	}
	if m.FaceValueCent < 0 || m.FaceValueCent > seckillMaxCent || m.BonusCent < 0 || m.BonusCent > seckillMaxCent {
		return invalid("秒杀受理履约金额非法")
	}
	if m.ItemType != typeGeneral && m.ItemType != typeCredit {
		return invalid("秒杀受理履约类型非法")
	}
	if m.ItemType == typeCredit && (m.FaceValueCent > seckillMaxCent-m.BonusCent || (m.FaceValueCent == 0 && m.BonusCent == 0)) {
		return invalid("秒杀受理入账金额须为正且不越界")
	}
	return nil
}

// loadPrepareSnapshot reads the durable frozen prepare intent for one activity
// version. Identity, topic, schema and every payload field are validated; a
// missing/malformed intent is a hard error, never a reason to re-read goods.
func loadPrepareSnapshot(tx *gorm.DB, activityID, version uint64) (prepareSnapshot, error) {
	var p prepareSnapshot
	var row struct {
		EventType, Topic, AggregateID string
		SchemaVersion                 uint32
		AggregateVersion              uint64
		PayloadRaw                    []byte
	}
	eventID := fmt.Sprintf("promotion.prepare:%d:%d", activityID, version)
	err := tx.Table("mall_message_outbox").
		Select("event_type,topic,aggregate_id,schema_version,aggregate_version,payload_raw").
		Where("event_id=?", eventID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return p, fmt.Errorf("%w: prepare intent %s missing", ErrQuoteCorrupt, eventID)
	}
	if err != nil {
		return p, err
	}
	if row.EventType != "promotion.prepare" || row.Topic != "mall_seckill_orders_v2" ||
		row.AggregateID != fmt.Sprint(activityID) || row.SchemaVersion != 1 || row.AggregateVersion != version {
		return p, fmt.Errorf("%w: prepare intent identity", ErrQuoteCorrupt)
	}
	if err := decodePreparePayload(row.PayloadRaw, &p); err != nil {
		return p, err
	}
	if p.SchemaVersion != 1 || p.ActivityID != activityID || p.PromotionVersion != version ||
		p.GoodsID == 0 || p.GoodsID > seckillMaxExactID || p.AllocationID == 0 || p.AllocationID > seckillMaxExactID ||
		(p.AllocationSource != "finite_goods" && p.AllocationSource != "unlimited") ||
		p.Quantity < 1 || p.Quantity > 1000000 ||
		p.OrdinaryPriceCent < 1 || p.OrdinaryPriceCent > seckillMaxCent ||
		p.SeckillPriceCent < 1 || p.SeckillPriceCent > p.OrdinaryPriceCent ||
		p.StartAtMS <= 0 || p.EndAtMS <= p.StartAtMS || p.EndAtMS > mallsale.MaxEpochMS ||
		p.EffectiveDeadlineMS != p.EndAtMS ||
		(p.ItemType != typeGeneral && p.ItemType != typeCredit) ||
		p.FaceCent < 0 || p.FaceCent > seckillMaxCent || p.BonusCent < 0 || p.BonusCent > seckillMaxCent {
		return p, fmt.Errorf("%w: prepare payload fields", ErrQuoteCorrupt)
	}
	if p.ItemType == typeCredit && (p.FaceCent > seckillMaxCent-p.BonusCent || (p.FaceCent == 0 && p.BonusCent == 0)) {
		return p, fmt.Errorf("%w: prepare payload credit total", ErrQuoteCorrupt)
	}
	return p, nil
}

// decodePreparePayload requires the exact field set (no missing, null, or extra
// fields) before strict decoding, so a partial payload can never look valid.
func decodePreparePayload(raw []byte, out *prepareSnapshot) error {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return fmt.Errorf("%w: empty prepare payload", ErrQuoteCorrupt)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return fmt.Errorf("%w: prepare payload JSON", ErrQuoteCorrupt)
	}
	if len(fields) != len(prepareFields) {
		return fmt.Errorf("%w: prepare payload field set", ErrQuoteCorrupt)
	}
	for _, key := range prepareFields {
		v, ok := fields[key]
		if !ok || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return fmt.Errorf("%w: prepare payload missing %s", ErrQuoteCorrupt, key)
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("%w: prepare payload decode", ErrQuoteCorrupt)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("%w: prepare payload trailing JSON", ErrQuoteCorrupt)
	}
	return nil
}

// validateOriginShape checks every immutable origin field for structural
// validity (bounded IDs/epochs/prices/window) without re-reading mutable
// goods/activity. It is the anchor check for terminal orders too: a damaged
// positive amount or window is corruption, not a reason to keep serving.
//
// Policy3 (normalized legacy M) differs ONLY in the strategy-specific meaning of
// a few fields: allocation_id must be 0, accepted_at is the original order
// creation instant (which may be at/after the frozen end because a late legacy
// queue event is allowed), and the old promotion price may exceed the confirmed
// ordinary price (no fabricated discount). The common ID/range/item/credit checks
// stay identical; policy2 keeps its strict positive-allocation shape.
func validateOriginShape(o *quoteOriginRow) error {
	corrupt := func(format string, a ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrQuoteCorrupt}, a...)...)
	}
	if !validSeckillVoucher(o.OrderNo) || !taskASCII(o.EventID, 128) || o.EventID == "" {
		return corrupt("origin identity")
	}
	switch o.PolicyVersion {
	case mallsale.PolicyManaged:
		if o.AllocationID == 0 || o.AllocationID > seckillMaxExactID {
			return corrupt("origin id")
		}
	case mallsale.PolicyNormalizedLegacy:
		if o.AllocationID != 0 {
			return corrupt("normalized legacy origin allocation")
		}
		if o.EventID != "legacy.normalized:"+o.OrderNo {
			return corrupt("normalized legacy origin event id")
		}
	default:
		return corrupt("origin policy/version")
	}
	for _, id := range []uint64{o.TenantID, o.ActivityID, o.GoodsID} {
		if id == 0 || id > seckillMaxExactID {
			return corrupt("origin id")
		}
	}
	if o.PromotionVersion == 0 || o.PromotionVersion > seckillMaxExactID {
		return corrupt("origin policy/version")
	}
	if o.StartAtMS <= 0 || o.EndAtMS <= o.StartAtMS || o.EndAtMS > mallsale.MaxEpochMS ||
		o.AcceptedAtMS <= 0 || o.CreatedAtMS <= 0 || o.CreatedAtMS > mallsale.MaxEpochMS {
		return corrupt("origin window")
	}
	if o.PolicyVersion == mallsale.PolicyManaged {
		// Policy2 acceptance is inside the promotion window and before its end.
		if o.AcceptedAtMS < o.StartAtMS || o.AcceptedAtMS >= o.EndAtMS {
			return corrupt("origin window")
		}
	} else if o.AcceptedAtMS > mallsale.MaxEpochMS {
		return corrupt("origin window")
	}
	if o.OrdinaryPriceCent < 1 || o.OrdinaryPriceCent > seckillMaxCent || o.SeckillPriceCent < 1 || o.SeckillPriceCent > seckillMaxCent {
		return corrupt("origin price")
	}
	// Policy2 keeps the strict "promotion price never above ordinary" invariant.
	// Policy3 restores the ORIGINAL legacy promotion price, which may legitimately
	// exceed the newly confirmed ordinary price; only the bounds above apply.
	if o.PolicyVersion == mallsale.PolicyManaged && o.SeckillPriceCent > o.OrdinaryPriceCent {
		return corrupt("origin price")
	}
	if o.FaceValueCent < 0 || o.FaceValueCent > seckillMaxCent || o.BonusCent < 0 || o.BonusCent > seckillMaxCent {
		return corrupt("origin fulfillment amount")
	}
	if o.ItemType != typeGeneral && o.ItemType != typeCredit {
		return corrupt("origin item type")
	}
	if o.ItemType == typeCredit && (o.FaceValueCent > seckillMaxCent-o.BonusCent || (o.FaceValueCent == 0 && o.BonusCent == 0)) {
		return corrupt("origin credit total")
	}
	return nil
}

// validateOriginAgainstPrepare re-checks the immutable origin against the frozen
// promotion.prepare intent captured at acceptance. Mutable goods/activity drift is
// irrelevant here: the prepare payload is the durable authority, so a positive but
// altered origin amount/window/fulfillment identity is still detected for terminal
// orders that never re-derive the activity deadline.
//
// Policy3 has no promotion.prepare: its durable authority is the confirmed
// canonical cutover plus the original legacy ticket/create-intent, which
// validateOriginAgainstLegacySource proves instead. The two policies never share
// a validation branch.
func validateOriginAgainstPrepare(tx *gorm.DB, origin *quoteOriginRow, cutover *legacyCutoverRow) error {
	switch origin.PolicyVersion {
	case mallsale.PolicyManaged:
		if cutover != nil {
			return fmt.Errorf("%w: policy2 origin carries a cutover", ErrQuoteCorrupt)
		}
		p, err := loadPrepareSnapshot(tx, origin.ActivityID, origin.PromotionVersion)
		if err != nil {
			return err
		}
		if p.ActivityID != origin.ActivityID || p.GoodsID != origin.GoodsID || p.AllocationID != origin.AllocationID ||
			p.PromotionVersion != origin.PromotionVersion || p.OrdinaryPriceCent != origin.OrdinaryPriceCent ||
			p.SeckillPriceCent != origin.SeckillPriceCent || p.StartAtMS != origin.StartAtMS ||
			p.EndAtMS != origin.EndAtMS || p.EffectiveDeadlineMS != origin.EndAtMS ||
			p.ItemType != origin.ItemType || p.FaceCent != origin.FaceValueCent || p.BonusCent != origin.BonusCent {
			return fmt.Errorf("%w: origin/prepare mismatch", ErrQuoteCorrupt)
		}
		return nil
	case mallsale.PolicyNormalizedLegacy:
		return validateOriginAgainstLegacySource(tx, origin, cutover)
	default:
		return fmt.Errorf("%w: origin policy/version", ErrQuoteCorrupt)
	}
}

// managedDeadline derives D=min(origin end, positive activity stop) from locked
// SQL rows and verifies the frozen identity/deadline metadata. Policy3 uses the
// confirmed canonical cutover D (never a re-derivation from the mutable activity)
// and the frozen original window/price. Policy2 stays strict.
func managedDeadline(act *mallsale.Activity, origin *quoteOriginRow, cutover *legacyCutoverRow) (int64, error) {
	corrupt := func(format string, a ...any) (int64, error) {
		return 0, fmt.Errorf("%w: "+format, append([]any{ErrQuoteCorrupt}, a...)...)
	}
	if origin.PolicyVersion == mallsale.PolicyNormalizedLegacy {
		return normalizedLegacyDeadline(act, origin, cutover)
	}
	if act.ID != origin.ActivityID || act.GoodsID != origin.GoodsID || act.PolicyVersion != mallsale.PolicyManaged || act.PromotionVersion < origin.PromotionVersion {
		return corrupt("activity identity/version")
	}
	switch act.PromotionState {
	case mallsale.StateActive, mallsale.StateStopped:
	default:
		return 0, fmt.Errorf("%w: activity %d promotion state %d", ErrTaskNotReady, act.ID, act.PromotionState)
	}
	if act.StartAt.UnixMilli() != origin.StartAtMS || act.EndAt.UnixMilli() != origin.EndAtMS {
		return corrupt("activity window")
	}
	if act.OrdinaryPriceCent != origin.OrdinaryPriceCent || act.PriceCent != origin.SeckillPriceCent {
		return corrupt("activity price")
	}
	if act.StopAtMS < 0 || act.StopAtMS > mallsale.MaxEpochMS {
		return corrupt("activity stop")
	}
	D := origin.EndAtMS
	if act.StopAtMS > 0 && act.StopAtMS < D {
		D = act.StopAtMS
	}
	if act.EffectiveDeadlineMS != D {
		return corrupt("effective deadline")
	}
	if D <= 0 || D > mallsale.MaxEpochMS-int64(quotePaymentWindow/time.Millisecond) {
		return corrupt("final payment deadline overflow")
	}
	return D, nil
}

// normalizedLegacyDeadline is the policy3 branch: the frozen confirmed cutover is
// the sole D authority, and the legacy activity must still be the original
// policy0/legacy_independent row whose price/window the cutover froze. A later
// goods pointer or activity stop change must never re-derive D.
func normalizedLegacyDeadline(act *mallsale.Activity, origin *quoteOriginRow, cutover *legacyCutoverRow) (int64, error) {
	corrupt := func(format string, a ...any) (int64, error) {
		return 0, fmt.Errorf("%w: "+format, append([]any{ErrQuoteCorrupt}, a...)...)
	}
	if cutover == nil {
		return corrupt("normalized origin without cutover")
	}
	if err := validateCutoverShape(cutover); err != nil {
		return 0, err
	}
	if cutover.ID != origin.PromotionVersion || cutover.ActivityID != origin.ActivityID || cutover.GoodsID != origin.GoodsID {
		return corrupt("cutover/origin identity")
	}
	if act.PolicyVersion != 0 || act.PromotionState != 0 {
		// Legacy activities keep policy_version 0 and promotion_state 0.
		return corrupt("activity policy")
	}
	if act.Status != 3 {
		// The frozen legacy activity is ended (status3); a partial freeze that left
		// it online is not a valid policy3 source.
		return corrupt("activity not ended/frozen")
	}
	if act.GoodsID != cutover.GoodsID {
		return corrupt("activity goods")
	}
	if act.AllocationID != 0 || (act.AllocationSource != "" && act.AllocationSource != "legacy_independent") {
		return corrupt("activity allocation source")
	}
	if act.StartAt.UnixMilli() != cutover.StartAtMs || act.EndAt.UnixMilli() != cutover.EndAtMs || act.PriceCent != cutover.OriginalPriceCent {
		return corrupt("activity frozen window/price")
	}
	if origin.StartAtMS != cutover.StartAtMs || origin.EndAtMS != cutover.EndAtMs ||
		origin.OrdinaryPriceCent != cutover.OrdinaryPriceCent || origin.SeckillPriceCent != cutover.OriginalPriceCent {
		return corrupt("origin/cutover mismatch")
	}
	D := cutover.EffectiveDeadlineMs
	if D <= 0 || D > mallsale.MaxEpochMS-int64(quotePaymentWindow/time.Millisecond) {
		return corrupt("final payment deadline overflow")
	}
	return D, nil
}

// validateManagedActivityForCreate cross-checks the locked activity, allocation
// anchor and frozen prepare payload against the acceptance snapshot.
func validateManagedActivityForCreate(act *mallsale.Activity, allocation *allocationAnchor, prepare prepareSnapshot, m ManagedSeckillSnapshot, now time.Time) (int64, error) {
	corrupt := func(format string, a ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrQuoteCorrupt}, a...)...)
	}
	if act.ID != m.ActivityID || act.GoodsID != m.GoodsID || act.PolicyVersion != mallsale.PolicyManaged ||
		act.AllocationID != m.AllocationID || act.PromotionVersion < m.PromotionVersion {
		return 0, corrupt("activity identity/version")
	}
	switch act.PromotionState {
	case mallsale.StateActive, mallsale.StateStopped:
	default:
		return 0, fmt.Errorf("%w: activity %d promotion state %d", ErrTaskNotReady, act.ID, act.PromotionState)
	}
	if act.StartAt.UnixMilli() != m.StartAtMS || act.EndAt.UnixMilli() != m.EndAtMS {
		return 0, corrupt("activity window")
	}
	if act.OrdinaryPriceCent != m.OrdinaryPriceCent || act.PriceCent != m.SeckillPriceCent {
		return 0, corrupt("activity price")
	}
	if allocation.ID != m.AllocationID || allocation.ActivityID != m.ActivityID || allocation.GoodsID != m.GoodsID ||
		allocation.Source != act.AllocationSource || allocation.Source != prepare.AllocationSource {
		return 0, corrupt("allocation anchor")
	}
	if allocation.Source != "finite_goods" && allocation.Source != "unlimited" {
		return 0, corrupt("allocation source")
	}
	if allocation.Reserved > allocation.Total || allocation.Sold > allocation.Total-allocation.Reserved || allocation.Returned > allocation.Total-allocation.Reserved-allocation.Sold {
		return 0, corrupt("allocation counters")
	}
	if prepare.ActivityID != m.ActivityID || prepare.GoodsID != m.GoodsID || prepare.AllocationID != m.AllocationID ||
		prepare.PromotionVersion != m.PromotionVersion || prepare.OrdinaryPriceCent != m.OrdinaryPriceCent ||
		prepare.SeckillPriceCent != m.SeckillPriceCent || prepare.StartAtMS != m.StartAtMS ||
		prepare.EndAtMS != m.EndAtMS || prepare.EffectiveDeadlineMS != m.EndAtMS ||
		prepare.ItemType != m.ItemType || prepare.FaceCent != m.FaceValueCent || prepare.BonusCent != m.BonusCent {
		return 0, corrupt("prepare snapshot mismatch")
	}
	origin := quoteOriginRow{
		ActivityID: m.ActivityID, GoodsID: m.GoodsID, PromotionVersion: m.PromotionVersion,
		StartAtMS: m.StartAtMS, EndAtMS: m.EndAtMS, OrdinaryPriceCent: m.OrdinaryPriceCent, SeckillPriceCent: m.SeckillPriceCent,
	}
	D, err := managedDeadline(act, &origin, nil)
	if err != nil {
		return 0, err
	}
	// The acceptance must lie inside the promotion window and not be in the future.
	if m.AcceptedAtMS < m.StartAtMS || m.AcceptedAtMS >= D {
		return 0, corrupt("acceptance outside promotion window")
	}
	if !validQuoteInstant(now) || m.AcceptedAtMS > now.UnixMilli() {
		return 0, corrupt("acceptance after server clock")
	}
	return D, nil
}

// allocationAnchor is the read-only inventory anchor projection. The core never
// mutates reserved/sold/returned; reconciliation belongs to Task5b/6b.
type allocationAnchor struct {
	ID, ActivityID, GoodsID                  uint64
	Source                                   string
	Total, Reserved, Sold, Returned, Version uint64
}

func (allocationAnchor) TableName() string { return "mall_inventory_allocations" }

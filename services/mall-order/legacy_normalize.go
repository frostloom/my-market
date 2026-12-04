package main

// legacy_normalize.go: Task9b2b controlled legacy-M order normalization.
//
// NormalizeLegacySeckillOrder converts ONE already-created kind3 M order of a
// frozen+confirmed legacy activity onto the controlled quotation core by
// appending a policy3 immutable origin plus quote version 1. It never inserts a
// new order, never touches legacy stock and never fabricates a prepare/allocation.
//
// Lock order is goods → activity → cutover → order → origin/quote/payment/task,
// matching the shared quote prefix; the source facts (canonical cutover, legacy
// ticket, original create intent and immutable order line) are re-read under
// those locks, never trusted from the pre-read.
//
// AcceptedAt is the ORIGINAL order creation instant, so a legacy order that was
// queued past the frozen deadline still gets the original window (never extended
// by migration time). The first quote is adjudicated from the current instant
// against the frozen D and D+30min: promotion before D, ordinary at/after D, and
// a closed(timeout) order at/after D+30min.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallsale"
	mysqldrv "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// legacyTicketRow is the order-local projection of one seckill_orders ticket. The
// order authority never imports the seckill Store; it reads this narrow shape.
type legacyTicketRow struct {
	ID                   uint64 `gorm:"column:id"`
	VoucherNo            string `gorm:"column:voucher_no"`
	ActivityID           uint64 `gorm:"column:activity_id"`
	TenantID             uint64 `gorm:"column:tenant_id"`
	Status               int8   `gorm:"column:status"`
	CreatedAt, UpdatedAt time.Time
}

func (legacyTicketRow) TableName() string { return "seckill_orders" }

// legacy seckill_orders status vocabulary (mirrors the seckill authority).
const (
	legacyTicketQueued         int8 = 1
	legacyTicketPendingPayment int8 = 2
	legacyTicketPaid           int8 = 3
	legacyTicketFulfilled      int8 = 4
	legacyTicketTimeout        int8 = 5
	legacyTicketCancelled      int8 = 6
)

// legacyCreateIntent is the strict projection of the original create-order intent
// the seckill authority enqueued for one legacy voucher. Only the nine immutable
// legacy fields are accepted; policy2 metadata must be absent (a legacy M source
// never carries it).
type legacyCreateIntent struct {
	Voucher    string `json:"voucher"`
	ActivityID uint64 `json:"activity_id"`
	TenantID   uint64 `json:"tenant_id"`
	GoodsID    uint64 `json:"goods_id"`
	PriceCent  int64  `json:"price_cent"`
	FaceCent   int64  `json:"face_cent"`
	BonusCent  int64  `json:"bonus_cent"`
	ItemType   int8   `json:"item_type"`
	CreatedMs  int64  `json:"created_ms"`
	// Optional metadata is policy1-only (see validateLegacyOptionalMetadata).
	EventID          string `json:"event_id,omitempty"`
	TransportVersion uint32 `json:"transport_version,omitempty"`
	PolicyVersion    uint32 `json:"policy_version,omitempty"`
}

var legacyCreateFields = []string{"voucher", "activity_id", "tenant_id", "goods_id", "price_cent", "face_cent", "bonus_cent", "item_type", "created_ms"}

// legacyOptionalFields is the COMPLETE optional metadata triple a real legacy
// source may carry (the exact shape json.Marshal produces for a versioned legacy
// event). It is either entirely absent (pure 9-field legacy raw) or a complete,
// contract-valid triple; a partial/unknown/duplicate/null set is rejected.
var legacyOptionalFields = []string{"event_id", "transport_version", "policy_version"}

// loadLegacyCreateIntent strictly decodes the original seckill_outbox kind=1
// payload. Missing/null/unknown/duplicate keys are rejected so a partial or
// policy2-smuggled payload can never authorize a policy3 origin. The nine base
// fields are mandatory; the optional metadata triple (event_id/transport_version/
// policy_version) is accepted ONLY when it is the complete, contract-valid legacy
// shape (event_id == "seckill.reservation:"+voucher, transport 2, policy 0/1).
func loadLegacyCreateIntent(raw []byte) (legacyCreateIntent, error) {
	var intent legacyCreateIntent
	if len(raw) == 0 || string(raw) == "null" {
		return intent, fmt.Errorf("%w: empty legacy create intent", ErrQuoteCorrupt)
	}
	if err := rejectDuplicateTopLevelKeys(raw); err != nil {
		return intent, fmt.Errorf("%w: legacy create intent keys", ErrQuoteCorrupt)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return intent, fmt.Errorf("%w: legacy create intent JSON", ErrQuoteCorrupt)
	}
	for _, key := range legacyCreateFields {
		v, ok := fields[key]
		if !ok || string(v) == "null" {
			return intent, fmt.Errorf("%w: legacy create intent missing %s", ErrQuoteCorrupt, key)
		}
	}
	// Exactly the nine base fields, or the nine base fields plus the complete
	// optional triple. Anything else (extra key, partial triple) is rejected.
	hasOptional := false
	for _, key := range legacyOptionalFields {
		if _, ok := fields[key]; ok {
			hasOptional = true
		}
	}
	want := len(legacyCreateFields)
	if hasOptional {
		want += len(legacyOptionalFields)
	}
	if len(fields) != want {
		return intent, fmt.Errorf("%w: legacy create intent field set", ErrQuoteCorrupt)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&intent); err != nil {
		return intent, fmt.Errorf("%w: legacy create intent decode", ErrQuoteCorrupt)
	}
	if hasOptional {
		if err := validateLegacyOptionalMetadata(intent.Voucher, fields); err != nil {
			return intent, err
		}
	}
	return intent, nil
}

// validateLegacyOptionalMetadata accepts only the exact contract-valid legacy
// metadata triple. It mirrors seckill.Event.ValidateVersions/ValidateVersionFields
// for policy 1 (never inventing a shape the consumer would reject): event_id is
// "seckill.reservation:"+voucher, transport_version is 2 (RocketMQ), and
// policy_version is 1 ONLY. A pure 9-field legacy raw (no metadata) stays valid;
// a policy0 triple is impossible from the real source and is rejected.
func validateLegacyOptionalMetadata(voucher string, fields map[string]json.RawMessage) error {
	bad := func(format string, a ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrQuoteCorrupt}, a...)...)
	}
	var eventID string
	if raw, ok := fields["event_id"]; !ok || string(raw) == "null" || json.Unmarshal(raw, &eventID) != nil {
		return bad("legacy intent event_id")
	}
	if eventID != "seckill.reservation:"+voucher {
		return bad("legacy intent event_id mismatch")
	}
	var transport uint32
	if raw, ok := fields["transport_version"]; !ok || string(raw) == "null" || json.Unmarshal(raw, &transport) != nil {
		return bad("legacy intent transport_version")
	}
	// The existing seckill consumer accepts only RocketMQ (2) for a versioned raw.
	if transport != 2 {
		return bad("legacy intent transport_version")
	}
	var policy uint32
	if raw, ok := fields["policy_version"]; !ok || string(raw) == "null" || json.Unmarshal(raw, &policy) != nil {
		return bad("legacy intent policy_version")
	}
	if policy != 1 {
		// The existing seckill consumer (Event.ValidateVersions) accepts only
		// policy1 for a versioned legacy raw; policy0/2/3 triples cannot be produced
		// by the real source and are rejected here.
		return bad("legacy intent policy_version")
	}
	return nil
}

// legacySourceMode selects which source checks a legacy create-intent validation
// performs. It is an explicit typed mode, never an untrusted boolean.
type legacySourceMode int

const (
	// legacySourceFirst validates the ORIGINAL order snapshot against the intent and
	// ticket on the FIRST normalization (amount/idem/line/display/created window).
	legacySourceFirst legacySourceMode = iota + 1
	// legacySourceReplay validates an already-normalized origin; it must NOT compare
	// mutable order amount/display (a post-D reprice legitimately changed them) and
	// instead relies on the frozen origin price/fulfillment.
	legacySourceReplay
)

// validateLegacyCreateIntent binds the intent to the locked ticket/order and the
// canonical cutover. The nine immutable fields must equal the ticket identity and
// the original order line exactly; nothing is inferred from mutable goods.
//
// On the FIRST normalization (legacySourceFirst) the original order snapshot must
// also match: amount/idem/line/display/created window. On replay
// (legacySourceReplay) the mutable amount/display are NOT compared — the frozen
// origin already pins them.
func validateLegacyCreateIntent(mode legacySourceMode, intent legacyCreateIntent, ticket *legacyTicketRow, order *managedOrderRow, item *orderItemRow, cutover *legacyCutoverRow) error {
	corrupt := func(format string, a ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrQuoteCorrupt}, a...)...)
	}
	if intent.Voucher != ticket.VoucherNo || intent.ActivityID != ticket.ActivityID || intent.TenantID != ticket.TenantID {
		return corrupt("legacy create intent identity")
	}
	if intent.GoodsID != cutover.GoodsID || intent.GoodsID != orderItemGoods(item) {
		return corrupt("legacy create intent goods")
	}
	if intent.PriceCent < 1 || intent.PriceCent > seckillMaxCent || intent.PriceCent != cutover.OriginalPriceCent {
		return corrupt("legacy create intent price")
	}
	if intent.FaceCent < 0 || intent.FaceCent > seckillMaxCent || intent.BonusCent < 0 || intent.BonusCent > seckillMaxCent {
		return corrupt("legacy create intent fulfillment")
	}
	if intent.ItemType != typeGeneral && intent.ItemType != typeCredit {
		return corrupt("legacy create intent item type")
	}
	if intent.ItemType == typeCredit && (intent.FaceCent > seckillMaxCent-intent.BonusCent || (intent.FaceCent == 0 && intent.BonusCent == 0)) {
		return corrupt("legacy create intent credit total")
	}
	if intent.CreatedMs <= 0 || intent.CreatedMs > mallsale.MaxEpochMS {
		return corrupt("legacy create intent created")
	}
	// The immutable order line must match the frozen intent exactly.
	if item.LineNo != 1 || item.Qty != 1 || item.Type != intent.ItemType || item.GoodsID != intent.GoodsID ||
		item.FaceValueCent != intent.FaceCent || item.BonusCent != intent.BonusCent || item.RefPlanID != 0 {
		return corrupt("legacy order line/intent mismatch")
	}
	if mode == legacySourceReplay {
		return nil
	}
	// FIRST normalization: the original order snapshot must be exactly what the
	// intent froze, so a tampered amount/idem/line/display/created is a visible
	// zero-write block, never silently "repaired" by the normalization write.
	if order.OrderNo != ticket.VoucherNo || order.Kind != orderKindSeckill || order.TenantID != ticket.TenantID {
		return corrupt("legacy order identity")
	}
	if order.IdemKey != "seckill:"+ticket.VoucherNo {
		return corrupt("legacy order idem key")
	}
	if order.AmountCent != intent.PriceCent {
		return corrupt("legacy order amount")
	}
	if item.OrderID != order.ID || item.OrderNo != ticket.VoucherNo {
		return corrupt("legacy order line identity")
	}
	if item.PriceSnapshotCent != intent.PriceCent {
		return corrupt("legacy order display price")
	}
	if intent.CreatedMs != ticket.CreatedAt.UnixMilli() {
		return corrupt("legacy intent created vs ticket")
	}
	// The original order.CreatedAt may be LATER than the ticket acceptance (a legacy
	// queue delay) but never earlier; it is preserved as acceptedAt unchanged.
	if order.CreatedAt.IsZero() || order.CreatedAt.UnixMilli() < ticket.CreatedAt.UnixMilli() {
		return corrupt("legacy order created before ticket")
	}
	// The accepted ticket instant lies inside the original legacy window [start, D]
	// (legacy inclusive at D).
	accepted := ticket.CreatedAt.UnixMilli()
	if accepted < cutover.StartAtMs || accepted > cutover.EffectiveDeadlineMs {
		return corrupt("legacy ticket acceptance outside frozen window")
	}
	return nil
}

func orderItemGoods(item *orderItemRow) uint64 {
	if item == nil {
		return 0
	}
	return item.GoodsID
}

// validateCanonicalLegacyActivity binds the locked legacy activity to the cutover:
// policy0, status3 (ended/frozen), legacy_independent source, no managed
// allocation, and the cutover's frozen goods/window/price. A partial or corrupt
// freeze row is a visible ErrQuoteCorrupt, never an accepted source.
func validateCanonicalLegacyActivity(act *mallsale.Activity, cutover *legacyCutoverRow) error {
	corrupt := func(format string, a ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrQuoteCorrupt}, a...)...)
	}
	if act == nil || cutover == nil {
		return corrupt("activity/cutover missing")
	}
	if act.ID != cutover.ActivityID || act.GoodsID != cutover.GoodsID {
		return corrupt("activity identity")
	}
	if act.PolicyVersion != 0 || act.PromotionState != 0 {
		return corrupt("activity policy")
	}
	if act.Status != 3 {
		return corrupt("activity not ended/frozen")
	}
	if act.AllocationID != 0 || (act.AllocationSource != "" && act.AllocationSource != "legacy_independent") {
		return corrupt("activity allocation source")
	}
	if act.StartAt.UnixMilli() != cutover.StartAtMs || act.EndAt.UnixMilli() != cutover.EndAtMs || act.PriceCent != cutover.OriginalPriceCent {
		return corrupt("activity frozen window/price")
	}
	return nil
}

// validateOriginAgainstLegacySource re-validates a policy3 origin against the
// canonical cutover, the original legacy ticket, the original create intent and
// the immutable order line. It is the policy3 analogue of
// validateOriginAgainstPrepare: mutable goods/activity drift is irrelevant.
func validateOriginAgainstLegacySource(tx *gorm.DB, origin *quoteOriginRow, cutover *legacyCutoverRow) error {
	corrupt := func(format string, a ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrQuoteCorrupt}, a...)...)
	}
	if cutover == nil {
		return corrupt("normalized origin without cutover")
	}
	if err := validateCutoverShape(cutover); err != nil {
		return err
	}
	if cutover.ID != origin.PromotionVersion || cutover.ActivityID != origin.ActivityID || cutover.GoodsID != origin.GoodsID {
		return corrupt("cutover/origin identity")
	}
	var ticket legacyTicketRow
	if err := tx.WithContext(tx.Statement.Context).Where("voucher_no=?", origin.OrderNo).Take(&ticket).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return corrupt("normalized origin ticket missing")
		}
		return err
	}
	if ticket.ActivityID != origin.ActivityID || ticket.TenantID != origin.TenantID {
		return corrupt("normalized origin ticket identity")
	}
	var intentRow struct {
		Payload []byte
	}
	if err := tx.WithContext(tx.Statement.Context).Table("seckill_outbox").Select("payload").
		Where("voucher_no=? AND kind=1", origin.OrderNo).Take(&intentRow).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return corrupt("normalized origin create intent missing")
		}
		return err
	}
	intent, err := loadLegacyCreateIntent(intentRow.Payload)
	if err != nil {
		return err
	}
	var order managedOrderRow
	if err := tx.WithContext(tx.Statement.Context).Where("order_no=?", origin.OrderNo).Take(&order).Error; err != nil {
		return corrupt("normalized origin order missing")
	}
	var items []orderItemRow
	if err := tx.WithContext(tx.Statement.Context).Where("order_id=?", order.ID).Find(&items).Error; err != nil {
		return err
	}
	if len(items) != 1 {
		return corrupt("normalized origin order line count")
	}
	if err := validateLegacyCreateIntent(legacySourceReplay, intent, &ticket, &order, &items[0], cutover); err != nil {
		return err
	}
	if origin.AcceptedAtMS != order.CreatedAt.UnixMilli() {
		return corrupt("normalized origin accepted instant")
	}
	if origin.StartAtMS != cutover.StartAtMs || origin.EndAtMS != cutover.EndAtMs ||
		origin.OrdinaryPriceCent != cutover.OrdinaryPriceCent || origin.SeckillPriceCent != cutover.OriginalPriceCent {
		return corrupt("normalized origin/cutover mismatch")
	}
	if origin.TenantID != ticket.TenantID || origin.GoodsID != cutover.GoodsID {
		return corrupt("normalized origin identity")
	}
	return nil
}

// NormalizeLegacySeckillOrder is the internal authority entry. It requires the
// explicit managed-quote switches, then in one bounded transaction locks
// goods→activity→cutover→order→origin/quote/payment/deadline and either:
//   - skips an already terminal order (paid/fulfilled/refunded/closed) with no
//     origin/quote/deadline/payment write, or
//   - returns the committed aggregate of an already normalized (origin3) order,
//     or
//   - appends the policy3 origin + quote version 1 and adjudicates the current
//     phase from the frozen D / D+30min.
func (s *Store) NormalizeLegacySeckillOrder(ctx context.Context, orderNo string, cutoverID uint64) (*Order, error) {
	// The full source readiness is mandatory BEFORE any mutation: the managed quote
	// core, the durable refund core, and the complete quote/refund/cutover layouts.
	// A not-ready deployment returns the typed retryable MALL_50003 (never a plain
	// internal error) with zero writes.
	if err := s.normalizeReadiness(ctx); err != nil {
		return nil, err
	}
	if !validSeckillVoucher(orderNo) || cutoverID == 0 || cutoverID > seckillMaxExactID {
		return nil, mallerr.E(mallerr.CodeInvalidParam, false, "归一化订单号/cutover 非法")
	}
	// Policy3 is M-only: an S voucher is managed and never a legacy origin.
	if !requireLegacySeckillVoucher(orderNo) {
		return nil, mallerr.E(mallerr.CodeInvalidParam, false, "归一化只接受旧 M 凭证: %s", orderNo)
	}
	callCtx, cancel := context.WithTimeout(ctx, taskAction)
	defer cancel()
	var out *Order
	err := s.db.WithContext(callCtx).Transaction(func(tx *gorm.DB) error {
		ord, err := s.normalizeLegacyOnceTx(callCtx, tx, orderNo, cutoverID)
		if err != nil {
			return err
		}
		out = ord
		return nil
	})
	if err == nil {
		return out, nil
	}
	if !normalizeLegacyDuplicate(err) {
		return nil, err
	}
	// A concurrent normalization won the unique origin/quote key. The failed
	// transaction is rolled back before this committed-winner read, so REPEATABLE
	// READ cannot hide the winner. The reread validates the immutable origin and
	// current quote exactly like a replay.
	return s.rereadNormalizedOrder(callCtx, orderNo, cutoverID)
}

// normalizeReadiness requires the managed quote core, the durable refund core and
// the complete quote/refund/cutover layouts before the normalizer may mutate
// anything. A missing switch/schema returns the typed retryable MALL_50003 so the
// caller retries instead of treating it as an internal failure. It never enables a
// flag or adapter.
func (s *Store) normalizeReadiness(ctx context.Context) error {
	if !s.managedReady() || !s.providerRefundReady() {
		return ErrLegacyNotReady
	}
	check, cancel := context.WithTimeout(ctx, taskAction)
	defer cancel()
	if err := s.ValidateQuoteSchema(check); err != nil {
		return ErrLegacyNotReady
	}
	if err := s.ValidateProviderRefundSchema(check); err != nil {
		return ErrLegacyNotReady
	}
	present, err := s.cutoverTablePresent(check)
	if err != nil {
		return err
	}
	if !present {
		return ErrLegacyNotReady
	}
	// The canonical cutover LAYOUT (not merely table presence) must be complete, or a
	// partial schema would only fail later at `SELECT *`. A malformed layout is the
	// typed retryable not-ready with zero writes.
	if err := s.ValidateLegacyCutoverLayout(ctx); err != nil {
		if errors.Is(err, ErrLegacyNotReady) {
			return err
		}
		// A SQL/context error while probing is surfaced as the same typed retryable
		// not-ready (never a raw 500), preserving the cause in the chain.
		return fmt.Errorf("%w: %w", ErrLegacyNotReady, err)
	}
	return nil
}

// rereadNormalizedOrder reads back one already-normalized order in a fresh
// bounded transaction and validates its immutable origin/current quote.
func (s *Store) rereadNormalizedOrder(ctx context.Context, orderNo string, cutoverID uint64) (*Order, error) {
	var out *Order
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var order managedOrderRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", orderNo).Take(&order).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在: %s", orderNo)
			}
			return err
		}
		var origin quoteOriginRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", orderNo).Take(&origin).Error; err != nil {
			return fmt.Errorf("%w: normalized origin %s", ErrQuoteNoOrigin, orderNo)
		}
		if origin.PolicyVersion != mallsale.PolicyNormalizedLegacy || origin.PromotionVersion != cutoverID {
			return fmt.Errorf("%w: normalized origin is not this cutover", ErrQuoteCorrupt)
		}
		cutover, err := s.lockLegacyCutoverByID(tx, cutoverID)
		if err != nil {
			return err
		}
		ord, err := s.readNormalizedAggregateTx(ctx, tx, &order, &origin, cutover)
		if err != nil {
			return err
		}
		out = ord
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// normalizeLegacyOnceTx performs one normalization attempt inside the caller tx.
// A duplicate origin/quote key from a concurrent winner is classified by the
// caller (NormalizeLegacySeckillOrder) into an idempotent reread.
func (s *Store) normalizeLegacyOnceTx(ctx context.Context, tx *gorm.DB, orderNo string, cutoverID uint64) (*Order, error) {
	// Lock-free identity reads only to establish the goods/activity lock order.
	var pre managedOrderRow
	if err := tx.WithContext(ctx).Where("order_no=?", orderNo).Take(&pre).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在: %s", orderNo)
		}
		return nil, err
	}
	if pre.Kind != orderKindSeckill {
		return nil, mallerr.E(mallerr.CodeOrderStateInvalid, false, "非秒杀订单不支持归一化: %s", orderNo)
	}
	// The canonical cutover id names the activity. Read it without a lock ONLY to
	// learn goods/activity for the lock order; it is re-read under lock below.
	preCutover, err := s.legacyCutoverByIDUnlocked(ctx, tx, cutoverID)
	if err != nil {
		return nil, err
	}
	// Lock goods → activity.
	if _, err := mallsale.LockGoodsLean(tx, []uint64{preCutover.GoodsID}); err != nil {
		return nil, err
	}
	var act mallsale.Activity
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", preCutover.ActivityID).Take(&act).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w: activity %d missing", ErrQuoteCorrupt, preCutover.ActivityID)
		}
		return nil, err
	}
	// Lock the canonical cutover AFTER activity and BEFORE order.
	cutover, err := s.lockLegacyCutoverByID(tx, cutoverID)
	if err != nil {
		return nil, err
	}
	if err := validateCutoverShape(cutover); err != nil {
		return nil, err
	}
	if cutover.ID != preCutover.ID || cutover.ActivityID != preCutover.ActivityID || cutover.GoodsID != preCutover.GoodsID {
		return nil, fmt.Errorf("%w: cutover changed under lock", ErrQuoteCorrupt)
	}
	// The canonical legacy activity must still be the frozen policy0/status3 row
	// whose goods matches the cutover; a partial/corrupt freeze row is rejected.
	if err := validateCanonicalLegacyActivity(&act, cutover); err != nil {
		return nil, err
	}
	// Lock the order row.
	var order managedOrderRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", orderNo).Take(&order).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在: %s", orderNo)
		}
		return nil, err
	}
	if order.Kind != orderKindSeckill || order.OrderNo != orderNo {
		return nil, fmt.Errorf("%w: order identity", ErrQuoteCorrupt)
	}
	// Existing origin: policy3 is an idempotent replay, policy2/foreign is rejected.
	var existing quoteOriginRow
	originErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", orderNo).Take(&existing).Error
	hasOrigin := originErr == nil
	if originErr != nil && !errors.Is(originErr, gorm.ErrRecordNotFound) {
		return nil, originErr
	}
	if hasOrigin {
		if existing.PolicyVersion != mallsale.PolicyNormalizedLegacy || existing.PromotionVersion != cutover.ID ||
			existing.ActivityID != cutover.ActivityID {
			return nil, fmt.Errorf("%w: existing origin is not this cutover", ErrQuoteCorrupt)
		}
		// Already normalized: validate the immutable origin + current quote and
		// return the committed aggregate. No current-mutable-amount comparison.
		return s.readNormalizedAggregateTx(ctx, tx, &order, &existing, cutover)
	}
	// Terminal orders are skipped unchanged: no origin, no quote, no deadlines and
	// no payment writes. Legacy status and ticket are left exactly as committed.
	if order.Status != orderStatusCreated {
		items, ierr := s.loadOrderItemsTx(tx, []uint64{order.ID})
		if ierr != nil {
			return nil, ierr
		}
		return assembleOrder(rowOrderPtr(&order), items), nil
	}
	// The legacy ticket + original create intent + immutable order line are the
	// source authority. Read them under the held locks.
	var ticket legacyTicketRow
	if err := tx.WithContext(ctx).Where("voucher_no=?", orderNo).Take(&ticket).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w: legacy ticket %s missing", ErrQuoteCorrupt, orderNo)
		}
		return nil, err
	}
	if ticket.ActivityID != cutover.ActivityID || ticket.TenantID != order.TenantID {
		return nil, fmt.Errorf("%w: ticket/order identity", ErrQuoteCorrupt)
	}
	var items []orderItemRow
	if err := tx.WithContext(ctx).Where("order_id=?", order.ID).Find(&items).Error; err != nil {
		return nil, err
	}
	if len(items) != 1 {
		return nil, fmt.Errorf("%w: legacy order line count", ErrQuoteCorrupt)
	}
	var intentRow struct {
		Payload []byte
	}
	if err := tx.WithContext(ctx).Table("seckill_outbox").Select("payload").
		Where("voucher_no=? AND kind=1", orderNo).Take(&intentRow).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w: legacy create intent %s missing", ErrQuoteCorrupt, orderNo)
		}
		return nil, err
	}
	intent, err := loadLegacyCreateIntent(intentRow.Payload)
	if err != nil {
		return nil, err
	}
	if err := validateLegacyCreateIntent(legacySourceFirst, intent, &ticket, &order, &items[0], cutover); err != nil {
		return nil, err
	}
	// Build the immutable policy3 origin from the FROZEN source, never from now.
	acceptedAt := order.CreatedAt.UnixMilli()
	if acceptedAt <= 0 || acceptedAt > mallsale.MaxEpochMS {
		return nil, fmt.Errorf("%w: legacy order created instant", ErrQuoteCorrupt)
	}
	origin := quoteOriginRow{
		OrderNo: orderNo, EventID: "legacy.normalized:" + orderNo, TenantID: order.TenantID,
		ActivityID: cutover.ActivityID, AllocationID: 0, GoodsID: cutover.GoodsID,
		PromotionVersion: cutover.ID, PolicyVersion: mallsale.PolicyNormalizedLegacy,
		AcceptedAtMS: acceptedAt, StartAtMS: cutover.StartAtMs, EndAtMS: cutover.EndAtMs,
		OrdinaryPriceCent: cutover.OrdinaryPriceCent, SeckillPriceCent: cutover.OriginalPriceCent,
		FaceValueCent: intent.FaceCent, BonusCent: intent.BonusCent, ItemType: intent.ItemType,
		CreatedAtMS: s.clock().Truncate(time.Millisecond).UnixMilli(),
	}
	if err := validateOriginShape(&origin); err != nil {
		return nil, err
	}
	// Adjudicate the first quote from the current instant against the frozen D.
	now := s.clock().Truncate(time.Millisecond)
	if !validQuoteInstant(now) {
		return nil, mallerr.E(mallerr.CodeInvalidParam, false, "服务器归一化时钟非法")
	}
	D := cutover.EffectiveDeadlineMs
	finalDeadlineMS := D + quotePaymentWindow.Milliseconds()
	phase, amount := quotePhasePromotion, origin.SeckillPriceCent
	if now.UnixMilli() >= D {
		phase, amount = quotePhaseOrdinary, origin.OrdinaryPriceCent
	}
	closeNow := now.UnixMilli() >= finalDeadlineMS
	quote := quoteRow{OrderNo: orderNo, QuoteVersion: 1, PricePhase: phase, AmountCent: amount,
		DiscountDeadlineMS: D, PaymentDeadlineMS: finalDeadlineMS, RepricedAtMS: now.UnixMilli(), CreatedAtMS: now.UnixMilli()}
	if err := tx.Create(&origin).Error; err != nil {
		return nil, err // duplicate-key classification belongs to the caller
	}
	if err := tx.Create(&quote).Error; err != nil {
		return nil, fmt.Errorf("mall-order: insert normalized quote: %w", err)
	}
	// Move the order onto the quote: amount, current version, display price and
	// (at/after D+30min) the closed(timeout) terminal state, all under the held
	// order lock. Legacy stock is never touched here.
	updates := map[string]any{"current_quote_version": uint64(1), "amount_cent": amount}
	if closeNow {
		updates["status"] = orderStatusClosed
		updates["closed_reason"] = closedReasonTimeout
		updates["closed_at"] = now
	}
	res := tx.Model(&managedOrderRow{}).Where("id=? AND status=?", order.ID, orderStatusCreated).Updates(updates)
	if res.Error != nil {
		return nil, fmt.Errorf("mall-order: normalize legacy order: %w", res.Error)
	}
	if res.RowsAffected != 1 {
		return nil, ErrTaskConflict
	}
	if err := tx.Exec("UPDATE mall_order_items SET price_snapshot_cent = ? WHERE order_id = ? AND line_no = 1", amount, order.ID).Error; err != nil {
		return nil, fmt.Errorf("mall-order: update normalized display price: %w", err)
	}
	// Invalidate every in-flight/failed payment of the legacy order so an old
	// amount can never be paid against the new quote.
	if err := s.invalidatePaymentsTx(tx, orderNo); err != nil {
		return nil, err
	}
	if closeNow {
		if err := s.emitOrderClosedTx(ctx, tx, orderNo, 1, now); err != nil {
			return nil, err
		}
	} else if err := s.scheduleQuoteDeadlinesTx(ctx, tx, orderNo, quote, now); err != nil {
		return nil, err
	}
	order.AmountCent = amount
	order.CurrentQuoteVersion = 1
	if closeNow {
		order.Status = orderStatusClosed
		order.ClosedReason = closedReasonTimeout
		order.ClosedAt = &now
	}
	order.UpdatedAt = now
	ord := assembleOrder(rowOrderPtr(&order), itemRowsToFull(items, nil))
	q := quote.quote()
	ord.Quote = &q
	return ord, nil
}

// readNormalizedAggregateTx validates an already-normalized order's immutable
// origin + current quote and returns the aggregate. It performs no write.
func (s *Store) readNormalizedAggregateTx(ctx context.Context, tx *gorm.DB, order *managedOrderRow, origin *quoteOriginRow, cutover *legacyCutoverRow) (*Order, error) {
	if order.CurrentQuoteVersion == 0 {
		return nil, fmt.Errorf("%w: normalized order without current quote", ErrQuoteCorrupt)
	}
	var current quoteRow
	if err := tx.Where("order_no=? AND quote_version=?", order.OrderNo, order.CurrentQuoteVersion).Take(&current).Error; err != nil {
		return nil, fmt.Errorf("%w: normalized current quote %s v%d", ErrQuoteCorrupt, order.OrderNo, order.CurrentQuoteVersion)
	}
	q, err := s.validateManagedQuoteIntegrity(tx, order, origin, cutover, &current)
	if err != nil {
		return nil, err
	}
	items, err := s.loadOrderItemsTx(tx, []uint64{order.ID})
	if err != nil {
		return nil, err
	}
	ord := assembleOrder(rowOrderPtr(order), items)
	ord.Quote = &q
	return ord, nil
}

// legacyCutoverByIDUnlocked reads the cutover row by id without a lock. It is
// used only to learn goods/activity for the lock order; the row is re-read under
// lock before any decision.
func (s *Store) legacyCutoverByIDUnlocked(ctx context.Context, tx *gorm.DB, cutoverID uint64) (*legacyCutoverRow, error) {
	present, err := s.cutoverTablePresent(ctx)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, fmt.Errorf("%w: cutover table absent", ErrQuoteCorrupt)
	}
	var row legacyCutoverRow
	if err := tx.WithContext(ctx).Where("id=?", cutoverID).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, mallerr.E(mallerr.CodeInvalidParam, false, "cutover 记录不存在: %d", cutoverID)
		}
		return nil, err
	}
	return &row, nil
}

// normalizeLegacyDuplicate classifies a duplicate-key error from one
// normalization attempt. It reports whether the caller should reread the
// committed winner (a concurrent normalization) rather than treat it as failure.
func normalizeLegacyDuplicate(err error) bool {
	var me *mysqldrv.MySQLError
	return errors.As(err, &me) && me.Number == mysqlErrDupEntry
}

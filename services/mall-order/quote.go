package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallsale"
	mysqldrv "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// paymentStatusInvalidated is the explicit "superseded by a newer quote" state.
// It is deliberately distinct from refunded: no money moved, the trade is simply
// no longer payable. Legacy rows never take this value.
const paymentStatusInvalidated int8 = 5

const (
	quoteTaskDeadline       = "promotion_quote_deadline"
	quoteTaskPaymentTimeout = "promotion_payment_timeout"
)

// Quote is the current quotation view of a managed order. Phase is one of
// quotePhasePromotion / quotePhaseOrdinary. Times are UTC instants.
type Quote struct {
	Version          uint64
	Phase            string
	AmountCent       int64
	DiscountDeadline time.Time
	PaymentDeadline  time.Time
}

// QuoteTransition reports the effect of one refresh. Repriced means the payable
// amount/phase changed; a deadline-only version bump keeps it false.
type QuoteTransition struct {
	Repriced bool
	Closed   bool
}

// quoteRow is one append-only mall_order_quotes row.
type quoteRow struct {
	ID                 uint64
	OrderNo            string `gorm:"column:order_no"`
	QuoteVersion       uint64 `gorm:"column:quote_version"`
	PricePhase         string `gorm:"column:price_phase"`
	AmountCent         int64  `gorm:"column:amount_cent"`
	DiscountDeadlineMS int64  `gorm:"column:discount_deadline_ms"`
	PaymentDeadlineMS  int64  `gorm:"column:payment_deadline_ms"`
	RepricedAtMS       int64  `gorm:"column:repriced_at_ms"`
	CreatedAtMS        int64  `gorm:"column:created_at_ms"`
}

func (quoteRow) TableName() string { return "mall_order_quotes" }

func (r quoteRow) quote() Quote {
	return Quote{Version: r.QuoteVersion, Phase: r.PricePhase, AmountCent: r.AmountCent,
		DiscountDeadline: time.UnixMilli(r.DiscountDeadlineMS), PaymentDeadline: time.UnixMilli(r.PaymentDeadlineMS)}
}

// managedOrderRow reads the additive current_quote_version column without adding
// it to the legacy orderRow (which would break INSERTs on old schemas). Fields
// are declared explicitly: embedding a model with its own TableName method would
// make GORM treat it as a single composite column.
type managedOrderRow struct {
	ID                  uint64     `gorm:"column:id"`
	OrderNo             string     `gorm:"column:order_no"`
	TenantID            uint64     `gorm:"column:tenant_id"`
	Status              int8       `gorm:"column:status"`
	AmountCent          int64      `gorm:"column:amount_cent"`
	IdemKey             string     `gorm:"column:idem_key"`
	Kind                int8       `gorm:"column:kind"`
	ClosedReason        int8       `gorm:"column:closed_reason"`
	PaidAt              *time.Time `gorm:"column:paid_at"`
	FulfilledAt         *time.Time `gorm:"column:fulfilled_at"`
	ClosedAt            *time.Time `gorm:"column:closed_at"`
	CreatedAt           time.Time  `gorm:"column:created_at"`
	UpdatedAt           time.Time  `gorm:"column:updated_at"`
	CurrentQuoteVersion uint64     `gorm:"column:current_quote_version"`
	// managedMarker is derived (never a SQL column): true when the row has a
	// positive current version or an immutable origin exists. A managed marker
	// must never be downgraded to legacy, even with a zero version.
	managedMarker bool `gorm:"-"`
}

func (managedOrderRow) TableName() string { return "mall_orders" }

func (r managedOrderRow) order() orderRow {
	return orderRow{ID: r.ID, OrderNo: r.OrderNo, TenantID: r.TenantID, Status: r.Status, AmountCent: r.AmountCent,
		IdemKey: r.IdemKey, Kind: r.Kind, ClosedReason: r.ClosedReason, PaidAt: r.PaidAt, FulfilledAt: r.FulfilledAt,
		ClosedAt: r.ClosedAt, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

func (s *Store) managedReady() bool { return s.managedQuotes && s.rocketMQTasks }

// CreateManagedSeckillOrder is the trusted managed acceptance entry. It is not
// reachable from public RPC/consumers in Task6a. It validates the frozen
// promotion.prepare intent (not mutable goods), writes order/item/origin/quote/
// current version/deadlines/outbox atomically, and never touches stock.
func (s *Store) CreateManagedSeckillOrder(ctx context.Context, snapshot ManagedSeckillSnapshot) (*Order, error) {
	if !s.managedReady() {
		return nil, ErrQuoteNotReady
	}
	if err := validateManagedSnapshot(snapshot); err != nil {
		return nil, err
	}
	now := s.clock().Truncate(time.Millisecond)
	if !validQuoteInstant(now) {
		return nil, mallerr.E(mallerr.CodeInvalidParam, false, "服务器受理时钟非法")
	}
	ord, err := s.createManagedOnce(ctx, snapshot, now)
	if err == nil {
		return ord, nil
	}
	var me *mysqldrv.MySQLError
	if !errors.As(err, &me) || me.Number != mysqlErrDupEntry {
		return nil, err
	}
	// The failed transaction is rolled back before this committed-winner read,
	// so REPEATABLE READ cannot hide a concurrently committed acceptance.
	return s.matchManagedReplay(ctx, snapshot)
}

func (s *Store) createManagedOnce(ctx context.Context, m ManagedSeckillSnapshot, now time.Time) (*Order, error) {
	var out *Order
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// A pre-existing order is a replay; the locked core below is never used
		// for a fresh insert race (the duplicate-key path handles that).
		var existing managedOrderRow
		err := tx.Where("order_no=?", m.Voucher).Take(&existing).Error
		if err == nil {
			out, err = s.matchManagedReplayTx(tx, &existing, m)
			return err
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("mall-order: load managed order: %w", err)
		}
		// Lock order: goods → activity, exactly as the refresh core. Allocation is
		// an anchor read only; this method never increments reserved/sold.
		if _, err := mallsale.LockGoodsLean(tx, []uint64{m.GoodsID}); err != nil {
			return err
		}
		var act mallsale.Activity
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", m.ActivityID).Take(&act).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("%w: activity %d missing", ErrQuoteCorrupt, m.ActivityID)
			}
			return err
		}
		prepare, err := loadPrepareSnapshot(tx, m.ActivityID, m.PromotionVersion)
		if err != nil {
			return err
		}
		var allocation allocationAnchor
		if err := tx.Where("id=?", m.AllocationID).Take(&allocation).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("%w: allocation %d missing", ErrQuoteCorrupt, m.AllocationID)
			}
			return err
		}
		D, err := validateManagedActivityForCreate(&act, &allocation, prepare, m, now)
		if err != nil {
			return err
		}
		phase, amount := quotePhasePromotion, m.SeckillPriceCent
		if now.UnixMilli() >= D {
			phase, amount = quotePhaseOrdinary, m.OrdinaryPriceCent
		}
		finalDeadline := time.UnixMilli(D + quotePaymentWindow.Milliseconds())
		closeNow := now.UnixMilli() >= finalDeadline.UnixMilli()

		row := managedOrderRow{
			OrderNo: m.Voucher, TenantID: m.TenantID, Status: orderStatusCreated, AmountCent: amount,
			IdemKey: "seckill:" + m.Voucher, Kind: orderKindSeckill, CreatedAt: now, UpdatedAt: now,
			CurrentQuoteVersion: 1,
		}
		if closeNow {
			row.Status = orderStatusClosed
			row.ClosedReason = closedReasonTimeout
			row.ClosedAt = &now
		}
		if err := tx.Create(&row).Error; err != nil {
			return err // duplicate-key classification belongs to the caller
		}
		item := orderItemRow{OrderID: row.ID, OrderNo: m.Voucher, LineNo: 1, Type: m.ItemType, GoodsID: m.GoodsID,
			Qty: 1, PriceSnapshotCent: amount, FaceValueCent: m.FaceValueCent, BonusCent: m.BonusCent, RefPlanID: 0, CreatedAt: now}
		if err := tx.Create(&item).Error; err != nil {
			return fmt.Errorf("mall-order: insert managed item: %w", err)
		}
		origin := quoteOriginRow{OrderNo: m.Voucher, EventID: m.EventID, TenantID: m.TenantID, ActivityID: m.ActivityID,
			AllocationID: m.AllocationID, GoodsID: m.GoodsID, PromotionVersion: m.PromotionVersion, PolicyVersion: m.PolicyVersion,
			AcceptedAtMS: m.AcceptedAtMS, StartAtMS: m.StartAtMS, EndAtMS: m.EndAtMS, OrdinaryPriceCent: m.OrdinaryPriceCent,
			SeckillPriceCent: m.SeckillPriceCent, FaceValueCent: m.FaceValueCent, BonusCent: m.BonusCent, ItemType: m.ItemType,
			CreatedAtMS: now.UnixMilli()}
		if err := tx.Create(&origin).Error; err != nil {
			return err // uk_event_id conflict surfaces as duplicate key
		}
		quote := quoteRow{OrderNo: m.Voucher, QuoteVersion: 1, PricePhase: phase, AmountCent: amount,
			DiscountDeadlineMS: D, PaymentDeadlineMS: finalDeadline.UnixMilli(), RepricedAtMS: now.UnixMilli(), CreatedAtMS: now.UnixMilli()}
		if err := tx.Create(&quote).Error; err != nil {
			return fmt.Errorf("mall-order: insert initial quote: %w", err)
		}
		if !closeNow {
			if err := s.scheduleQuoteDeadlinesTx(ctx, tx, m.Voucher, quote, now); err != nil {
				return err
			}
		} else if err := s.emitOrderClosedTx(ctx, tx, m.Voucher, 1, now); err != nil {
			return err
		}
		ord := assembleOrder(rowOrderPtr(&row), itemRowsToFull([]orderItemRow{item}, nil))
		q := quote.quote()
		ord.Quote = &q
		out = ord
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// matchManagedReplay validates a duplicate acceptance against the immutable
// origin and fixed ownership/kind/idempotency/fulfillment identity. Mutable
// amounts/display prices are never part of replay equality.
func (s *Store) matchManagedReplay(ctx context.Context, m ManagedSeckillSnapshot) (*Order, error) {
	var row managedOrderRow
	if err := s.db.WithContext(ctx).Where("order_no=?", m.Voucher).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, seckillSnapshotConflict()
		}
		return nil, fmt.Errorf("mall-order: reread managed winner: %w", err)
	}
	return s.matchManagedReplayTx(s.db.WithContext(ctx), &row, m)
}

func (s *Store) matchManagedReplayTx(db *gorm.DB, row *managedOrderRow, m ManagedSeckillSnapshot) (*Order, error) {
	if row.Kind != orderKindSeckill || row.OrderNo != m.Voucher || row.TenantID != m.TenantID || row.IdemKey != "seckill:"+m.Voucher {
		return nil, seckillSnapshotConflict()
	}
	var origin quoteOriginRow
	if err := db.Where("order_no=?", m.Voucher).Take(&origin).Error; err != nil {
		return nil, fmt.Errorf("%w: replay origin", ErrQuoteNoOrigin)
	}
	if !origin.matchesSnapshot(m) {
		return nil, seckillSnapshotConflict()
	}
	var items []orderItemRow
	if err := db.Where("order_id=?", row.ID).Find(&items).Error; err != nil {
		return nil, fmt.Errorf("mall-order: read managed replay item: %w", err)
	}
	if len(items) != 1 {
		return nil, seckillSnapshotConflict()
	}
	i := items[0]
	if i.OrderID != row.ID || i.OrderNo != m.Voucher || i.LineNo != 1 || i.Type != m.ItemType || i.GoodsID != m.GoodsID ||
		i.Qty != 1 || i.FaceValueCent != m.FaceValueCent || i.BonusCent != m.BonusCent || i.RefPlanID != 0 {
		return nil, seckillSnapshotConflict()
	}
	if row.CurrentQuoteVersion == 0 {
		return nil, fmt.Errorf("%w: managed order without current quote", ErrQuoteCorrupt)
	}
	var q quoteRow
	if err := db.Where("order_no=? AND quote_version=?", m.Voucher, row.CurrentQuoteVersion).Take(&q).Error; err != nil {
		return nil, fmt.Errorf("%w: current quote %s v%d", ErrQuoteCorrupt, m.Voucher, row.CurrentQuoteVersion)
	}
	ord := assembleOrder(rowOrderPtr(row), itemRowsToFull(items, nil))
	quote := q.quote()
	ord.Quote = &quote
	return ord, nil
}

// RefreshQuoteTx is the caller-owned SQL transaction quotation core. It locates
// the immutable origin without locks, then locks goods → activity → order →
// origin re-read → quote → payments and adjudicates against the locked SQL D.
// Callers must not hold an order lock before invoking it.
func (s *Store) RefreshQuoteTx(ctx context.Context, tx *gorm.DB, orderNo string, now time.Time) (Quote, QuoteTransition, error) {
	return s.refreshQuoteTx(ctx, tx, orderNo, func() time.Time { return now }, nil)
}

// lockedQuoteClock samples the adjudication instant. Production payment/callback
// paths pass s.clock, which is read only AFTER the goods/activity locks are held,
// so a lock wait across D cannot settle on the pre-wait instant. Deterministic
// fake-clock tests still pass a fixed closure.
type lockedQuoteClock func() time.Time

func (s *Store) refreshQuoteTx(ctx context.Context, tx *gorm.DB, orderNo string, clock lockedQuoteClock, wakeVersion *uint64) (Quote, QuoteTransition, error) {
	var zero Quote
	if !s.managedReady() {
		return zero, QuoteTransition{}, ErrQuoteNotReady
	}
	if tx == nil {
		return zero, QuoteTransition{}, errors.New("mall-order: quote refresh requires a transaction")
	}
	if !taskASCII(orderNo, 21) {
		return zero, QuoteTransition{}, mallerr.E(mallerr.CodeInvalidParam, false, "订单号非法")
	}
	if clock == nil || !validQuoteInstant(clock()) {
		return zero, QuoteTransition{}, mallerr.E(mallerr.CodeInvalidParam, false, "报价裁决时钟非法")
	}
	row, origin, act, cutover, now, err := s.lockManagedQuotePrefixTx(ctx, tx, orderNo, clock, wakeVersion)
	if err != nil {
		return zero, QuoteTransition{}, err
	}
	// 5) Lock the current quote row.
	var current quoteRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("order_no=? AND quote_version=?", orderNo, row.CurrentQuoteVersion).Take(&current).Error; err != nil {
		return zero, QuoteTransition{}, fmt.Errorf("%w: current quote %s v%d", ErrQuoteCorrupt, orderNo, row.CurrentQuoteVersion)
	}
	curQuote := current.quote()
	// Strict positive-amount / row-quote / deadline / fulfillment-identity
	// integrity. It is checked before any adjudication (and before the terminal
	// early return) so corrupt history is rejected, never "repaired" by a refresh.
	if _, err := s.validateManagedQuoteIntegrity(tx, row, origin, cutover, &current); err != nil {
		return zero, QuoteTransition{}, err
	}
	// 6) Terminal orders keep their accepted quotation exactly as committed. They
	// are checked against immutable origin/current quote only, never against
	// mutable activity/goods state (a later state4 must not rewrite a deal).
	if row.Status != orderStatusCreated {
		return curQuote, QuoteTransition{}, nil
	}
	D, err := managedDeadline(act, origin, cutover)
	if err != nil {
		return zero, QuoteTransition{}, err
	}
	finalDeadlineMS := D + quotePaymentWindow.Milliseconds()
	targetPhase, targetAmount := quotePhasePromotion, origin.SeckillPriceCent
	if now.UnixMilli() >= D {
		targetPhase, targetAmount = quotePhaseOrdinary, origin.OrdinaryPriceCent
	}
	// A backward clock must never resurrect the promotion price on a quote that
	// was already adjudicated as ordinary.
	if curQuote.Phase == quotePhaseOrdinary && targetPhase == quotePhasePromotion {
		return zero, QuoteTransition{}, ErrQuoteClockBackward
	}
	// Never move a deadline later; a stale/duplicate wake cannot extend payment.
	if finalDeadlineMS > current.PaymentDeadlineMS || D > current.DiscountDeadlineMS {
		return curQuote, QuoteTransition{}, nil
	}
	phaseOrAmountChanged := targetPhase != curQuote.Phase || targetAmount != curQuote.AmountCent
	deadlineChanged := D != current.DiscountDeadlineMS || finalDeadlineMS != current.PaymentDeadlineMS
	closing := now.UnixMilli() >= finalDeadlineMS

	transition := QuoteTransition{}
	quote := curQuote
	if phaseOrAmountChanged || deadlineChanged {
		if current.QuoteVersion == ^uint64(0) {
			return zero, QuoteTransition{}, errors.New("mall-order: quote version overflow")
		}
		next := current.QuoteVersion + 1
		updated := quoteRow{OrderNo: orderNo, QuoteVersion: next, PricePhase: targetPhase, AmountCent: targetAmount,
			DiscountDeadlineMS: D, PaymentDeadlineMS: finalDeadlineMS, RepricedAtMS: now.UnixMilli(), CreatedAtMS: now.UnixMilli()}
		if err := tx.Create(&updated).Error; err != nil {
			return zero, QuoteTransition{}, fmt.Errorf("mall-order: append quote: %w", err)
		}
		res := tx.Exec("UPDATE mall_orders SET current_quote_version = ?, amount_cent = ? WHERE id = ? AND current_quote_version = ?",
			next, targetAmount, row.ID, current.QuoteVersion)
		if res.Error != nil {
			return zero, QuoteTransition{}, fmt.Errorf("mall-order: advance current quote: %w", res.Error)
		}
		if res.RowsAffected != 1 {
			return zero, QuoteTransition{}, ErrTaskConflict
		}
		if phaseOrAmountChanged {
			if err := tx.Exec("UPDATE mall_order_items SET price_snapshot_cent = ? WHERE order_id = ? AND line_no = 1", targetAmount, row.ID).Error; err != nil {
				return zero, QuoteTransition{}, fmt.Errorf("mall-order: update display price: %w", err)
			}
			transition.Repriced = true
		}
		// Any appended version invalidates every older in-flight/failed payment:
		// a trade must never be reused across quote versions, including a
		// deadline-only version bump.
		if err := s.invalidatePaymentsTx(tx, orderNo); err != nil {
			return zero, QuoteTransition{}, err
		}
		quote = updated.quote()
		if !closing {
			if err := s.scheduleQuoteDeadlinesTx(ctx, tx, orderNo, updated, now); err != nil {
				return zero, QuoteTransition{}, err
			}
		}
	}
	if closing {
		res := tx.Exec("UPDATE mall_orders SET status = ?, closed_reason = ?, closed_at = ? WHERE id = ? AND status = ?",
			orderStatusClosed, closedReasonTimeout, now, row.ID, orderStatusCreated)
		if res.Error != nil {
			return zero, QuoteTransition{}, fmt.Errorf("mall-order: close expired managed order: %w", res.Error)
		}
		if res.RowsAffected != 1 {
			return zero, QuoteTransition{}, ErrTaskConflict
		}
		if err := s.emitOrderClosedTx(ctx, tx, orderNo, quote.Version, now); err != nil {
			return zero, QuoteTransition{}, err
		}
		transition.Closed = true
	}
	return quote, transition, nil
}

func validQuotePhase(p string) bool { return p == quotePhasePromotion || p == quotePhaseOrdinary }

// lockManagedQuotePrefixTx is the shared goods→origin-activity→[cutover]→order→
// origin lock prefix for every managed adjudication (refresh, deadline execution,
// requeue, refund). It locates the origin without locks only to establish lock
// order, samples the business clock strictly after the goods/activity (and
// policy3 cutover) locks, rejects a future wake version and re-reads the immutable
// origin under lock. The current quote row and any business decision stay with the
// caller. Policy3 inserts the canonical cutover lock AFTER activity and BEFORE
// order, then revalidates that the unlocked pre-read was not stale.
func (s *Store) lockManagedQuotePrefixTx(ctx context.Context, tx *gorm.DB, orderNo string, clock lockedQuoteClock, wakeVersion *uint64) (*managedOrderRow, *quoteOriginRow, *mallsale.Activity, *legacyCutoverRow, time.Time, error) {
	// 1) Lock-free origin location only to establish the lock order.
	var pre quoteOriginRow
	if err := tx.WithContext(ctx).Where("order_no=?", orderNo).Take(&pre).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, nil, nil, time.Time{}, fmt.Errorf("%w: %s", ErrQuoteNoOrigin, orderNo)
		}
		return nil, nil, nil, nil, time.Time{}, err
	}
	// 2) Lock goods, then the origin activity (not the goods' current pointer).
	if _, err := mallsale.LockGoodsLean(tx, []uint64{pre.GoodsID}); err != nil {
		return nil, nil, nil, nil, time.Time{}, err
	}
	var act mallsale.Activity
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", pre.ActivityID).Take(&act).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, nil, nil, time.Time{}, fmt.Errorf("%w: activity %d missing", ErrQuoteCorrupt, pre.ActivityID)
		}
		return nil, nil, nil, nil, time.Time{}, err
	}
	// Policy3 additionally locks its canonical cutover after activity and before
	// order. The cutover id came from the unlocked origin pre-read; it is
	// revalidated against the locked origin below, so a stale pre-read cannot
	// route a different cutover into the adjudication.
	var cutover *legacyCutoverRow
	switch pre.PolicyVersion {
	case mallsale.PolicyNormalizedLegacy:
		if pre.PromotionVersion == 0 || pre.PromotionVersion > seckillMaxExactID {
			return nil, nil, nil, nil, time.Time{}, fmt.Errorf("%w: normalized origin cutover id", ErrQuoteCorrupt)
		}
		locked, err := s.lockLegacyCutoverByID(tx, pre.PromotionVersion)
		if err != nil {
			return nil, nil, nil, nil, time.Time{}, err
		}
		cutover = locked
	case mallsale.PolicyManaged:
	default:
		return nil, nil, nil, nil, time.Time{}, fmt.Errorf("%w: origin policy/version", ErrQuoteCorrupt)
	}
	// The business clock is sampled only now: goods/activity/cutover are locked, so
	// any wait across D is already reflected. A zero/invalid instant is rejected
	// here (after the locks) before any adjudication write.
	now := clock()
	if !validQuoteInstant(now) {
		return nil, nil, nil, nil, time.Time{}, mallerr.E(mallerr.CodeInvalidParam, false, "报价裁决时钟非法")
	}
	// 3) Lock the order row.
	var row managedOrderRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", orderNo).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, nil, nil, time.Time{}, fmt.Errorf("%w: order %s missing", ErrQuoteNoOrigin, orderNo)
		}
		return nil, nil, nil, nil, time.Time{}, err
	}
	// A future version wake must not commit any refresh.
	if wakeVersion != nil && *wakeVersion > row.CurrentQuoteVersion {
		return nil, nil, nil, nil, time.Time{}, ErrQuoteFutureVersion
	}
	// 4) Re-read the immutable origin under lock and confirm it is unchanged.
	var origin quoteOriginRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", orderNo).Take(&origin).Error; err != nil {
		return nil, nil, nil, nil, time.Time{}, fmt.Errorf("%w: %s", ErrQuoteNoOrigin, orderNo)
	}
	if origin != pre || row.Kind != orderKindSeckill || row.OrderNo != origin.OrderNo || row.TenantID != origin.TenantID {
		return nil, nil, nil, nil, time.Time{}, fmt.Errorf("%w: origin/order identity", ErrQuoteCorrupt)
	}
	if row.CurrentQuoteVersion == 0 {
		return nil, nil, nil, nil, time.Time{}, fmt.Errorf("%w: managed order without current quote", ErrQuoteCorrupt)
	}
	// The locked origin's policy/cutover must match what was locked above.
	if cutover != nil && (origin.PolicyVersion != mallsale.PolicyNormalizedLegacy || origin.PromotionVersion != cutover.ID) {
		return nil, nil, nil, nil, time.Time{}, fmt.Errorf("%w: origin/cutover identity", ErrQuoteCorrupt)
	}
	if cutover == nil && origin.PolicyVersion != mallsale.PolicyManaged {
		return nil, nil, nil, nil, time.Time{}, fmt.Errorf("%w: origin policy/version", ErrQuoteCorrupt)
	}
	return &row, &origin, &act, cutover, now, nil
}

// validateManagedQuoteIntegrity is the strict positive-quote guard applied to
// every managed read/refresh before payment can be trusted. The current quote
// must be positive, phase-consistent with its amount (promotion => seckill price,
// ordinary => ordinary price), equal to the order amount, have an exact
// D..D+30min deadline pair, bounded creation/reprice instants, and the single
// order line must still match the immutable origin identity/fulfillment and the
// current amount. Anything else is corruption: it is rejected with zero writes
// instead of being repaired by a refresh.
func (s *Store) validateManagedQuoteIntegrity(tx *gorm.DB, row *managedOrderRow, origin *quoteOriginRow, cutover *legacyCutoverRow, current *quoteRow) (Quote, error) {
	corrupt := func(format string, a ...any) (Quote, error) {
		return Quote{}, fmt.Errorf("%w: "+format, append([]any{ErrQuoteCorrupt}, a...)...)
	}
	if err := validateOriginShape(origin); err != nil {
		return Quote{}, err
	}
	if err := validateOriginAgainstPrepare(tx, origin, cutover); err != nil {
		return Quote{}, err
	}
	q := current.quote()
	if q.Version != row.CurrentQuoteVersion || q.Version != current.QuoteVersion {
		return corrupt("quote version mismatch")
	}
	if !validQuotePhase(q.Phase) || q.AmountCent <= 0 || q.AmountCent > seckillMaxCent {
		return corrupt("quote phase/amount")
	}
	switch q.Phase {
	case quotePhasePromotion:
		if q.AmountCent != origin.SeckillPriceCent {
			return corrupt("promotion amount")
		}
	case quotePhaseOrdinary:
		if q.AmountCent != origin.OrdinaryPriceCent {
			return corrupt("ordinary amount")
		}
	}
	if q.AmountCent != row.AmountCent {
		return corrupt("order amount")
	}
	// Policy2 keeps its permissive "discount deadline never after the origin end"
	// bound (a refresh may legitimately move D earlier via stop). Policy3's D is
	// the frozen canonical cutover deadline: the stored pair must equal it EXACTLY,
	// never a silently-earlier date.
	D := origin.EndAtMS
	if origin.PolicyVersion == mallsale.PolicyNormalizedLegacy {
		if cutover == nil || cutover.ID != origin.PromotionVersion {
			return corrupt("normalized origin cutover")
		}
		D = cutover.EffectiveDeadlineMs
		if current.DiscountDeadlineMS != D {
			return corrupt("normalized discount deadline")
		}
	} else if current.DiscountDeadlineMS <= 0 || current.DiscountDeadlineMS > D {
		return corrupt("discount deadline")
	}
	if current.PaymentDeadlineMS != current.DiscountDeadlineMS+quotePaymentWindow.Milliseconds() ||
		current.PaymentDeadlineMS > mallsale.MaxEpochMS {
		return corrupt("payment deadline")
	}
	for _, at := range []int64{current.CreatedAtMS, current.RepricedAtMS} {
		if at <= 0 || at > mallsale.MaxEpochMS {
			return corrupt("quote instants")
		}
	}
	var items []orderItemRow
	if err := tx.Where("order_id=?", row.ID).Find(&items).Error; err != nil {
		return Quote{}, err
	}
	if len(items) != 1 {
		return corrupt("order line count")
	}
	i := items[0]
	if i.OrderID != row.ID || i.OrderNo != origin.OrderNo || i.LineNo != 1 || i.Type != origin.ItemType ||
		i.GoodsID != origin.GoodsID || i.Qty != 1 || i.FaceValueCent != origin.FaceValueCent ||
		i.BonusCent != origin.BonusCent || i.RefPlanID != 0 {
		return corrupt("order line identity")
	}
	if i.PriceSnapshotCent != q.AmountCent {
		return corrupt("order line display price")
	}
	return q, nil
}

// invalidatePaymentsTx moves only non-terminal in-flight/failed payment rows of
// the superseded quote to invalidated. Paid/refunded rows are never rewritten.
func (s *Store) invalidatePaymentsTx(tx *gorm.DB, orderNo string) error {
	var rows []struct {
		ID     uint64
		Status int8
	}
	if err := tx.Raw("SELECT id,status FROM payment_records WHERE order_no = ? AND status IN (?,?) FOR UPDATE",
		orderNo, paymentStatusCreated, paymentStatusFailed).Scan(&rows).Error; err != nil {
		return fmt.Errorf("mall-order: lock stale payments: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	res := tx.Exec("UPDATE payment_records SET status = ? WHERE order_no = ? AND status IN (?,?)",
		paymentStatusInvalidated, orderNo, paymentStatusCreated, paymentStatusFailed)
	if res.Error != nil {
		return fmt.Errorf("mall-order: invalidate stale payments: %w", res.Error)
	}
	return nil
}

// ApplyOrderDeadline adjudicates one deadline wake in its own bounded
// transaction. The wake version is only a hint: the current SQL deadline decides
// price/close, and a future version is rejected before any refresh commits.
func (s *Store) ApplyOrderDeadline(ctx context.Context, orderNo string, version uint64, now time.Time) error {
	if !s.managedReady() {
		return ErrQuoteNotReady
	}
	if !taskASCII(orderNo, 21) || version == 0 {
		return mallerr.E(mallerr.CodeInvalidParam, false, "截止裁决订单号/版本非法")
	}
	callCtx, cancel := context.WithTimeout(ctx, taskAction)
	defer cancel()
	return s.db.WithContext(callCtx).Transaction(func(tx *gorm.DB) error {
		_, _, err := s.refreshQuoteTx(callCtx, tx, orderNo, func() time.Time { return now }, &version)
		return err
	})
}

// rowOrderPtr adapts the managed projection to the legacy aggregate assembler.
func rowOrderPtr(r *managedOrderRow) *orderRow {
	o := r.order()
	return &o
}

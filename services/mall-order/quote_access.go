package main

// quote_access.go: managed read/payment access seam for Task 6b1.
//
// Every managed read or payment path first locates the order/tenant without
// locks, then locks goods -> activity -> order -> origin/quote through the same
// 6a core so a stale activity pointer can never be adjudicated. A managed marker
// (current_quote_version>0 or an existing origin) is never processed by the
// legacy paths while the feature switch is off; it fails closed instead of
// silently falling back to legacy payment/timeout semantics.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallpage"
)

// quoteCapability is the read-only startup schema capability probe: it
// distinguishes an old schema (no additive columns) from a complete quote
// layout, and rejects anything partial before any managed path can run.
func (s *Store) quoteCapability(ctx context.Context) (managed bool, err error) {
	var cols int64
	if err := s.db.WithContext(ctx).Raw(
		"SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='mall_orders' AND column_name='current_quote_version'").
		Scan(&cols).Error; err != nil {
		return false, err
	}
	var tables int64
	if err := s.db.WithContext(ctx).Raw(
		"SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name IN ('mall_order_origins','mall_order_quotes')").
		Scan(&tables).Error; err != nil {
		return false, err
	}
	switch {
	case cols == 0 && tables == 0:
		return false, nil
	case cols == 1 && tables == 2:
		return true, nil
	default:
		return false, errors.New("mall-order: partial quote schema layout")
	}
}

// quoteLayoutComplete reports whether the additive quote columns/tables exist,
// caching a read-only detection. An old schema returns false so legacy paths
// never query a missing column; a partial layout fails closed.
func (s *Store) quoteLayoutComplete(ctx context.Context) (bool, error) {
	s.quoteMu.Lock()
	defer s.quoteMu.Unlock()
	if s.quoteLayout != 0 {
		return s.quoteLayout == 2, nil
	}
	complete, err := s.quoteCapability(ctx)
	if err != nil {
		return false, err
	}
	if complete {
		s.quoteLayout = 2
	} else {
		s.quoteLayout = 1
	}
	return complete, nil
}

// loadManagedProbe reads the managed marker columns only when the schema has
// them. found=false means either an old schema (never queried) or no row.
func (s *Store) loadManagedProbe(ctx context.Context, where string, args ...any) (*managedOrderRow, bool, error) {
	complete, err := s.quoteLayoutComplete(ctx)
	if err != nil {
		return nil, false, err
	}
	if !complete {
		return nil, false, nil
	}
	var row managedOrderRow
	err = s.db.WithContext(ctx).Select("id,order_no,tenant_id,kind,current_quote_version").Where(where, args...).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("mall-order: load managed marker: %w", err)
	}
	row.managedMarker = row.CurrentQuoteVersion > 0
	if !row.managedMarker && row.Kind == orderKindSeckill {
		// A kind3 order with an immutable origin is managed even if its current
		// version was damaged to 0: it must not be handed to legacy semantics.
		var origins int64
		if err := s.db.WithContext(ctx).Table("mall_order_origins").Where("order_no=?", row.OrderNo).Count(&origins).Error; err != nil {
			return nil, false, fmt.Errorf("mall-order: probe managed origin: %w", err)
		}
		row.managedMarker = origins > 0
	}
	return &row, true, nil
}

// managedOwnedLocate is the lock-free tenant/ownership pre-check. Unknown or
// foreign orders are MALL_30001 before any refresh write.
func (s *Store) managedOwnedLocate(ctx context.Context, tenantID uint64, orderNo string) (*managedOrderRow, error) {
	if !validSeckillVoucher(orderNo) {
		return nil, mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在: %s", orderNo)
	}
	var row managedOrderRow
	err := s.db.WithContext(ctx).Where("order_no=? AND tenant_id=?", orderNo, tenantID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在: %s", orderNo)
	}
	if err != nil {
		return nil, fmt.Errorf("mall-order: locate managed order %s: %w", orderNo, err)
	}
	return &row, nil
}

// refreshManagedOrderTx re-adjudicates one managed order inside a bounded
// caller-owned transaction and returns the committed aggregate. The business
// clock is sampled after the goods/activity locks are taken (via the core's
// locked seam) so a lock wait across D cannot settle on the pre-wait instant.
func (s *Store) refreshManagedOrderTx(ctx context.Context, tx *gorm.DB, orderNo string) (*Order, error) {
	if _, _, err := s.refreshQuoteTx(ctx, tx, orderNo, s.clock, nil); err != nil {
		return nil, err
	}
	var row managedOrderRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", orderNo).Take(&row).Error; err != nil {
		return nil, fmt.Errorf("%w: order %s", ErrQuoteNoOrigin, orderNo)
	}
	var current quoteRow
	if err := tx.Where("order_no=? AND quote_version=?", orderNo, row.CurrentQuoteVersion).Take(&current).Error; err != nil {
		return nil, fmt.Errorf("%w: current quote %s", ErrQuoteCorrupt, orderNo)
	}
	items, err := s.loadOrderItemsTx(tx, []uint64{row.ID})
	if err != nil {
		return nil, err
	}
	ord := assembleOrder(rowOrderPtr(&row), items)
	q := current.quote()
	ord.Quote = &q
	return ord, nil
}

// loadOrderItemsTx is the transactional variant of loadOrderItems (same joins
// and ordering) so reads observe the just-committed refresh in one snapshot.
func (s *Store) loadOrderItemsTx(tx *gorm.DB, orderIDs []uint64) ([]orderItemFull, error) {
	if len(orderIDs) == 0 {
		return nil, nil
	}
	var rows []orderItemFull
	err := tx.Table("mall_order_items").
		Select("mall_order_items.*, goods.name AS goods_name, goods.type AS goods_type").
		Joins("LEFT JOIN goods ON goods.id = mall_order_items.goods_id").
		Where("mall_order_items.order_id IN ?", orderIDs).
		Order("order_id ASC, line_no ASC").
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("mall-order: load order items: %w", err)
	}
	return rows, nil
}

// getOrderManaged is the managed GetOrder path: ownership pre-check, then one
// 5s transaction that refreshes and assembles the fresh aggregate. The order
// lock is taken by the core (after goods/activity); no order lock precedes it.
func (s *Store) getOrderManaged(ctx context.Context, tenantID uint64, orderNo string) (*Order, error) {
	if _, err := s.managedOwnedLocate(ctx, tenantID, orderNo); err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, taskAction)
	defer cancel()
	var out *Order
	err := s.db.WithContext(callCtx).Transaction(func(tx *gorm.DB) error {
		ord, err := s.refreshManagedOrderTx(callCtx, tx, orderNo)
		if err != nil {
			return err
		}
		if ord.TenantID != tenantID {
			return mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在: %s", orderNo)
		}
		out = ord
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// listOrdersManaged keeps the original (created_at,id) anchors for candidate
// selection and cursor generation, then refreshes each managed candidate in its
// own short transaction. One page is never locked in a single transaction.
func (s *Store) listOrdersManaged(ctx context.Context, tenantID uint64, page PageReq, q *gorm.DB) (*OrderPage, error) {
	size := clampPageSize(page.PageSize)
	var rows []managedOrderRow
	if err := q.Order("created_at DESC, id DESC").Limit(size + 1).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("mall-order: list managed orders: %w", err)
	}
	hasMore := len(rows) > size
	if hasMore {
		rows = rows[:size]
	}
	next := ""
	if hasMore {
		last := rows[len(rows)-1]
		next = mallpage.EncodeCursor(last.CreatedAt, last.ID)
	}
	orders := make([]*Order, 0, len(rows))
	for i := range rows {
		var ord *Order
		var err error
		// Same marker predicate as the page-level probe: positive version OR a
		// surviving origin for a kind3 row. A marker with a damaged version is
		// refused by the single-order path (ErrQuoteCorrupt/NoOrigin/NotReady),
		// never returned as a legacy quote=null row.
		if rows[i].CurrentQuoteVersion > 0 || s.originMarkerExists(ctx, &rows[i]) {
			ord, err = s.getOrderManaged(ctx, tenantID, rows[i].OrderNo)
		} else {
			items, ierr := s.loadOrderItems(ctx, []uint64{rows[i].ID})
			if ierr != nil {
				return nil, ierr
			}
			ord = assembleOrder(rowOrderPtr(&rows[i]), items)
			err = nil
		}
		if err != nil {
			return nil, err
		}
		orders = append(orders, ord)
	}
	return &OrderPage{Orders: orders, NextCursor: next, HasMore: hasMore}, nil
}

// originMarkerExists is the bounded per-candidate origin check used by the list
// path: a kind3 row with a surviving origin is a managed marker even when its
// current version was damaged to 0. It issues a single indexed EXISTS per
// candidate and never loads all origins.
func (s *Store) originMarkerExists(ctx context.Context, row *managedOrderRow) bool {
	if row.Kind != orderKindSeckill {
		return false
	}
	var exists int
	if err := s.db.WithContext(ctx).Raw(
		"SELECT EXISTS(SELECT 1 FROM mall_order_origins WHERE order_no=?)", row.OrderNo).Scan(&exists).Error; err != nil {
		// A probe error surfaces through getOrderManaged's own failure; treat it
		// as a marker so the row is never silently downgraded to legacy.
		return true
	}
	return exists == 1
}

// managedPaymentRow writes payment_records with the explicit quote_version
// column; the legacy paymentRecordRow is never extended (old-schema INSERTs stay
// valid in legacy mode).
type managedPaymentRow struct {
	ID                uint64    `gorm:"column:id"`
	OrderNo           string    `gorm:"column:order_no"`
	Provider          string    `gorm:"column:provider"`
	ProviderTradeNo   string    `gorm:"column:provider_trade_no"`
	Status            int8      `gorm:"column:status"`
	AmountCent        int64     `gorm:"column:amount_cent"`
	QuoteVersion      uint64    `gorm:"column:quote_version"`
	CallbackPayload   *string   `gorm:"column:callback_payload"`
	SignatureVerified int8      `gorm:"column:signature_verified"`
	CreatedAt         time.Time `gorm:"column:created_at"`
	UpdatedAt         time.Time `gorm:"column:updated_at"`
}

func (managedPaymentRow) TableName() string { return "payment_records" }

// managedOwnedOrderTx locks the managed order row, re-checks tenant and that the
// row still carries the managed marker, then refreshes the quote under the same
// goods/activity lock order. It returns the committed current quote. Callers must
// not hold an order lock before this (the core locks goods -> activity first).
func (s *Store) managedOwnedOrderTx(ctx context.Context, tx *gorm.DB, tenantID uint64, orderNo string) (*managedOrderRow, Quote, error) {
	if _, err := s.managedOwnedLocate(ctx, tenantID, orderNo); err != nil {
		return nil, Quote{}, err
	}
	q, _, err := s.refreshQuoteTx(ctx, tx, orderNo, s.clock, nil)
	if err != nil {
		return nil, Quote{}, err
	}
	var row managedOrderRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=? AND tenant_id=?", orderNo, tenantID).Take(&row).Error; err != nil {
		return nil, Quote{}, mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在: %s", orderNo)
	}
	if row.Kind != orderKindSeckill || row.CurrentQuoteVersion == 0 {
		return nil, Quote{}, fmt.Errorf("%w: managed marker", ErrQuoteCorrupt)
	}
	row.managedMarker = true
	return &row, q, nil
}

// BeginPaymentAtQuote is the managed in-flight payment entry. It refreshes the
// quote under the locked core, commits that refresh, and only then allocates or
// reuses a trade for an exactly confirmed version+amount. A stale confirmation
// returns a typed QuoteChangedError (current quote) after the refresh commits,
// with no trade allocated/reused and no provider call.
func (s *Store) BeginPaymentAtQuote(ctx context.Context, tenantID uint64, orderNo, provider string, confirmedAmount int64, expectedVersion uint64) (tradeNo string, reused bool, currentQuote *Quote, err error) {
	if orderNo == "" || provider == "" {
		return "", false, nil, mallerr.E(mallerr.CodeInvalidParam, false, "建支付单缺 order_no/provider")
	}
	if confirmedAmount <= 0 || confirmedAmount > seckillMaxCent {
		return "", false, nil, mallerr.E(mallerr.CodeInvalidParam, false, "建支付单金额非法: %d", confirmedAmount)
	}
	// Pre-migration layout: there is no managed marker to consult, so route
	// straight to the original legacy BeginPaymentTx, which performs its own
	// tenant/not-found/amount/provider checks. This must not be conflated with
	// "row missing" (which is a 404 below). The seckill voucher format gate is
	// deliberately not applied here: legacy order numbers (including a 000000
	// random suffix) are valid ordinary orders.
	complete, lerr := s.quoteLayoutComplete(ctx)
	if lerr != nil {
		return "", false, nil, lerr
	}
	if !complete {
		tradeNo, reused, err = s.BeginPaymentTx(ctx, tenantID, orderNo, provider, confirmedAmount)
		return tradeNo, reused, nil, err
	}
	// Complete layout: a legacy ordinary order (no managed marker) keeps the
	// original bodyless semantics through the same entry.
	probe, found, perr := s.loadManagedProbe(ctx, "order_no=? AND tenant_id=?", orderNo, tenantID)
	if perr != nil {
		return "", false, nil, perr
	}
	if !found {
		return "", false, nil, mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在: %s", orderNo)
	}
	if !probe.managedMarker && probe.CurrentQuoteVersion == 0 {
		tradeNo, reused, err = s.BeginPaymentTx(ctx, tenantID, orderNo, provider, confirmedAmount)
		return tradeNo, reused, nil, err
	}
	// A managed order must still carry the seckill voucher format (its order_no
	// is a seckill voucher); this gate is only for the managed branch.
	if !validSeckillVoucher(orderNo) {
		return "", false, nil, mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在: %s", orderNo)
	}
	if !s.managedReady() {
		return "", false, nil, ErrQuoteNotReady
	}
	var outQuote Quote
	var mismatch *Quote
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row, q, rerr := s.managedOwnedOrderTx(ctx, tx, tenantID, orderNo)
		if rerr != nil {
			return rerr
		}
		outQuote = q
		if row.Status != orderStatusCreated {
			return mallerr.E(mallerr.CodeOrderStateInvalid, false,
				"订单状态不允许支付: %s（当前 %s）", orderNo, statusName(row.Status))
		}
		// Stale or missing confirmation: the refresh above must COMMIT (never be
		// rolled back by the typed error), so record the mismatch and let this
		// transaction commit with no trade allocated; the typed error is returned
		// after commit.
		if expectedVersion == 0 || expectedVersion != q.Version || confirmedAmount != q.AmountCent {
			qc := q
			mismatch = &qc
			return nil
		}
		var inflight managedPaymentRow
		lerr := tx.Where("order_no=? AND status=?", orderNo, paymentStatusCreated).
			Order("id DESC").First(&inflight).Error
		switch {
		case lerr == nil:
			// Reuse only the same provider at the current version/amount; a foreign
			// provider in flight is a conflict, never a silent takeover.
			if inflight.Provider != provider || inflight.QuoteVersion != q.Version || inflight.AmountCent != q.AmountCent {
				return mallerr.E(mallerr.CodeQuoteChanged, true,
					"订单存在其他渠道/版本的在途支付单: %s", orderNo)
			}
			tradeNo, reused = inflight.ProviderTradeNo, true
			return nil
		case errors.Is(lerr, gorm.ErrRecordNotFound):
		default:
			return fmt.Errorf("mall-order: load in-flight payment %s: %w", orderNo, lerr)
		}
		tradeNo = genTradeNo()
		rec := managedPaymentRow{OrderNo: orderNo, Provider: provider, ProviderTradeNo: tradeNo,
			Status: paymentStatusCreated, AmountCent: confirmedAmount, QuoteVersion: q.Version}
		if cerr := tx.Create(&rec).Error; cerr != nil {
			return fmt.Errorf("mall-order: insert managed payment %s: %w", orderNo, cerr)
		}
		return nil
	})
	if err != nil {
		var me *mallerr.Error
		if errors.As(err, &me) && me.Code == mallerr.CodeQuoteChanged {
			return "", false, &outQuote, newQuoteChanged(outQuote)
		}
		return "", false, nil, err
	}
	if mismatch != nil {
		return "", false, mismatch, newQuoteChanged(*mismatch)
	}
	return tradeNo, reused, &outQuote, nil
}

// markPaidManaged is the managed callback adjudication. It refreshes the quote
// under the locked core, then pays only a known trade whose provider/version/
// amount match the current quote while the order is still created before the
// current payment deadline. Anything else commits the refresh and returns a
// retryable ErrProviderRefundRequired (no paid, no fulfillment, no fake refund).
func (s *Store) markPaidManaged(ctx context.Context, cb Callback) error {
	if !validSeckillVoucher(cb.OrderNo) || cb.Provider == "" {
		return mallerr.E(mallerr.CodeInvalidParam, false, "回调缺 order_no/provider")
	}
	payloadJSON, jerr := json.Marshal(cb)
	if jerr != nil {
		payloadJSON = []byte("{}")
	}
	// refuse is set when the callback cannot be safely settled. It is returned
	// AFTER the transaction commits so the necessary quote refresh is never
	// rolled back (a rollback would also undo the invalidated old trades).
	var refuse bool
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Tenant ownership is checked under the same transaction as the trade
		// adjudication; the legacy trusted internal entry keeps TenantID==0.
		locate := tx.WithContext(ctx).Where("order_no=?", cb.OrderNo)
		if cb.TenantID != 0 {
			locate = locate.Where("tenant_id=?", cb.TenantID)
		}
		var pre managedOrderRow
		if err := locate.Take(&pre).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在: %s", cb.OrderNo)
			}
			return fmt.Errorf("mall-order: locate callback order %s: %w", cb.OrderNo, err)
		}
		if pre.CurrentQuoteVersion == 0 {
			return ErrQuoteNoOrigin
		}
		q, _, rerr := s.refreshQuoteTx(ctx, tx, cb.OrderNo, s.clock, nil)
		if rerr != nil {
			return rerr
		}
		var row managedOrderRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", cb.OrderNo).Take(&row).Error; err != nil {
			return fmt.Errorf("%w: order %s", ErrQuoteNoOrigin, cb.OrderNo)
		}
		if cb.TenantID != 0 && row.TenantID != cb.TenantID {
			return mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在: %s", cb.OrderNo)
		}
		var rec managedPaymentRow
		known := tx.Where("order_no=? AND provider=? AND provider_trade_no=?", cb.OrderNo, cb.Provider, cb.TradeNo).Take(&rec).Error
		if errors.Is(known, gorm.ErrRecordNotFound) {
			refuse = true
			return nil
		}
		if known != nil {
			return fmt.Errorf("mall-order: load managed payment %s: %w", cb.OrderNo, known)
		}
		// Same-terminal replay is a no-op regardless of paid flag.
		if rec.Status == paymentStatusPaid || rec.Status == paymentStatusRefunded {
			return nil
		}
		// Contradictory failure callbacks never downgrade/upgrade a managed trade.
		if !cb.Paid {
			if rec.Status == paymentStatusCreated {
				return tx.Model(&managedPaymentRow{}).Where("id=?", rec.ID).Updates(map[string]any{
					"status": paymentStatusFailed, "callback_payload": string(payloadJSON), "signature_verified": sigFlag(cb.SignatureVerified),
				}).Error
			}
			return nil
		}
		// A successful callback must match the authoritative SQL trade: same
		// version/amount as the current quote, created order, before the deadline.
		valid := rec.Status == paymentStatusCreated || rec.Status == paymentStatusFailed
		valid = valid && rec.QuoteVersion == q.Version && rec.AmountCent == q.AmountCent && cb.AmountCent == q.AmountCent
		valid = valid && row.Status == orderStatusCreated && s.clock().UnixMilli() < q.PaymentDeadline.UnixMilli()
		if !valid {
			refuse = true
			return nil
		}
		if err := tx.Model(&managedPaymentRow{}).Where("id=?", rec.ID).Updates(map[string]any{
			"status": paymentStatusPaid, "amount_cent": cb.AmountCent, "callback_payload": string(payloadJSON), "signature_verified": sigFlag(cb.SignatureVerified),
		}).Error; err != nil {
			return fmt.Errorf("mall-order: mark managed payment %s: %w", cb.OrderNo, err)
		}
		paidAt := s.clock().Truncate(time.Millisecond)
		res := tx.Exec("UPDATE mall_orders SET status=?, paid_at=? WHERE order_no=? AND status=?",
			orderStatusPaid, paidAt, cb.OrderNo, orderStatusCreated)
		if res.Error != nil {
			return fmt.Errorf("mall-order: mark managed order paid %s: %w", cb.OrderNo, res.Error)
		}
		if res.RowsAffected != 1 {
			return ErrTaskConflict
		}
		if s.rocketMQTasks {
			return s.enqueueFulfillmentTx(ctx, tx, cb.OrderNo, paidAt)
		}
		return tx.Exec("INSERT IGNORE INTO fulfillment_tasks (order_no, line_no, task_type, status, retry_count, next_run_at) "+
			"SELECT order_no, line_no, type, ?, 0, NOW(3) FROM mall_order_items WHERE order_no = ?",
			taskStatusPending, cb.OrderNo).Error
	})
	if err != nil {
		return err
	}
	if refuse {
		// The refresh/invalidations committed above; the callback is retryable
		// until Task7 owns durable channel refunds.
		return ErrProviderRefundRequired
	}
	return nil
}

// expireManaged is the managed expiry authority: only the current quote's
// D+30min deadline (or an already closed(timeout) row) authorizes expired=true.
// now==D never returns stock early.
func (s *Store) expireManaged(ctx context.Context, orderNo string) (expired bool, status, closedReason string, err error) {
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		q, _, rerr := s.refreshQuoteTx(ctx, tx, orderNo, s.clock, nil)
		if rerr != nil {
			return rerr
		}
		var row managedOrderRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", orderNo).Take(&row).Error; err != nil {
			return fmt.Errorf("%w: order %s", ErrQuoteNoOrigin, orderNo)
		}
		status, closedReason = statusName(row.Status), seckillClosedReason(rowOrderPtr(&row))
		if row.Kind != orderKindSeckill {
			return mallerr.E(mallerr.CodeOrderStateInvalid, false, "非秒杀订单不支持秒杀过期")
		}
		if s.clock().UnixMilli() < q.PaymentDeadline.UnixMilli() {
			return nil
		}
		if row.Status == orderStatusClosed && row.ClosedReason == closedReasonTimeout {
			expired = true
			return nil
		}
		if row.Status != orderStatusCreated {
			return nil
		}
		res := tx.Exec("UPDATE mall_orders SET status=?, closed_reason=?, closed_at=? WHERE order_no=? AND kind=? AND status=?",
			orderStatusClosed, closedReasonTimeout, s.clock().Truncate(time.Millisecond), orderNo, orderKindSeckill, orderStatusCreated)
		if res.Error != nil {
			return fmt.Errorf("mall-order: expire managed seckill: %w", res.Error)
		}
		if res.RowsAffected != 1 {
			return fmt.Errorf("mall-order: locked managed expiry did not update one row")
		}
		expired, status, closedReason = true, "closed", "timeout"
		return nil
	})
	if err != nil {
		expired = false
	}
	return
}

// managedRefundNotReady blocks managed refunds before Task7 owns the real
// channel-refund boundary. Ordinary/legacy refunds keep their original policy.
func (s *Store) managedRefundNotReady(ctx context.Context, orderNo string) error {
	probe, found, err := s.loadManagedProbe(ctx, "order_no=?", orderNo)
	if err != nil {
		return err
	}
	if !found || (!probe.managedMarker && probe.CurrentQuoteVersion == 0) {
		return nil // legacy path reports its own not-found semantics
	}
	return mallerr.E(mallerr.CodeUpstreamUnavailable, true,
		"managed 订单退款待渠道退款接线（Task7）: %s", orderNo)
}

// legacyOrManagedKind classifies an order for the seckill state RPC. It returns
// the managed marker when the feature is on, and fails closed when a managed
// marker exists while the switch is off.
func (s *Store) requireManagedOrLegacy(row *managedOrderRow) (bool, error) {
	if !row.managedMarker && row.CurrentQuoteVersion == 0 {
		return false, nil
	}
	if !s.managedReady() {
		return false, ErrQuoteNotReady
	}
	return true, nil
}

package main

// provider_refund_callback.go: Task7b callback authority. When the provider
// refunds feature is on, a verified success callback that cannot settle into a
// paid order is routed through the durable compensation core instead of the
// legacy fake-refund body. It owns no quotation/adjudication logic of its own:
// a managed order refreshes through the 6b1 core first, then the SAME locked
// transaction enqueues the refund intent (goods/activity→order→payment→refund).
// A contradictory receipt for an already-known provider/trade is durably
// isolated in mall_failed_messages after the first evidence is preserved.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// providerRefundOn reports whether the callback routing applies. Both switches
// must be on (the core's own readiness) — a flag-off process keeps legacy
// semantics, including the ordinary late-success fake-refund body.
func (s *Store) providerRefundOn() bool { return s.providerRefundReady() }

// markPaidWithCompensation is the feature-on entry called by MarkPaidTx after the
// tenant/probe pre-check. A managed order refreshes its quote through the 6b1
// core first; then the same transaction either settles a current valid trade or
// durably enqueues a channel refund. It never fabricates a paid row, never moves
// the order to a terminal state and never rewrites the original amount/version.
func (s *Store) markPaidWithCompensation(ctx context.Context, cb Callback, managed bool) (string, error) {
	payloadJSON, jerr := json.Marshal(cb)
	if jerr != nil {
		payloadJSON = []byte("{}")
	}
	var compensation string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if managed {
			if !validSeckillVoucher(cb.OrderNo) {
				return mallerr.E(mallerr.CodeInvalidParam, false, "回调缺 order_no/provider")
			}
			var pre managedOrderRow
			locate := tx.WithContext(ctx).Where("order_no=?", cb.OrderNo)
			if cb.TenantID != 0 {
				locate = locate.Where("tenant_id=?", cb.TenantID)
			}
			if err := locate.Take(&pre).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在: %s", cb.OrderNo)
				}
				return fmt.Errorf("mall-order: locate callback order %s: %w", cb.OrderNo, err)
			}
			if pre.CurrentQuoteVersion == 0 {
				return ErrQuoteNoOrigin
			}
			// The refresh is part of this tx; its lock prefix is goods→activity→
			// order→origin, and EnqueueProviderRefundTx re-enters the same prefix.
			if _, _, rerr := s.refreshQuoteTx(ctx, tx, cb.OrderNo, s.clock, nil); rerr != nil {
				return rerr
			}
		} else if kind, kerr := s.orderKindProbe(ctx, cb.OrderNo); kerr != nil {
			return kerr
		} else if kind == orderKindSeckill {
			// An unmanaged (legacy) kind3 order under the refund feature takes the
			// goods→activity→cutover prefix BEFORE the order lock so a freeze and this
			// callback are serialized; the migration gate is rechecked after the lock.
			if _, perr := s.lockLegacyTradePrefixTx(ctx, tx, cb.OrderNo); perr != nil {
				return perr
			}
		}
		var order managedOrderRow
		locate := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", cb.OrderNo)
		if cb.TenantID != 0 {
			locate = locate.Where("tenant_id=?", cb.TenantID)
		}
		if err := locate.Take(&order).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在: %s", cb.OrderNo)
			}
			return fmt.Errorf("mall-order: lock callback order %s: %w", cb.OrderNo, err)
		}
		// A still-created unmanaged legacy kind3 order under a pending migration is
		// blocked with the retryable MALL_50003 migration error; an already-terminal
		// order keeps its existing compensation handling below.
		if !managed && order.Kind == orderKindSeckill && order.Status == orderStatusCreated {
			if gerr := s.recheckLegacyMigrationGate(ctx, tx, cb.OrderNo); gerr != nil {
				return gerr
			}
		}
		st, serr := s.settleCallbackTx(ctx, tx, cb, &order, payloadJSON, managed)
		if serr != nil {
			return serr
		}
		compensation = st
		return nil
	})
	if err != nil {
		return "", err
	}
	// The committed status is returned to the caller (the server attaches it to
	// the callback reply only). It is never stored on the shared Store, so
	// concurrent callbacks cannot observe each other's status.
	return compensation, nil
}

// settleCallbackTx resolves the known payment anchor and either settles a current
// valid trade or enqueues a durable refund in this same transaction. The lock
// order is order → payment → refund (managed prefix already held by the refresh).
func (s *Store) settleCallbackTx(ctx context.Context, tx *gorm.DB, cb Callback, order *managedOrderRow, payloadJSON []byte, managed bool) (string, error) {
	var pay managedPaymentRow
	known := true
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("order_no=? AND provider=? AND provider_trade_no=?", cb.OrderNo, cb.Provider, cb.TradeNo).Take(&pay).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return "", fmt.Errorf("mall-order: load callback payment %s: %w", cb.OrderNo, err)
		}
		known = false
	}
	if known {
		switch pay.Status {
		case paymentStatusPaid:
			// A currently paid main trade: a verified same-amount replay is a
			// no-op. A paid callback whose charged amount contradicts the recorded
			// receipt must NEVER auto-refund the whole transaction; the first
			// receipt is preserved and the contradictory callback is durably
			// isolated (manual_review). This check runs BEFORE the no-op return so
			// it is reachable for a paid trade.
			if cb.Paid && cb.AmountCent != pay.AmountCent {
				return s.isolateContradictoryCallbackTx(tx, cb)
			}
			return "", nil
		case paymentStatusRefunded:
			// Same-terminal replay: never resurrect or re-refund a settled trade.
			return "", nil
		case paymentStatusRefundPending:
			// Already handed to durable channel compensation. A replay with the
			// identical evidence is an idempotent pending no-op; a contradictory
			// receipt is durably isolated (first evidence preserved) and surfaced
			// as manual_review, never rolled back.
			return s.matchRefundPendingCallbackTx(tx, cb)
		}
	}
	if !cb.Paid {
		// A failed callback never creates a refund or downgrades a settled row.
		if known && pay.Status == paymentStatusCreated {
			if err := tx.Model(&managedPaymentRow{}).Where("id=?", pay.ID).Updates(map[string]any{
				"status": paymentStatusFailed, "callback_payload": string(payloadJSON), "signature_verified": sigFlag(cb.SignatureVerified),
			}).Error; err != nil {
				return "", err
			}
		}
		return "", nil
	}
	// A managed trade settles only when it matches the refreshed current quote and
	// the order is still created before the payment deadline.
	if managed {
		var cur quoteRow
		if err := tx.Where("order_no=? AND quote_version=?", cb.OrderNo, order.CurrentQuoteVersion).Take(&cur).Error; err != nil {
			return "", fmt.Errorf("%w: current quote %s", ErrQuoteCorrupt, cb.OrderNo)
		}
		valid := known && (pay.Status == paymentStatusCreated || pay.Status == paymentStatusFailed)
		valid = valid && pay.QuoteVersion == cur.QuoteVersion && pay.AmountCent == cur.AmountCent && cb.AmountCent == cur.AmountCent
		valid = valid && order.Status == orderStatusCreated && s.clock().UnixMilli() < cur.PaymentDeadlineMS
		if valid {
			return "", s.settlePaidTx(ctx, tx, cb, order, &pay, payloadJSON)
		}
	} else {
		// A plain ordinary order settles a known current trade while still open.
		valid := known && order.Status == orderStatusCreated && cb.AmountCent == order.AmountCent &&
			(pay.Status == paymentStatusCreated || pay.Status == paymentStatusFailed)
		if valid {
			return "", s.settlePaidTx(ctx, tx, cb, order, &pay, payloadJSON)
		}
	}
	// Everything else is a channel-compensation case. The amount is the verified
	// charged amount (never the face+bonus or a reprice); the original payment
	// row's amount/quote_version are preserved.
	reason := reasonOrderTerminal
	switch {
	case !known:
		reason = reasonUnknownTrade
	case pay.AmountCent != cb.AmountCent:
		reason = reasonWrongAmount
	case order.Status != orderStatusCreated:
		reason = reasonOrderTerminal
	case pay.Status == paymentStatusInvalidated:
		reason = reasonOldQuote
	}
	req := ProviderRefundRequest{
		OrderNo: cb.OrderNo, TenantID: order.TenantID, Provider: cb.Provider, TradeNo: cb.TradeNo,
		AmountCent: cb.AmountCent, Reason: reason, CallbackRaw: payloadJSON,
	}
	if known {
		req.PaymentRecordID, req.QuoteVersion = pay.ID, pay.QuoteVersion
	}
	return s.enqueueCompensationTx(ctx, tx, cb, req, s.clock())
}

// settlePaidTx marks a known current trade paid and enqueues fulfillment exactly
// as the legacy body, keeping the payment row's original quote version.
func (s *Store) settlePaidTx(ctx context.Context, tx *gorm.DB, cb Callback, order *managedOrderRow, pay *managedPaymentRow, payloadJSON []byte) error {
	if err := tx.Model(&managedPaymentRow{}).Where("id=?", pay.ID).Updates(map[string]any{
		"status": paymentStatusPaid, "amount_cent": cb.AmountCent,
		"callback_payload": string(payloadJSON), "signature_verified": sigFlag(cb.SignatureVerified),
	}).Error; err != nil {
		return fmt.Errorf("mall-order: promote payment %s: %w", cb.OrderNo, err)
	}
	paidAt := s.clock().Truncate(time.Millisecond)
	res := tx.Exec("UPDATE mall_orders SET status=?, paid_at=? WHERE order_no=? AND status=?",
		orderStatusPaid, paidAt, cb.OrderNo, orderStatusCreated)
	if res.Error != nil {
		return fmt.Errorf("mall-order: mark order paid %s: %w", cb.OrderNo, res.Error)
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
}

// enqueueCompensationTx enqueues the durable refund intent in the caller tx and
// maps a first-evidence conflict to a durable isolation row (committed) rather
// than a rollback. The callback is accepted (200) after the isolation commits.
func (s *Store) enqueueCompensationTx(ctx context.Context, tx *gorm.DB, cb Callback, req ProviderRefundRequest, now time.Time) (string, error) {
	id, err := s.EnqueueProviderRefundTx(ctx, tx, req, now)
	if err == nil {
		var row providerRefundRow
		if rerr := tx.Where("id=?", id).Take(&row).Error; rerr != nil {
			return "", rerr
		}
		if row.Status == providerRefundManual {
			return "manual_review", nil
		}
		return "pending", nil
	}
	if errors.Is(err, ErrProviderRefundConflict) {
		// The first receipt is preserved; the contradictory callback is durably
		// isolated for an operator and the callback is ACKed (not rolled back).
		canonical, cerr := canonicalCallback(cb)
		if cerr != nil {
			return "", cerr
		}
		if ierr := s.isolateCallbackEvidenceTx(tx, canonical, err); ierr != nil {
			return "", ierr
		}
		return "manual_review", nil
	}
	return "", err
}

// isolateCallbackEvidenceTx writes the canonical contradictory callback into
// mall_failed_messages (source mall_payment_callbacks_v1, message_id sha256 of
// the canonical bytes) so the exact receipt is auditable. Idempotent by key.
func (s *Store) isolateCallbackEvidenceTx(tx *gorm.DB, canonical []byte, cause error) error {
	now := s.clock().UnixMilli()
	row := failedMessageRow{Source: paymentCallbackSource, MessageID: callbackEvidenceID(canonical),
		Body: append([]byte(nil), canonical...), Status: messagePending, LastError: taskError(cause), CreatedAt: now, UpdatedAt: now}
	err := tx.Create(&row).Error
	if !taskDuplicate(err) {
		return err
	}
	var old failedMessageRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("source=? AND message_id=?", row.Source, row.MessageID).Take(&old).Error; err != nil {
		return err
	}
	if string(old.Body) != string(canonical) {
		return ErrTaskConflict
	}
	return nil
}

// matchRefundPendingCallbackTx compares a callback against the already-committed
// refund intent for the same provider/trade. Identical canonical evidence is a
// pending no-op; anything else is isolated in mall_failed_messages and reported
// as manual_review. The first intent/amount/raw is never overwritten.
func (s *Store) matchRefundPendingCallbackTx(tx *gorm.DB, cb Callback) (string, error) {
	var prior providerRefundRow
	if err := tx.Where("provider=? AND provider_trade_no=?", cb.Provider, cb.TradeNo).Take(&prior).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "pending", nil
		}
		return "", err
	}
	canonical, err := canonicalCallback(cb)
	if err != nil {
		return "", err
	}
	if string(prior.CallbackRaw) == string(canonical) {
		return "pending", nil
	}
	if err := s.isolateCallbackEvidenceTx(tx, canonical, ErrProviderRefundConflict); err != nil {
		return "", err
	}
	return "manual_review", nil
}

// compensationStatusFor projects the committed refund intent for one
// provider/trade into the callback response vocabulary. It is a read-only query,
// so concurrent callbacks cannot observe each other's status. A confirmed intent
// reports "refunded"; a pending one "pending"; a manual one "manual_review"; no
// intent (normal settlement) is empty.
func (s *Store) compensationStatusFor(ctx context.Context, cb Callback) (string, error) {
	if !s.providerRefundOn() {
		return "", nil
	}
	var row providerRefundRow
	err := s.db.WithContext(ctx).Where("provider=? AND provider_trade_no=?", cb.Provider, cb.TradeNo).Take(&row).Error
	switch {
	case err == nil:
		switch row.Status {
		case providerRefundPending:
			return "pending", nil
		case providerRefundManual:
			return "manual_review", nil
		case providerRefundConfirmed:
			return "refunded", nil
		}
		return "", nil
	case !errors.Is(err, gorm.ErrRecordNotFound):
		return "", err
	}
	// No intent (e.g. a paid main trade with a contradictory callback): the
	// callback may have been durably isolated under its exact canonical SHA. Look
	// up the exact source+message id, never an arbitrary latest row.
	canonical, cerr := canonicalCallback(cb)
	if cerr != nil {
		return "", nil
	}
	var n int64
	if err := s.db.WithContext(ctx).Table("mall_failed_messages").
		Where("source=? AND message_id=?", paymentCallbackSource, callbackEvidenceID(canonical)).
		Count(&n).Error; err != nil {
		return "", err
	}
	if n > 0 {
		return "manual_review", nil
	}
	return "", nil
}

// isolateContradictoryCallbackTx durably isolates one contradictory verified
// callback and reports manual_review, without touching the payment/order/intent.
// It is the single isolation body shared by the paid-main and pending-replay paths.
func (s *Store) isolateContradictoryCallbackTx(tx *gorm.DB, cb Callback) (string, error) {
	canonical, err := canonicalCallback(cb)
	if err != nil {
		return "", err
	}
	if err := s.isolateCallbackEvidenceTx(tx, canonical, ErrProviderRefundConflict); err != nil {
		return "", err
	}
	return "manual_review", nil
}

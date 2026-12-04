package main

// provider_refund_tasks.go: Task7b recovery and operator tooling for the durable
// channel-refund intents. It reuses the refund core (RunProviderRefund) and the
// append-only audit table; it never re-derives amounts/raw or fabricates a
// provider effect. A bounded keyset cursor recovers pending/due/lease-expired
// intents at their SQL current generation so a message ACKed before the intent
// ran (or a claim crash) cannot strand funds.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// providerRefundCursorLimit clamps the independent refund recovery batch.
func providerRefundLimit(limit int) error {
	if limit < 1 || limit > 100 {
		return errors.New("mall-order: provider refund recovery limit must be 1..100")
	}
	return nil
}

// recoverProviderRefunds runs one bounded keyset pass over refund intents that
// are pending, due and unleased, invoking RunProviderRefund at the SQL current
// generation. Manual (4) and confirmed (2) rows are never selected; a failed (3)
// row is operator-only and is not auto-requeued here. The per-Store cursor
// advances even on a bad row so a low ID cannot starve higher IDs.
func (s *Store) recoverProviderRefunds(ctx context.Context, now time.Time, limit int) error {
	if !s.providerRefundOn() {
		return nil
	}
	if err := providerRefundLimit(limit); err != nil {
		return err
	}
	nowMs := now.UnixMilli()
	var rows []providerRefundRow
	err := s.scanCursorState("provider_refund_recovery", func(after uint64) (uint64, error) {
		if err := s.db.WithContext(ctx).
			Where("status=? AND next_run_at<=? AND lease_until<=? AND id>?", providerRefundPending, nowMs, nowMs, after).
			Order("id").Limit(limit).Find(&rows).Error; err != nil {
			return 0, err
		}
		if len(rows) == 0 {
			return 0, nil
		}
		return rows[len(rows)-1].ID, nil
	})
	if err != nil {
		return err
	}
	var failures []error
	for _, row := range rows {
		// The SQL current generation is the authority; a crash between claim and
		// finish leaves generation N with an expired lease, which this pass runs
		// at N so the same refund id is replayed idempotently.
		if err := s.RunProviderRefund(ctx, row.ID, row.Generation); err != nil {
			failures = append(failures, fmt.Errorf("provider refund %d: %w", row.ID, err))
		}
	}
	return errors.Join(failures...)
}

// listFailedProviderRefunds returns failed (3) and manual (4) intents with their
// original callback raw, last error and current generation. It is read-only and
// bounded by the caller's limit/after cursor.
func (s *Store) listFailedProviderRefunds(ctx context.Context, after uint64, limit int) ([]FailedTask, error) {
	if !s.rocketMQTasks || limit < 1 || limit > 100 {
		return nil, errors.New("mall-order: MQ failed list limit 1..100 required")
	}
	var rows []providerRefundRow
	if err := s.db.WithContext(ctx).
		Where("id>?", after).
		Where("status=? OR status=?", providerRefundFailed, providerRefundManual).
		Order("id").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]FailedTask, 0, len(rows))
	for _, r := range rows {
		effectState := uint32(providerRefundFailed)
		if r.Status == providerRefundManual {
			effectState = uint32(providerRefundManual)
		}
		out = append(out, FailedTask{
			TaskKind: "provider_refund", TaskID: r.ID, Generation: r.Generation, OrderNo: r.OrderNo,
			TaskType: r.Reason, DependencyAttempts: r.AttemptCount, EffectState: effectState,
			LastError: r.LastError, OriginalPayload: append([]byte(nil), r.CallbackRaw...),
			Source: paymentCallbackSource, MessageID: r.RefundID,
		})
	}
	return out, nil
}

// RequeueProviderRefund safely re-drives ONE failed (status3) intent to pending
// with generation+1, appending an operator audit. Lock order matches execution:
// managed goods/activity → order → payment → refund row LAST, then a fresh
// recheck of identity/generation/failed/expiry/unsafe/raw/ref/charge evidence via
// the SAME canonical verifier the claim uses. It refuses pending/manual/
// confirmed rows, an unsafe marker, a future expected generation and an active
// lease, and never changes the immutable refund id/provider/trade/amount/raw. A
// new NORMAL wake is emitted at the new current generation with the original
// created instant.
func (s *Store) RequeueProviderRefund(ctx context.Context, id, expectedGeneration uint64, operator, reason string) error {
	if !s.providerRefundOn() {
		return ErrProviderRefundNotReady
	}
	if err := recoveryInput(id, expectedGeneration, operator, reason); err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, taskAction)
	defer cancel()
	// Unlocked identity read ONLY to establish the anchor (order no). It is never
	// authority; everything is re-read under the locked prefix below.
	var ident providerRefundRow
	if err := s.db.WithContext(callCtx).Where("id=?", id).Take(&ident).Error; err != nil {
		return err
	}
	if ident.OrderNo == "" {
		return fmt.Errorf("%w: refund identity", ErrTaskUnsafeRecovery)
	}
	return s.db.WithContext(callCtx).Transaction(func(tx *gorm.DB) error {
		// goods/activity (managed) → order → payment → refund row LAST.
		if err := s.lockRefundAnchorPrefixTx(callCtx, tx, ident.OrderNo, s.clock); err != nil {
			return err
		}
		var order managedOrderRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", ident.OrderNo).Take(&order).Error; err != nil {
			return fmt.Errorf("%w: refund order anchor", ErrTaskUnsafeRecovery)
		}
		// Resolve the payment anchor before locking the refund row: a row with no
		// payment anchor is a manual receipt and is never a safe requeue source.
		if ident.PaymentRecordID == 0 {
			return fmt.Errorf("%w: missing payment anchor", ErrTaskUnsafeRecovery)
		}
		var payment managedPaymentRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", ident.PaymentRecordID).Take(&payment).Error; err != nil {
			return fmt.Errorf("%w: refund payment anchor", ErrTaskUnsafeRecovery)
		}
		var row providerRefundRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", id).Take(&row).Error; err != nil {
			return err
		}
		// Fresh recheck under the locked anchors.
		if row.OrderNo != ident.OrderNo || row.TenantID != order.TenantID {
			return fmt.Errorf("%w: refund identity drifted", ErrTaskUnsafeRecovery)
		}
		if row.Generation != expectedGeneration || row.Status != providerRefundFailed {
			return fmt.Errorf("%w: unsafe/stale refund requeue", ErrTaskUnsafeRecovery)
		}
		// An unsafe post-effect row must never be replayed blindly.
		if row.LastError == taskError(ErrProviderRefundUnsafe) {
			return fmt.Errorf("%w: unsafe post-effect refund", ErrTaskUnsafeRecovery)
		}
		if row.LeaseUntil > s.clock().UnixMilli() {
			return fmt.Errorf("%w: refund is leased", ErrTaskUnsafeRecovery)
		}
		// The SAME canonical verifier the claim uses: provider/ref/payment anchor,
		// status6, and the quote0-nonmanaged rule; it also re-decodes the stored raw
		// against the row's own fields and requires canonical bytes.
		if err := s.verifyProviderRefundAnchor(tx, &row, &order, &payment); err != nil {
			return fmt.Errorf("%w: %v", ErrTaskUnsafeRecovery, err)
		}
		next := row.Generation + 1
		now := s.clock()
		if err := appendAuditTx(tx, "provider_refund", strconv.FormatUint(id, 10), row.Generation, next, operator, reason, row.LastError, now); err != nil {
			return err
		}
		// attempt_count is increased history, never reset to zero.
		res := tx.Model(&providerRefundRow{}).
			Where("id=? AND status=? AND generation=? AND lease_until<=?", id, providerRefundFailed, row.Generation, now.UnixMilli()).
			Updates(map[string]any{"status": providerRefundPending, "generation": next,
				"lease_owner": "", "lease_until": 0, "next_run_at": now.UnixMilli(),
				"attempt_count": row.AttemptCount + 1, "last_error": "", "updated_at": now.UnixMilli()})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return fmt.Errorf("%w: refund requeue raced", ErrTaskUnsafeRecovery)
		}
		// A new NORMAL wake at the new current generation; the original created
		// instant is preserved as occurred_at.
		payload, err := jsonTaskPayload(id, next)
		if err != nil {
			return err
		}
		event := mallmqEnvelope(fmt.Sprintf("order.provider_refund:%d:%d", id, next), "order.provider_refund", row.OrderNo, row.CreatedAt, payload)
		return s.EnqueueMessageTx(callCtx, tx, event, "mall_order_work_v1", time.Time{})
	})
}

// jsonTaskPayload builds the exact {task_id,generation} refund wake payload.
func jsonTaskPayload(id, generation uint64) ([]byte, error) {
	return json.Marshal(struct {
		TaskID     uint64 `json:"task_id"`
		Generation uint64 `json:"generation"`
	}{id, generation})
}

// mallmqEnvelope builds the pinned refund NORMAL work envelope.
func mallmqEnvelope(eventID, eventType, aggregateID string, occurredAtMS int64, payload []byte) mallmq.Envelope {
	return mallmq.Envelope{EventID: eventID, EventType: eventType, SchemaVersion: 1,
		AggregateID: aggregateID, AggregateVersion: 1, OccurredAtMs: occurredAtMS, Payload: payload}
}

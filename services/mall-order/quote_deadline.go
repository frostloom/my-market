package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
	"gorm.io/gorm"
)

// scheduleQuoteDeadlinesTx writes the two unique deadline kinds for one current
// created quote: a promotion quote deadline (only while phase=promotion) at D,
// and a payment timeout at D+30min. Both reuse ScheduleDeadlineTx and the
// order.deadline envelope, so the SQL row and the outbox message commit in the
// same transaction. An existing due is never rewritten.
func (s *Store) scheduleQuoteDeadlinesTx(ctx context.Context, tx *gorm.DB, orderNo string, q quoteRow, now time.Time) error {
	if q.PricePhase == quotePhasePromotion {
		if err := s.scheduleQuoteDeadlineTx(ctx, tx, orderNo, quoteTaskDeadline, q.QuoteVersion, q.DiscountDeadlineMS, now); err != nil {
			return err
		}
	}
	return s.scheduleQuoteDeadlineTx(ctx, tx, orderNo, quoteTaskPaymentTimeout, q.QuoteVersion, q.PaymentDeadlineMS, now)
}

// scheduleQuoteDeadlineTx schedules one managed deadline whose outbox message is
// stamped with the supplied instant. It delegates to the single authoritative
// scheduling body so the payload/event-id/topic/due/occurred contract lives in
// exactly one place.
func (s *Store) scheduleQuoteDeadlineTx(ctx context.Context, tx *gorm.DB, orderNo, taskType string, version uint64, dueMS int64, now time.Time) error {
	return s.scheduleQuoteDeadlineMsgTx(ctx, tx, orderNo, taskType, version, dueMS, now.UnixMilli())
}

// scheduleQuoteDeadlineMsgTx is the one authoritative scheduling body: it
// schedules the unique deadline row, reads it back, and writes the exact
// order.deadline envelope (four-field payload, stable event id, DELAY topic, due)
// with the caller-supplied occurred instant. An existing due is never rewritten
// (ScheduleDeadlineTx conflict-checks) and an existing event id keeps its raw
// bytes/status (EnqueueMessageTx conflict-checks).
func (s *Store) scheduleQuoteDeadlineMsgTx(ctx context.Context, tx *gorm.DB, orderNo, taskType string, version uint64, dueMS, occurredAtMS int64) error {
	due := time.UnixMilli(dueMS)
	if err := s.ScheduleDeadlineTx(ctx, tx, orderNo, taskType, version, due); err != nil {
		return err
	}
	var row deadlineRow
	if err := tx.Where("order_no=? AND task_type=? AND version=?", orderNo, taskType, version).First(&row).Error; err != nil {
		return err
	}
	payload, err := marshalDeadlinePayload(row.ID, row.Generation, taskType, version)
	if err != nil {
		return err
	}
	event := mallmq.Envelope{EventID: fmt.Sprintf("order.deadline:%d:%d", row.ID, row.Generation), EventType: "order.deadline", SchemaVersion: 1, AggregateID: orderNo, AggregateVersion: 1, OccurredAtMs: occurredAtMS, Payload: payload}
	return s.EnqueueMessageTx(ctx, tx, event, "mall_order_deadlines_v1", due)
}

// marshalDeadlinePayload builds the exact four-field order.deadline payload.
func marshalDeadlinePayload(taskID, generation uint64, taskType string, version uint64) ([]byte, error) {
	return json.Marshal(struct {
		TaskID     uint64 `json:"task_id"`
		Generation uint64 `json:"generation"`
		TaskType   string `json:"task_type"`
		Version    uint64 `json:"version"`
	}{taskID, generation, taskType, version})
}

// emitOrderClosedTx durably emits exactly one NORMAL order.closed event for the
// closed quote version. Stock return belongs to the Task6b status RPC and Task5b
// ledger, so this core writes no goods.stock and holds no cross-service lock.
func (s *Store) emitOrderClosedTx(ctx context.Context, tx *gorm.DB, orderNo string, quoteVersion uint64, now time.Time) error {
	payload, err := json.Marshal(struct {
		QuoteVersion uint64 `json:"quote_version"`
		Reason       string `json:"reason"`
	}{quoteVersion, "timeout"})
	if err != nil {
		return err
	}
	event := mallmq.Envelope{EventID: fmt.Sprintf("order.closed:%s:%d", orderNo, quoteVersion), EventType: "order.closed", SchemaVersion: 1, AggregateID: orderNo, AggregateVersion: 1, OccurredAtMs: now.UnixMilli(), Payload: payload}
	return s.EnqueueMessageTx(ctx, tx, event, "mall_order_events_v1", time.Time{})
}

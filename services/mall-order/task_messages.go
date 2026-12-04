package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
	"gorm.io/gorm"
)

const ordinaryPaymentTimeout = "ordinary_payment_timeout"

func (s *Store) enqueueFulfillmentTx(ctx context.Context, tx *gorm.DB, orderNo string, paidAt time.Time) error {
	// Explicit old column list is intentional: legacy mode must run on old layouts.
	if err := tx.Exec("INSERT IGNORE INTO fulfillment_tasks (order_no,line_no,task_type,status,retry_count,next_run_at) SELECT order_no,line_no,type,?,0,? FROM mall_order_items WHERE order_no=?", taskStatusPending, paidAt, orderNo).Error; err != nil {
		return err
	}
	var tasks []fulfillmentTaskRow
	if err := tx.Where("order_no=?", orderNo).Order("id").Find(&tasks).Error; err != nil {
		return err
	}
	var order orderRow
	if err := tx.Where("order_no=?", orderNo).First(&order).Error; err != nil {
		return err
	}
	for _, t := range tasks {
		var item orderItemRow
		if err := tx.Where("order_id=? AND line_no=?", order.ID, t.LineNo).First(&item).Error; err != nil {
			return err
		}
		p, err := snapshotExecution(order, item, t)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(p)
		if err != nil {
			return err
		}
		var old executionTaskRow
		if err := tx.Where("id=?", t.ID).First(&old).Error; err != nil {
			return err
		}
		if len(old.ExecutionPayload) > 0 {
			if err := validateExecution(old.ExecutionPayload, p); err != nil {
				return err
			}
		} else {
			if err := tx.Model(&executionTaskRow{}).Where("id=?", t.ID).Update("execution_payload", raw).Error; err != nil {
				return err
			}
		}
		var generation uint64
		if err := tx.Raw("SELECT generation FROM fulfillment_tasks WHERE id=?", t.ID).Scan(&generation).Error; err != nil {
			return err
		}
		payload, err := json.Marshal(struct {
			TaskID     uint64 `json:"task_id"`
			Generation uint64 `json:"generation"`
		}{t.ID, generation})
		if err != nil {
			return err
		}
		event := mallmq.Envelope{EventID: fmt.Sprintf("order.fulfillment:%d:%d", t.ID, generation), EventType: "order.fulfillment", SchemaVersion: 1, AggregateID: orderNo, AggregateVersion: 1, OccurredAtMs: paidAt.UnixMilli(), Payload: payload}
		if err := s.EnqueueMessageTx(ctx, tx, event, "mall_order_work_v1", time.Time{}); err != nil {
			return err
		}
	}
	return nil
}

// enqueueFulfillmentTaskTx emits exactly one wake-up envelope for the selected
// task generation (used by safe requeue; the order-wide helper must not be used
// there, or it would re-emit every sibling task with a changed occurredAt).
func (s *Store) enqueueFulfillmentTaskTx(ctx context.Context, tx *gorm.DB, o orderRow, t fulfillmentTaskRow, generation uint64, paidAt time.Time) error {
	payload, err := json.Marshal(struct {
		TaskID     uint64 `json:"task_id"`
		Generation uint64 `json:"generation"`
	}{t.ID, generation})
	if err != nil {
		return err
	}
	event := mallmq.Envelope{EventID: fmt.Sprintf("order.fulfillment:%d:%d", t.ID, generation), EventType: "order.fulfillment", SchemaVersion: 1, AggregateID: o.OrderNo, AggregateVersion: 1, OccurredAtMs: paidAt.UnixMilli(), Payload: payload}
	return s.EnqueueMessageTx(ctx, tx, event, "mall_order_work_v1", time.Time{})
}

func (s *Store) scheduleOrdinaryDeadlineTx(ctx context.Context, tx *gorm.DB, order orderRow) error {
	if order.Kind != 1 && order.Kind != 2 {
		return nil
	}
	due := order.CreatedAt.Add(orderTimeout)
	if err := s.ScheduleDeadlineTx(ctx, tx, order.OrderNo, ordinaryPaymentTimeout, 1, due); err != nil {
		return err
	}
	var row deadlineRow
	if err := tx.Where("order_no=? AND task_type=? AND version=1", order.OrderNo, ordinaryPaymentTimeout).First(&row).Error; err != nil {
		return err
	}
	payload, err := json.Marshal(struct {
		TaskID     uint64 `json:"task_id"`
		Generation uint64 `json:"generation"`
		TaskType   string `json:"task_type"`
		Version    uint64 `json:"version"`
	}{row.ID, row.Generation, ordinaryPaymentTimeout, 1})
	if err != nil {
		return err
	}
	event := mallmq.Envelope{EventID: fmt.Sprintf("order.deadline:%d:%d", row.ID, row.Generation), EventType: "order.deadline", SchemaVersion: 1, AggregateID: order.OrderNo, AggregateVersion: 1, OccurredAtMs: order.CreatedAt.UnixMilli(), Payload: payload}
	return s.EnqueueMessageTx(ctx, tx, event, "mall_order_deadlines_v1", due)
}

package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	deadlinePending int8 = 1
	deadlineDone    int8 = 2
	deadlineFailed  int8 = 3
)

// Generation is a SQL receipt fence, not an external effect idempotency key.
// Handlers must recheck business state/version and deduplicate by order/type/version.
type DeadlineTask struct {
	ID                  uint64
	OrderNo, TaskType   string
	Version, Generation uint64
	DueAt               time.Time
}
type deadlineRow struct {
	TaskReceipt       `gorm:"embedded"`
	OrderNo, TaskType string
	Version           uint64
	DueAt             int64
}

func (deadlineRow) TableName() string { return "mall_deadline_tasks" }
func (r deadlineRow) task() DeadlineTask {
	return DeadlineTask{ID: r.ID, OrderNo: r.OrderNo, TaskType: r.TaskType, Version: r.Version, Generation: r.Generation, DueAt: time.UnixMilli(r.DueAt).UTC()}
}

func (s *Store) ScheduleDeadlineTx(ctx context.Context, tx *gorm.DB, orderNo, taskType string, version uint64, dueAt time.Time) error {
	if !taskASCII(orderNo, 21) || !taskASCII(taskType, 64) || version == 0 {
		return errors.New("mall-order: deadline requires bounded ASCII identity and positive version")
	}
	at, err := taskInstant(dueAt)
	if err != nil {
		return err
	}
	if tx == nil {
		return errors.New("mall-order: transaction required")
	}
	now := time.Now().UnixMilli()
	row := deadlineRow{TaskReceipt: TaskReceipt{Status: deadlinePending, NextRunAt: at, CreatedAt: now, UpdatedAt: now}, OrderNo: orderNo, TaskType: taskType, Version: version, DueAt: at}
	err = tx.WithContext(ctx).Create(&row).Error
	if !taskDuplicate(err) {
		return err
	}
	var old deadlineRow
	if err := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no = ? AND task_type = ? AND version = ?", orderNo, taskType, version).First(&old).Error; err != nil {
		return err
	}
	if old.OrderNo != orderNo || old.TaskType != taskType || old.Version != version || old.DueAt != at {
		return ErrTaskConflict
	}
	return nil
}

// Claim/finish are separate, short SQL operations. A crash leaves pending work
// recoverable after 30s. Normal dependency errors back off indefinitely, not failed.
func (s *Store) RunDueDeadlines(ctx context.Context, now time.Time, limit int, handler func(context.Context, DeadlineTask) error) error {
	if err := taskLimit(now, limit); err != nil {
		return err
	}
	if handler == nil {
		return errors.New("mall-order: deadline handler required")
	}
	start := time.Now()
	clock := func() int64 { return now.UnixMilli() + time.Since(start).Milliseconds() }
	var failures []error
	for i := 0; i < limit; i++ {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		callCtx, cancel := context.WithTimeout(ctx, taskAction)
		var row deadlineRow
		n := clock()
		r, err := s.claimTask(callCtx, "mall_deadline_tasks", n, "due_at <= ?", []any{n}, &row)
		if err != nil {
			cancel()
			return errors.Join(append(failures, err)...)
		}
		if r == nil {
			cancel()
			break
		}
		actionErr := handler(callCtx, row.task())
		if actionErr == nil {
			actionErr = callCtx.Err()
		}
		cancel()
		markCtx, markCancel := context.WithTimeout(ctx, taskAction)
		err = s.finishTask(markCtx, "mall_deadline_tasks", *r, clock(), actionErr)
		markCancel()
		if err != nil {
			failures = append(failures, fmt.Errorf("mark deadline: %w", err))
		}
		if actionErr != nil {
			failures = append(failures, fmt.Errorf("deadline handler: %w", actionErr))
		}
	}
	return errors.Join(failures...)
}

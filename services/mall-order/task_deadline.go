package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ProcessDeadlineByID executes one ordinary deadline under the order→task lock.
// Ordinary close is all SQL, so claim+business+finish are one short transaction;
// a late old generation is an idempotent skip, a failed row is operator-blocked,
// and an unimplemented policy is reported as ErrTaskNotReady (never a silent
// close). The store clock decides due; the call context keeps a real deadline.
func (s *Store) ProcessDeadlineByID(ctx context.Context, id, generation uint64) error {
	if !s.rocketMQTasks || id == 0 {
		return errors.New("mall-order: MQ deadline execution requires enabled mode and ID")
	}
	callCtx, cancel := context.WithTimeout(ctx, taskAction)
	defer cancel()
	var identity deadlineRow
	if err := s.db.WithContext(callCtx).Where("id=?", id).First(&identity).Error; err != nil {
		return err
	}
	owner, err := receiptOwner()
	if err != nil {
		return err
	}
	// Known managed deadlines (policy2) take the managed execution branch before
	// the ordinary order→task lock; ordinary kind1/2 deadlines keep the original
	// SQL close path below. A managed policy that is not enabled must not fall
	// back to the ordinary close.
	if knownManagedDeadline(identity.TaskType, identity.Version) {
		if !s.managedReady() {
			return ErrQuoteNotReady
		}
		return s.db.WithContext(callCtx).Transaction(func(tx *gorm.DB) error {
			return s.processManagedDeadlineTx(callCtx, tx, &identity, generation, owner)
		})
	}
	return s.db.WithContext(callCtx).Transaction(func(tx *gorm.DB) error {
		var o orderRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", identity.OrderNo).First(&o).Error; err != nil {
			return err
		}
		var d deadlineRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", id).First(&d).Error; err != nil {
			return err
		}
		if err := checkTaskAnchor(callCtx, d.OrderNo); err != nil {
			return err
		}
		if d.OrderNo != o.OrderNo || generation > d.Generation {
			return ErrTaskConflict
		}
		if generation < d.Generation || d.Status == deadlineDone {
			return nil
		}
		if d.Status == deadlineFailed {
			return fmt.Errorf("%w: failed deadline requires recovery", ErrTaskUnsafeRecovery)
		}
		if d.TaskType != ordinaryPaymentTimeout || d.Version != 1 || (o.Kind != 1 && o.Kind != 2) {
			return fmt.Errorf("%w: deadline policy not ready", ErrTaskNotReady)
		}
		if d.DueAt != o.CreatedAt.Add(orderTimeout).UnixMilli() {
			return ErrTaskConflict
		}
		now := s.clock()
		n := now.UnixMilli()
		if d.LeaseUntil > n || d.NextRunAt > n || d.DueAt > n {
			return ErrTaskConflict
		}
		if d.Generation == ^uint64(0) || d.AttemptCount == ^uint64(0) {
			return errors.New("mall-order: deadline counter overflow")
		}
		// The deadline keeps its original due; executing under the lock never
		// extends it. Receipt owner/generation/lease completion fence retained.
		d.Generation++
		d.AttemptCount++
		d.LeaseOwner = owner
		d.LeaseUntil = n + taskLease.Milliseconds()
		if err := tx.Model(&deadlineRow{}).Where("id=?", id).Updates(map[string]any{"generation": d.Generation, "attempt_count": d.AttemptCount, "lease_owner": owner, "lease_until": d.LeaseUntil, "updated_at": n}).Error; err != nil {
			return err
		}
		if o.Status == orderStatusCreated {
			res := tx.Model(&orderRow{}).Where("id=? AND status=?", o.ID, orderStatusCreated).Updates(map[string]any{"status": orderStatusClosed, "closed_reason": closedReasonTimeout, "closed_at": now})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return ErrTaskConflict
			}
			if err := restockOrder(tx, o.OrderNo); err != nil {
				return err
			}
		}
		scoped := &Store{db: tx, rocketMQTasks: true, now: s.now}
		return scoped.finishTask(callCtx, "mall_deadline_tasks", d.TaskReceipt, n, nil)
	})
}

// RunDueOrderTasks runs one bounded, fair recovery pass. Each sub-scan
// (missing deadline / pending fulfillment task / pending deadline / promote)
// keeps its own per-Store keyset cursor so a low-ID permanent item cannot starve
// higher IDs across passes; the cursor advances even on failure and wraps at the
// tail. It is process-local scheduling state, never cross-process authority.
func (s *Store) RunDueOrderTasks(ctx context.Context, now time.Time, limit int) error {
	if !s.rocketMQTasks {
		return errors.New("mall-order: MQ recovery disabled")
	}
	if err := taskLimit(now, limit); err != nil {
		return err
	}
	nowMs := now.UnixMilli()
	var failures []error

	// 1) Missing ordinary deadlines, keyed by order id.
	{
		var orders []orderRow
		err := s.scanCursorState("missing_deadline", func(after uint64) (uint64, error) {
			if err := s.db.WithContext(ctx).Where("status=? AND kind IN (1,2) AND id>? AND NOT EXISTS (SELECT 1 FROM mall_deadline_tasks d WHERE d.order_no=mall_orders.order_no AND d.task_type=? AND d.version=1)", orderStatusCreated, after, ordinaryPaymentTimeout).Order("id").Limit(limit).Find(&orders).Error; err != nil {
				return 0, err
			}
			if len(orders) == 0 {
				return 0, nil
			}
			return orders[len(orders)-1].ID, nil
		})
		if err != nil {
			return err
		}
		for _, candidate := range orders {
			callCtx, cancel := context.WithTimeout(ctx, taskAction)
			err := s.db.WithContext(callCtx).Transaction(func(tx *gorm.DB) error {
				var o orderRow
				if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", candidate.ID).First(&o).Error; err != nil {
					return err
				}
				if o.Status != orderStatusCreated || (o.Kind != 1 && o.Kind != 2) {
					return nil
				}
				return s.scheduleOrdinaryDeadlineTx(callCtx, tx, o)
			})
			cancel()
			if err != nil {
				// One bad candidate must not block the rest of the bounded batch.
				failures = append(failures, fmt.Errorf("missing deadline order %s: %w", candidate.OrderNo, err))
			}
		}
	}

	// 2) Pending fulfillment tasks, keyed by task id.
	{
		var tasks []executionTaskRow
		err := s.scanCursorState("pending_fulfillment", func(after uint64) (uint64, error) {
			if err := s.db.WithContext(ctx).Where("status=? AND next_run_at<=? AND lease_until<=? AND id>?", taskStatusPending, now, nowMs, after).Order("id").Limit(limit).Find(&tasks).Error; err != nil {
				return 0, err
			}
			if len(tasks) == 0 {
				return 0, nil
			}
			return tasks[len(tasks)-1].ID, nil
		})
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		for _, t := range tasks {
			if err := s.ProcessTaskByID(ctx, t.ID, t.Generation); err != nil {
				failures = append(failures, err)
			}
		}
	}

	// 3) Pending deadlines, keyed by deadline id.
	{
		var deadlines []deadlineRow
		err := s.scanCursorState("pending_deadline", func(after uint64) (uint64, error) {
			if err := s.db.WithContext(ctx).Where("status=? AND due_at<=? AND next_run_at<=? AND lease_until<=? AND id>?", deadlinePending, nowMs, nowMs, nowMs, after).Order("id").Limit(limit).Find(&deadlines).Error; err != nil {
				return 0, err
			}
			if len(deadlines) == 0 {
				return 0, nil
			}
			return deadlines[len(deadlines)-1].ID, nil
		})
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		for _, d := range deadlines {
			if err := s.ProcessDeadlineByID(ctx, d.ID, d.Generation); err != nil {
				failures = append(failures, err)
			}
		}
	}

	// 4) All-done paid orders to promote, keyed by order id.
	{
		var paid []orderRow
		err := s.scanCursorState("promote_paid", func(after uint64) (uint64, error) {
			if err := s.db.WithContext(ctx).Where("status=? AND id>? AND EXISTS (SELECT 1 FROM fulfillment_tasks f WHERE f.order_no=mall_orders.order_no) AND NOT EXISTS (SELECT 1 FROM fulfillment_tasks f WHERE f.order_no=mall_orders.order_no AND f.status<>?)", orderStatusPaid, after, taskStatusDone).Order("id").Limit(limit).Find(&paid).Error; err != nil {
				return 0, err
			}
			if len(paid) == 0 {
				return 0, nil
			}
			return paid[len(paid)-1].ID, nil
		})
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		for _, o := range paid {
			err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				var current orderRow
				if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", o.ID).First(&current).Error; err != nil {
					return err
				}
				if current.Status != orderStatusPaid {
					return nil
				}
				var rows []executionTaskRow
				if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", o.OrderNo).Find(&rows).Error; err != nil {
					return err
				}
				for _, row := range rows {
					if row.Status != taskStatusDone {
						return nil
					}
				}
				if len(rows) == 0 {
					return nil
				}
				return tx.Model(&orderRow{}).Where("id=? AND status=?", o.ID, orderStatusPaid).Updates(map[string]any{"status": orderStatusFulfilled, "fulfilled_at": s.clock()}).Error
			})
			if err != nil {
				failures = append(failures, err)
			}
		}
	}

	// 5) Managed quote backfill: fill missing managed deadline rows/outbox for
	// created kind3 orders. It is skipped when the managed feature is off, and
	// ordinary missing/recovery scanning above is unchanged.
	if s.managedReady() {
		if err := s.runManagedQuoteRecovery(ctx, now, limit); err != nil {
			failures = append(failures, err)
		}
	}

	// 6) Provider-refund recovery: an independent bounded keyset cursor over
	// pending/due/lease-expired intents at their SQL current generation. It is
	// skipped when the refund core is off and never touches manual/confirmed rows.
	if s.providerRefundOn() {
		if err := s.recoverProviderRefunds(ctx, now, limit); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

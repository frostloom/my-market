package main

// quote_task.go: managed (policy2) deadline execution, bounded recovery backfill
// and operator requeue. Task6b1's refreshQuoteTx stays the single quotation
// authority: this file only schedules/executes the durable deadline rows it
// writes and never duplicates price/close adjudication or any inventory RPC.
//
// Lock order for every managed path is goods -> origin activity -> order ->
// origin/quote/payment (the 6b1 core) with the deadline row taken last. Ordinary
// kind1/2 deadlines keep their original CreatedAt+30min SQL path untouched.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// knownManagedDeadline reports whether a deadline row carries one of the two
// pinned managed policies. The SQL current row remains the version/due authority;
// this only admits a policy the worker/recovery parsers may pass through.
func knownManagedDeadline(taskType string, version uint64) bool {
	if version == 0 {
		return false
	}
	return taskType == quoteTaskDeadline || taskType == quoteTaskPaymentTimeout
}

// managedDeadlineAnchor validates one managed deadline against its immutable
// quotation history: the task type/version must name a real quote history row,
// and DueAt must equal that history's D (quote deadline) or D+30min (payment
// timeout). It never re-derives the due from the mutable current quote.
func managedDeadlineAnchor(tx *gorm.DB, d *deadlineRow) (*quoteRow, error) {
	if !knownManagedDeadline(d.TaskType, d.Version) {
		return nil, fmt.Errorf("%w: unknown managed deadline policy", ErrTaskNotReady)
	}
	var q quoteRow
	if err := tx.Where("order_no=? AND quote_version=?", d.OrderNo, d.Version).Take(&q).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w: deadline quote history %s v%d", ErrTaskConflict, d.OrderNo, d.Version)
		}
		return nil, err
	}
	want := q.DiscountDeadlineMS
	if d.TaskType == quoteTaskPaymentTimeout {
		want = q.PaymentDeadlineMS
	}
	if d.DueAt != want {
		return nil, fmt.Errorf("%w: deadline due does not match immutable quote history", ErrTaskConflict)
	}
	return &q, nil
}

// processManagedDeadlineTx executes one managed deadline inside the caller's
// short transaction. The 6b1 refresh core runs first (its lock prefix is
// goods->activity->order->origin->quote->payment) and only then is the deadline
// row locked and validated; any error rolls the whole transaction back. A stale
// old generation or an already-done receipt is an idempotent skip that cannot
// overwrite the newer receipt.
func (s *Store) processManagedDeadlineTx(ctx context.Context, tx *gorm.DB, identity *deadlineRow, generation uint64, owner string) error {
	if err := checkTaskAnchor(ctx, identity.OrderNo); err != nil {
		return err
	}
	// Run the quotation/payment core. Its business clock is sampled after the
	// goods/activity locks, so a lock wait across D re-adjudicates correctly. The
	// deadline's own version is the wake version: a future version is rejected by
	// the core before any write.
	wake := identity.Version
	_, _, err := s.refreshQuoteTx(ctx, tx, identity.OrderNo, s.clock, &wake)
	if err != nil {
		return err
	}
	var d deadlineRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", identity.ID).First(&d).Error; err != nil {
		return err
	}
	if err := checkTaskAnchor(ctx, d.OrderNo); err != nil {
		return err
	}
	if d.OrderNo != identity.OrderNo || d.TaskType != identity.TaskType || d.Version != identity.Version {
		return ErrTaskConflict
	}
	if generation > d.Generation {
		return ErrTaskConflict
	}
	// Old generation / done receipt: the refresh above already converged the
	// business state, so a replay must not touch the newer receipt.
	if generation < d.Generation || d.Status == deadlineDone {
		return nil
	}
	if d.Status == deadlineFailed {
		return fmt.Errorf("%w: failed deadline requires recovery", ErrTaskUnsafeRecovery)
	}
	if _, err := managedDeadlineAnchor(tx, &d); err != nil {
		return err
	}
	now := s.clock()
	n := now.UnixMilli()
	// The deadline is only executable once its own immutable due has arrived; a
	// not-yet-due message never triggers an early business write.
	if d.DueAt > n || d.NextRunAt > n || d.LeaseUntil > n {
		return ErrTaskConflict
	}
	if d.Generation == ^uint64(0) || d.AttemptCount == ^uint64(0) {
		return errors.New("mall-order: deadline counter overflow")
	}
	d.Generation++
	d.AttemptCount++
	d.LeaseOwner = owner
	d.LeaseUntil = n + taskLease.Milliseconds()
	res := tx.Model(&deadlineRow{}).Where("id=? AND status=? AND generation=? AND lease_until<=?", d.ID, deadlinePending, d.Generation-1, n).
		Updates(map[string]any{"generation": d.Generation, "attempt_count": d.AttemptCount, "lease_owner": owner, "lease_until": d.LeaseUntil, "updated_at": n})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrTaskLeaseLost
	}
	// finishTask must run on the transaction-bound store: a separate connection
	// would block on our own row lock until the call context expires.
	scoped := &Store{db: tx, rocketMQTasks: true, now: s.now}
	return scoped.finishTask(ctx, "mall_deadline_tasks", d.TaskReceipt, n, nil)
}

// runManagedQuoteRecovery is the bounded managed backfill. For each created kind3
// candidate with a positive current quote (or a surviving origin) it commits one
// own short transaction that re-adjudicates the current SQL quote and fills any
// missing managed deadline rows/outbox messages. Missing rows use the historical
// quote's CreatedAtMS as the event OccurredAt (never the recovery instant); an
// existing event id keeps its original bytes/status and is never rewritten.
func (s *Store) runManagedQuoteRecovery(ctx context.Context, now time.Time, limit int) error {
	var candidates []managedOrderRow
	err := s.scanCursorState("managed_quote_recovery", func(after uint64) (uint64, error) {
		q := s.db.WithContext(ctx).Where("kind=? AND status=? AND id>? AND (current_quote_version>0 OR EXISTS (SELECT 1 FROM mall_order_origins o WHERE o.order_no=mall_orders.order_no))",
			orderKindSeckill, orderStatusCreated, after)
		if err := q.Order("id").Limit(limit).Find(&candidates).Error; err != nil {
			return 0, err
		}
		if len(candidates) == 0 {
			return 0, nil
		}
		return candidates[len(candidates)-1].ID, nil
	})
	if err != nil {
		return err
	}
	var failures []error
	for _, candidate := range candidates {
		callCtx, cancel := context.WithTimeout(ctx, taskAction)
		err := s.db.WithContext(callCtx).Transaction(func(tx *gorm.DB) error {
			return s.backfillManagedQuoteTx(callCtx, tx, candidate.OrderNo)
		})
		cancel()
		if err != nil {
			// One bad candidate must not block the rest of the bounded batch; the
			// keyset cursor still advances so a low permanent bad ID cannot starve
			// higher IDs across passes.
			failures = append(failures, fmt.Errorf("managed recovery order %s: %w", candidate.OrderNo, err))
		}
	}
	return errors.Join(failures...)
}

// backfillManagedQuoteTx re-adjudicates one candidate and fills missing managed
// deadline rows for the current SQL quote. The single scheduling body never
// rewrites an existing due; the message OccurredAt is the quote's historical
// CreatedAtMS so a later recovery run reproduces the same event id. A refresh that
// closes the order must not leave newly pending timeout deadlines/outbox for the
// now-closed order, so the fill is skipped in that case (no status change).
func (s *Store) backfillManagedQuoteTx(ctx context.Context, tx *gorm.DB, orderNo string) error {
	q, tr, err := s.refreshQuoteTx(ctx, tx, orderNo, s.clock, nil)
	if err != nil {
		return err
	}
	var current quoteRow
	if err := tx.Where("order_no=? AND quote_version=?", orderNo, q.Version).Take(&current).Error; err != nil {
		return err
	}
	if tr.Closed {
		return nil
	}
	// Re-check the authoritative status under the lock: only a still-created order
	// gets pending managed deadlines (a concurrent close must not be filled).
	var row managedOrderRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("status").Where("order_no=?", orderNo).Take(&row).Error; err != nil {
		return err
	}
	if row.Status != orderStatusCreated {
		return nil
	}
	if current.PricePhase == quotePhasePromotion {
		if err := s.scheduleQuoteDeadlineMsgTx(ctx, tx, orderNo, quoteTaskDeadline, current.QuoteVersion, current.DiscountDeadlineMS, current.CreatedAtMS); err != nil {
			return err
		}
	}
	return s.scheduleQuoteDeadlineMsgTx(ctx, tx, orderNo, quoteTaskPaymentTimeout, current.QuoteVersion, current.PaymentDeadlineMS, current.CreatedAtMS)
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	billingv1 "github.com/frostloom/my-market/pkg/proto/billing/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Outcome semantics for callers (the 4b worker maps these to ACK/retry/isolate):
//   - ErrTaskPoison: definite, non-retryable task failure; the row is durably
//     marked failed and the same message must not be replayed blindly.
//   - ErrTaskUnsafeRecovery: manual recovery would guess about an external
//     effect or terminal state; operator-blocked, never silently requeued.
//   - ErrTaskNotReady: the task policy/version is not implemented yet; the row
//     stays pending with dependency backoff (not poison).
var (
	ErrTaskPoison         = errors.New("mall-order: definite task poison")
	ErrTaskUnsafeRecovery = errors.New("mall-order: unsafe task recovery rejected")
	ErrTaskNotReady       = errors.New("mall-order: task policy not ready")
)

type FulfillmentTaskRow = fulfillmentTaskRow

type executionTaskRow struct {
	FulfillmentTaskRow `gorm:"embedded"`
	Generation         uint64
	LeaseOwner         string
	LeaseUntil         int64
	EffectState        int8
	DependencyAttempts uint64
	ExecutionPayload   []byte
}

func (executionTaskRow) TableName() string { return "fulfillment_tasks" }

// ProcessTaskByID executes one fulfillment task under a short order→task fence.
// The SQL claim (generation/lease/effect_state=1) commits before any billing
// call; completion re-checks owner/generation/lease/state so a late old
// execution cannot overwrite a newer result. Legacy generation-0 tasks with
// empty evidence are captured from the immutable order/item under the same lock
// and then replay only their original stable ref.
func (s *Store) ProcessTaskByID(ctx context.Context, id, generation uint64) error {
	if !s.rocketMQTasks {
		return errors.New("mall-order: MQ task execution disabled")
	}
	if id == 0 {
		return errors.New("mall-order: positive task ID required")
	}
	callCtx, cancel := context.WithTimeout(ctx, taskAction)
	defer cancel()
	// Identity pre-read does not hold a task lock. Locking always starts at order.
	var identity fulfillmentTaskRow
	if err := s.db.WithContext(callCtx).Where("id=?", id).First(&identity).Error; err != nil {
		return err
	}
	owner, err := receiptOwner()
	if err != nil {
		return err
	}
	var t executionTaskRow
	var p executionPayload
	claimed := false
	poisoned := false
	err = s.db.WithContext(callCtx).Transaction(func(tx *gorm.DB) error {
		var o orderRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", identity.OrderNo).First(&o).Error; err != nil {
			return err
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", id).First(&t).Error; err != nil {
			return err
		}
		if err := checkTaskAnchor(callCtx, t.OrderNo); err != nil {
			return err
		}
		if t.OrderNo != o.OrderNo {
			return ErrTaskConflict
		}
		if generation > t.Generation {
			return ErrTaskConflict
		}
		// Old messages are an idempotent skip; terminal rows are never replayed.
		if generation < t.Generation || t.Status == taskStatusDone || t.Status == taskStatusVoided {
			return nil
		}
		if t.Status == taskStatusFailed {
			return fmt.Errorf("%w: failed task requires validated recovery", ErrTaskUnsafeRecovery)
		}
		if o.Status != orderStatusPaid {
			return fmt.Errorf("%w: task order is not paid", ErrTaskConflict)
		}
		now := s.clock()
		if t.LeaseUntil > now.UnixMilli() || t.NextRunAt.After(now) {
			return fmt.Errorf("%w: task not currently claimable", ErrTaskConflict)
		}
		var item orderItemRow
		if err := tx.Where("order_id=? AND line_no=?", o.ID, t.LineNo).First(&item).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			// The immutable line is gone: retrying cannot reconstruct it and no
			// external effect may be attempted. Durable definite failure, visible.
			if err := poisonTaskTx(tx, t, "mall-order: missing immutable order line"); err != nil {
				return err
			}
			poisoned = true
			return nil
		}
		want, e := snapshotExecution(o, item, t.FulfillmentTaskRow)
		switch {
		case e != nil:
			// Definite invalid immutable snapshot is durable poison; no external
			// attempt occurs and the caller must learn the task did not run.
			if err := poisonTaskTx(tx, t, taskError(e)); err != nil {
				return err
			}
			poisoned = true
			return nil
		case len(t.ExecutionPayload) > 0:
			if e = validateExecution(t.ExecutionPayload, want); e != nil {
				if err := poisonTaskTx(tx, t, taskError(e)); err != nil {
					return err
				}
				poisoned = true
				return nil
			}
		case t.EffectState != 0:
			// Attempted/confirmed effect without evidence: block, never guess.
			if err := poisonTaskTx(tx, t, "mall-order: attempted effect missing execution evidence"); err != nil {
				return err
			}
			poisoned = true
			return nil
		default:
			// Legacy generation-0 pending row: capture durable evidence from the
			// immutable order/item exactly once, then replay the original ref.
			raw, mErr := json.Marshal(want)
			if mErr != nil {
				return mErr
			}
			t.ExecutionPayload = raw
		}
		p = want
		if t.Generation == ^uint64(0) {
			return errors.New("mall-order: generation overflow")
		}
		t.Generation++
		t.LeaseOwner = owner
		t.LeaseUntil = now.UnixMilli() + taskLease.Milliseconds()
		t.EffectState = 1
		if err := tx.Model(&executionTaskRow{}).Where("id=?", id).Updates(map[string]any{"generation": t.Generation, "lease_owner": owner, "lease_until": t.LeaseUntil, "effect_state": 1, "execution_payload": t.ExecutionPayload}).Error; err != nil {
			return err
		}
		claimed = true
		return nil
	})
	if err != nil {
		return err
	}
	if poisoned {
		return fmt.Errorf("%w: task %d has invalid/missing immutable evidence", ErrTaskPoison, id)
	}
	if !claimed {
		// Old generation / terminal: an idempotent no-op, not task success.
		return nil
	}
	actionErr := s.applyExecution(callCtx, t.FulfillmentTaskRow, p)
	if actionErr == nil {
		actionErr = callCtx.Err()
	}
	// The completion gets its own bounded SQL budget; no external calls in lock.
	markCtx, markCancel := context.WithTimeout(ctx, taskAction)
	defer markCancel()
	err = s.finishExecution(markCtx, t, actionErr)
	return errors.Join(actionErr, err)
}

// applyExecution calls billing for the frozen snapshot. A nil reply is not
// success: an unknown effect must stay attempted so the same ref is replayed.
func (s *Store) applyExecution(ctx context.Context, t fulfillmentTaskRow, p executionPayload) error {
	switch p.taskTypeFrozen() {
	case taskTypeShip:
		ship := s.shipLine
		if ship == nil {
			ship = shipLineMock
		}
		return ship(ctx, t)
	case taskTypeCredit, taskTypeSubscribe:
	default:
		return errors.New("mall-order: unsupported effect")
	}
	if s.billing == nil {
		return mallerr.E(mallerr.CodeUpstreamUnavailable, true, "billing client not configured")
	}
	if p.taskTypeFrozen() == taskTypeCredit {
		rep, err := s.billing.Credit(ctx, &billingv1.CreditRequest{TenantId: int64(p.TenantID), AmountCent: p.FaceValueCent + p.BonusCent, RefType: p.RefType, RefId: p.RefID})
		if err != nil {
			return err
		}
		if rep == nil {
			return mallerr.E(mallerr.CodeUpstreamUnavailable, true, "billing credit returned no reply")
		}
		return nil
	}
	rep, err := s.billing.ActivateSubscription(ctx, &billingv1.ActivateSubscriptionRequest{TenantId: int64(p.TenantID), PlanId: int64(p.RefPlanID), Ref: p.RefID})
	if err != nil {
		return err
	}
	if rep == nil {
		return mallerr.E(mallerr.CodeUpstreamUnavailable, true, "billing subscription returned no reply")
	}
	return nil
}

// poisonTaskTx marks a claimed (non-terminal) task failed under the order→task
// lock, so a poison write never overwrites a newer done/voided result.
func poisonTaskTx(tx *gorm.DB, t executionTaskRow, message string) error {
	res := tx.Model(&executionTaskRow{}).Where("id=? AND status=?", t.ID, taskStatusPending).Updates(map[string]any{"status": taskStatusFailed, "last_error": message})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrTaskLeaseLost
	}
	return nil
}

// definiteExecutionError classifies a non-retryable rejection (poison budget).
// A nil reply (upstream unavailable, result unknown) is deliberately retryable:
// the same ref must be replayed, never treated as a definite failure.
func definiteExecutionError(err error) bool {
	switch status.Code(err) {
	case codes.InvalidArgument, codes.FailedPrecondition, codes.AlreadyExists:
		return true
	}
	return false
}

// finishExecution completes or backs off one claimed task under order→task lock,
// fencing on owner+generation+unexpired lease+current state. A late old
// execution cannot poison a newer done/failed result.
func (s *Store) finishExecution(ctx context.Context, t executionTaskRow, actionErr error) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var o orderRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", t.OrderNo).First(&o).Error; err != nil {
			return err
		}
		var current executionTaskRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", t.ID).First(&current).Error; err != nil {
			return err
		}
		now := s.clock()
		// A stale execution (old generation/owner) has lost the fence even if the
		// row is now terminal; report it rather than silently claiming success.
		if current.Generation != t.Generation || current.LeaseOwner != t.LeaseOwner {
			return ErrTaskLeaseLost
		}
		if current.Status == taskStatusDone || current.Status == taskStatusFailed || current.Status == taskStatusVoided {
			return nil // our own completion already recorded (idempotent replay)
		}
		if current.Status != taskStatusPending || current.LeaseUntil <= now.UnixMilli() {
			return ErrTaskLeaseLost
		}
		if o.Status != orderStatusPaid {
			return ErrTaskConflict
		}
		changes := map[string]any{"lease_owner": "", "lease_until": 0, "last_error": taskError(actionErr)}
		switch {
		case actionErr == nil:
			changes["status"] = taskStatusDone
			changes["effect_state"] = 2
		case definiteExecutionError(actionErr):
			changes["retry_count"] = current.RetryCount + 1
			changes["next_run_at"] = now.Add(time.Duration(retryDelay(uint64(current.RetryCount+1))) * time.Millisecond)
			if current.RetryCount+1 >= fulfillmentMaxRetry {
				changes["status"] = taskStatusFailed
			}
		default:
			if current.DependencyAttempts == ^uint64(0) {
				return errors.New("mall-order: dependency attempt overflow")
			}
			changes["dependency_attempts"] = current.DependencyAttempts + 1
			changes["next_run_at"] = now.Add(time.Duration(retryDelay(current.DependencyAttempts+1)) * time.Millisecond)
		}
		res := tx.Model(&executionTaskRow{}).Where("id=? AND status=? AND generation=? AND lease_owner=? AND lease_until>?", t.ID, taskStatusPending, t.Generation, t.LeaseOwner, now.UnixMilli()).Updates(changes)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrTaskLeaseLost
		}
		if actionErr == nil {
			var remaining int64
			if err := tx.Model(&fulfillmentTaskRow{}).Where("order_no=? AND status<>?", t.OrderNo, taskStatusDone).Count(&remaining).Error; err != nil {
				return err
			}
			if remaining == 0 {
				return tx.Model(&orderRow{}).Where("id=? AND status=?", o.ID, orderStatusPaid).Updates(map[string]any{"status": orderStatusFulfilled, "fulfilled_at": now}).Error
			}
		}
		return nil
	})
}

// guardUnknownExecutionTx blocks refund when any line's external effect is (or
// may be) unknown: attempted/confirmed, or a legacy generation-0 funds task
// whose empty evidence cannot prove it never executed.
func (s *Store) guardUnknownExecutionTx(tx *gorm.DB, orderNo string) error {
	var rows []executionTaskRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", orderNo).Order("id").Find(&rows).Error; err != nil {
		return err
	}
	for _, t := range rows {
		legacyUnknown := t.Generation == 0 && len(t.ExecutionPayload) == 0 && (t.TaskType == taskTypeCredit || t.TaskType == taskTypeSubscribe)
		if (t.Status == taskStatusPending || t.Status == taskStatusFailed) && (t.EffectState == 1 || legacyUnknown) {
			return mallerr.E(mallerr.CodeFulfillmentInProgress, false, "订单履约结果未知，暂不可退款: %s", orderNo)
		}
	}
	return nil
}

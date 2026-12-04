package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"gorm.io/gorm"
)

// managedAuthorityPolicy classifies one ticket as managed only when its activity
// is a durable policy2 activity AND its create intent is a complete policy2
// source. A managed activity with a missing/foreign intent is explicitly unsafe,
// never a silent legacy 15-minute fallback.
func (s *Store) managedAuthorityPolicy(ctx context.Context, ticket SeckillOrderRow) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var intent OutboxRow
	err := s.db.WithContext(ctx).Where("voucher_no=? AND kind=?", ticket.VoucherNo, OutboxCreateOrder).First(&intent).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// A ticket with no create intent is either legacy (valid voucher) or an
		// unresolved managed handoff; the activity decides.
		var policy uint32
		if qerr := s.db.WithContext(ctx).Table("seckill_activities").Select("policy_version").Where("id=?", ticket.ActivityID).Scan(&policy).Error; qerr != nil {
			return false, qerr
		}
		if policy == mallsale.PolicyManaged {
			return true, fmt.Errorf("%w: managed ticket %s has no create intent", ErrManagedNotReady, ticket.VoucherNo)
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	ev, err := DecodeOrderEvent(intent.Payload)
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrManagedNotReady, err)
	}
	if ev.PolicyVersion == seckill.PolicyPromotionDeadline {
		if ev.Voucher != ticket.VoucherNo || ev.ActivityID != ticket.ActivityID || ev.TenantID != ticket.TenantID {
			return false, fmt.Errorf("%w: managed intent does not match ticket", ErrManagedPayloadConflict)
		}
		// Both the durable event policy AND the SQL activity policy must agree; a
		// policy2 event on a legacy activity is a source conflict, never managed.
		var policy uint32
		if err := s.db.WithContext(ctx).Table("seckill_activities").Select("policy_version").Where("id=?", ticket.ActivityID).Scan(&policy).Error; err != nil {
			return false, err
		}
		if policy != mallsale.PolicyManaged {
			return false, fmt.Errorf("%w: policy2 event on non-managed activity", ErrManagedPayloadConflict)
		}
		return true, nil
	}
	var policy uint32
	if err := s.db.WithContext(ctx).Table("seckill_activities").Select("policy_version").Where("id=?", ticket.ActivityID).Scan(&policy).Error; err != nil {
		return false, err
	}
	if policy == mallsale.PolicyManaged {
		// A managed activity with a legacy intent is a source conflict.
		return false, fmt.Errorf("%w: legacy intent on managed activity", ErrManagedPayloadConflict)
	}
	return false, nil
}

// scanManagedTickets advances the independent managed keyset over the supplied
// statuses, regardless of age. The sync path observes paid/fulfilled so a later
// authority refund can still advance the ticket; the timeout path stays on
// queued/pending_payment.
func (s *Store) scanManagedTickets(ctx context.Context, scan *ticketScan, statuses []int8, limit int) ([]SeckillOrderRow, error) {
	if limit < 1 || limit > 100 {
		return nil, errors.New("seckill managed scan: limit must be 1..100")
	}
	rows := make([]SeckillOrderRow, 0)
	err := s.db.WithContext(ctx).Where("id > ? AND status IN ?", scan.after, statuses).Order("id ASC").Limit(limit).Find(&rows).Error
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		scan.after = 0
	}
	return rows, nil
}

// CloseManagedTimedOutSeckill is the managed timeout pass. Authority GetState and
// Expire run outside SQL locks; only a confirmed closed(timeout) authorizes the
// single terminal unit return.
func (s *Store) CloseManagedTimedOutSeckill(ctx context.Context, orders OrderStateClient, now time.Time, limit int) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if !s.managedTasks {
		// The managed timeout path is a no-op while the explicit switch is off; the
		// ticket stays visible/pending and no legacy RPC is attempted.
		return 0, nil
	}
	if NilClient(orders) {
		return 0, errors.New("seckill managed timeout: order client required")
	}
	scan := &s.managedTimeoutScan
	scan.mu.Lock()
	defer scan.mu.Unlock()
	rows, err := s.scanManagedTickets(ctx, scan, []int8{SeckillQueued, SeckillPendingPayment}, limit)
	if err != nil {
		return 0, err
	}
	count := 0
	var result error
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return count, errors.Join(result, err)
		}
		managed, policyErr := s.managedAuthorityPolicy(ctx, row)
		scan.after = row.ID
		if policyErr != nil {
			result = errors.Join(result, fmt.Errorf("managed timeout %s: %w", row.VoucherNo, policyErr))
			continue
		}
		if !managed {
			continue
		}
		reply, rpcErr := authorityState(ctx, orders, row.VoucherNo)
		if rpcErr != nil {
			result = errors.Join(result, fmt.Errorf("managed timeout %s: %w", row.VoucherNo, rpcErr))
			continue
		}
		if !reply.Exists || reply.Status != "closed" || reply.ClosedReason != "timeout" {
			// nil/unknown/paid/fulfilled/absent is never an authorized close.
			continue
		}
		expired, expireErr := authorityExpire(ctx, orders, row.VoucherNo)
		if expireErr != nil {
			result = errors.Join(result, fmt.Errorf("managed timeout %s: %w", row.VoucherNo, expireErr))
			continue
		}
		if !expired {
			continue
		}
		changed, transErr := s.transitionManagedTimeout(ctx, row, now)
		if changed {
			count++
		}
		if transErr != nil {
			result = errors.Join(result, fmt.Errorf("managed timeout %s: %w", row.VoucherNo, transErr))
		}
	}
	return count, result
}

// transitionManagedTimeout closes one managed ticket and returns its unit in the
// same transaction under goods→activity→allocation→ticket locks. The accepted
// sold_stock counter (accepted-but-not-timed-out) is guarded down exactly once;
// a repeated timeout only verifies the ledger.
func (s *Store) transitionManagedTimeout(ctx context.Context, row SeckillOrderRow, now time.Time) (bool, error) {
	changed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Canonical lock order: goods→activity→allocation→ticket. goods_id is
		// immutable; the unlocked pre-read only establishes the order.
		var goodsID uint64
		if err := tx.Table("seckill_activities").Select("goods_id").Where("id=?", row.ActivityID).Scan(&goodsID).Error; err != nil {
			return err
		}
		if goodsID == 0 {
			return ErrNotFound
		}
		if _, err := mallsale.LockGoods(tx, []uint64{goodsID}); err != nil {
			return err
		}
		activity, err := lockActivity(tx, row.ActivityID)
		if err != nil {
			return err
		}
		if activity.PolicyVersion != mallsale.PolicyManaged || activity.AllocationID == 0 {
			return fmt.Errorf("%w: activity %d is not managed", ErrPromotionState, activity.ID)
		}
		var allocation AllocationRow
		if err := tx.Clauses(lockUpdate()).Where("id=?", activity.AllocationID).Take(&allocation).Error; err != nil {
			return err
		}
		ticket, err := lockTicket(tx, row.VoucherNo)
		if err != nil {
			return err
		}
		if ticket == nil {
			return ErrNotFound
		}
		if ticket.ActivityID != activity.ID {
			return fmt.Errorf("%w: ticket/activity mismatch", ErrPromotionState)
		}
		switch ticket.Status {
		case SeckillTimeout:
			// Already closed: verify the ledger only, never decrement twice.
			return s.verifyManagedTimeoutLedger(ctx, tx, &allocation, ticket.VoucherNo)
		case SeckillQueued, SeckillPendingPayment:
		case SeckillPaid, SeckillFulfilled, SeckillCancelled:
			// A local paid/fulfilled/cancelled snapshot contradicts a timeout.
			return fmt.Errorf("%w: ticket %s status %d contradicts timeout", ErrPromotionState, ticket.VoucherNo, ticket.Status)
		default:
			return fmt.Errorf("%w: unknown ticket status %d", ErrPromotionState, ticket.Status)
		}
		res := tx.Model(&SeckillOrderRow{}).Where("id=? AND voucher_no=? AND status=?", ticket.ID, ticket.VoucherNo, ticket.Status).Updates(map[string]any{"status": SeckillTimeout, "updated_at": now})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return nil
		}
		counter := tx.Exec("UPDATE seckill_activities SET sold_stock=sold_stock-1 WHERE id=? AND sold_stock>0", activity.ID)
		if counter.Error != nil {
			return counter.Error
		}
		if counter.RowsAffected != 1 {
			return fmt.Errorf("%w: missing or exhausted accepted sold counter", ErrPromotionState)
		}
		if err := s.ReturnAllocationUnitTx(ctx, tx, allocation.ID, ticket.VoucherNo, now); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed && err == nil, err
}

// verifyManagedTimeoutLedger proves an already-timed-out ticket has its kind1
// return ledger, without touching counters or stock again.
func (s *Store) verifyManagedTimeoutLedger(ctx context.Context, tx *gorm.DB, allocation *AllocationRow, voucher string) error {
	var row InventoryReturnRow
	err := tx.Where("allocation_id=? AND return_key=? AND kind=1", allocation.ID, voucher).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("%w: timeout ticket %s has no return ledger", ErrPromotionState, voucher)
	}
	if err != nil {
		return err
	}
	if row.Quantity != 1 {
		return fmt.Errorf("%w: timeout return quantity %d", ErrPromotionReturnConflict, row.Quantity)
	}
	return nil
}

// SyncManagedTicketStates advances managed tickets from the order authority.
// paid/fulfilled move reserved→sold exactly once; refunded keeps the sold budget
// (the existing business convention). Timeout still requires Expire's proof.
func (s *Store) SyncManagedTicketStates(ctx context.Context, orders OrderStateClient, now time.Time, limit int) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if !s.managedTasks {
		return 0, nil
	}
	if NilClient(orders) {
		return 0, errors.New("seckill managed sync: order client required")
	}
	scan := &s.managedSyncScan
	scan.mu.Lock()
	defer scan.mu.Unlock()
	rows, err := s.scanManagedTickets(ctx, scan, []int8{SeckillQueued, SeckillPendingPayment, SeckillPaid, SeckillFulfilled}, limit)
	if err != nil {
		return 0, err
	}
	count := 0
	var result error
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return count, errors.Join(result, err)
		}
		managed, policyErr := s.managedAuthorityPolicy(ctx, row)
		scan.after = row.ID
		if policyErr != nil {
			result = errors.Join(result, fmt.Errorf("managed sync %s: %w", row.VoucherNo, policyErr))
			continue
		}
		if !managed {
			continue
		}
		reply, rpcErr := authorityState(ctx, orders, row.VoucherNo)
		if rpcErr != nil {
			result = errors.Join(result, fmt.Errorf("managed sync %s: %w", row.VoucherNo, rpcErr))
			continue
		}
		if !reply.Exists {
			continue
		}
		switch reply.Status {
		case "created":
			continue
		case "paid", "fulfilled", "refunded":
			changed, syncErr := s.transitionManagedPaid(ctx, row, reply.Status, now)
			if changed {
				count++
			}
			if syncErr != nil {
				result = errors.Join(result, fmt.Errorf("managed sync %s: %w", row.VoucherNo, syncErr))
			}
		case "closed":
			switch reply.ClosedReason {
			case "timeout":
				expired, expireErr := authorityExpire(ctx, orders, row.VoucherNo)
				if expireErr != nil {
					result = errors.Join(result, fmt.Errorf("managed sync %s: %w", row.VoucherNo, expireErr))
					continue
				}
				if !expired {
					continue
				}
				changed, transErr := s.transitionManagedTimeout(ctx, row, now)
				if changed {
					count++
				}
				if transErr != nil {
					result = errors.Join(result, fmt.Errorf("managed sync %s: %w", row.VoucherNo, transErr))
				}
			case "user":
				// Explicit user closure → cancelled; retain the sold budget, no restock.
				changed, syncErr := s.transitionManagedPaid(ctx, row, "cancelled", now)
				if changed {
					count++
				}
				if syncErr != nil {
					result = errors.Join(result, fmt.Errorf("managed sync %s: %w", row.VoucherNo, syncErr))
				}
			default:
				result = errors.Join(result, fmt.Errorf("managed sync %s: unknown closure reason %q", row.VoucherNo, reply.ClosedReason))
			}
		default:
			result = errors.Join(result, fmt.Errorf("managed sync %s: unknown order state %q", row.VoucherNo, reply.Status))
		}
	}
	return count, result
}

// transitionManagedPaid moves one accepted unit from reserved to sold exactly
// once. paid→fulfilled is a no-op on the counters; a local cancelled/timeout
// snapshot never resurrects.
func (s *Store) transitionManagedPaid(ctx context.Context, row SeckillOrderRow, status string, now time.Time) (bool, error) {
	changed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Canonical lock order: goods→activity→allocation→ticket. goods_id is
		// immutable; the unlocked pre-read only establishes the order.
		var goodsID uint64
		if err := tx.Table("seckill_activities").Select("goods_id").Where("id=?", row.ActivityID).Scan(&goodsID).Error; err != nil {
			return err
		}
		if goodsID == 0 {
			return ErrNotFound
		}
		if _, err := mallsale.LockGoods(tx, []uint64{goodsID}); err != nil {
			return err
		}
		activity, err := lockActivity(tx, row.ActivityID)
		if err != nil {
			return err
		}
		if activity.PolicyVersion != mallsale.PolicyManaged || activity.AllocationID == 0 {
			return fmt.Errorf("%w: activity %d is not managed", ErrPromotionState, activity.ID)
		}
		var allocation AllocationRow
		if err := tx.Clauses(lockUpdate()).Where("id=?", activity.AllocationID).Take(&allocation).Error; err != nil {
			return err
		}
		ticket, err := lockTicket(tx, row.VoucherNo)
		if err != nil {
			return err
		}
		if ticket == nil || ticket.ActivityID != activity.ID {
			return fmt.Errorf("%w: ticket/activity mismatch", ErrPromotionState)
		}
		target := SeckillPaid
		switch status {
		case "fulfilled":
			target = SeckillFulfilled
		case "refunded", "cancelled":
			// Explicit refund or user closure → cancelled; the sold budget is retained
			// (no automatic inventory return from a refund).
			target = SeckillCancelled
		}
		switch ticket.Status {
		case SeckillPaid:
			if target == SeckillFulfilled || target == SeckillCancelled {
				// paid→fulfilled/cancelled does not move counters again.
				return s.updateManagedTicketStatus(tx, ticket, target, now, &changed)
			}
			return nil
		case SeckillFulfilled:
			if target == SeckillCancelled {
				return s.updateManagedTicketStatus(tx, ticket, target, now, &changed)
			}
			return nil
		case SeckillTimeout, SeckillCancelled:
			// A terminal local snapshot never resurrects.
			return nil
		case SeckillQueued, SeckillPendingPayment:
		default:
			return fmt.Errorf("%w: unknown ticket status %d", ErrPromotionState, ticket.Status)
		}
		// reserved→sold exactly once under the allocation version guard.
		if allocation.Reserved == 0 {
			return fmt.Errorf("%w: no reserved unit to settle", ErrPromotionState)
		}
		if allocation.Version == ^uint64(0) {
			return fmt.Errorf("%w: allocation version exhausted", ErrPromotionState)
		}
		result := tx.Model(&AllocationRow{}).Where("id=? AND version=? AND reserved>0", allocation.ID, allocation.Version).
			Updates(map[string]any{"reserved": gorm.Expr("reserved-1"), "sold": gorm.Expr("sold+1"), "version": allocation.Version + 1, "updated_at_ms": now.UnixMilli()})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("%w: paid settlement not applied", ErrPromotionState)
		}
		return s.updateManagedTicketStatus(tx, ticket, target, now, &changed)
	})
	return changed && err == nil, err
}

func (s *Store) updateManagedTicketStatus(tx *gorm.DB, ticket *SeckillOrderRow, target int8, now time.Time, changed *bool) error {
	if target <= ticket.Status {
		return nil
	}
	res := tx.Model(&SeckillOrderRow{}).Where("id=? AND status=?", ticket.ID, ticket.Status).Updates(map[string]any{"status": target, "updated_at": now})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 1 {
		*changed = true
	}
	return nil
}

var _ = mallv1.SeckillOrderStateReply{}

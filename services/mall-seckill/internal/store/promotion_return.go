package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"gorm.io/gorm"
)

// ReturnAllocationUnitTx returns exactly one closed unit to the correct pool.
// It requires a trusted timeout (closed) ticket that still owns the voucher's
// pending snapshot, plus the matching create intent. The caller holds the
// goods→activity locks and owns the transaction. A duplicate with the same
// quantity/destination is a no-op; a conflicting replay is refused.
//
// The unit's source identity is the old activity/allocation/goods/source, never
// the goods' current ActivePromotionID: a merchant may have started a new
// promotion after the accepted unit, and that pointer is not the old unit's
// authority. The goods row lock still serializes this stock write with any new
// configuration's budget deduction.
func (s *Store) ReturnAllocationUnitTx(ctx context.Context, tx *gorm.DB, allocationID uint64, voucher string, now time.Time) error {
	if tx == nil {
		return errors.New("seckill return: transaction required")
	}
	if allocationID == 0 || allocationID > maxExactID || voucher == "" || now.IsZero() {
		return errors.New("seckill return: allocation, voucher and timestamp required")
	}
	// goods_id/activity_id are immutable; read them unlocked only to establish the
	// global goods→activity→allocation lock order. Every decision uses locked rows.
	var ids struct{ ActivityID, GoodsID uint64 }
	if err := tx.WithContext(ctx).Table("mall_inventory_allocations").Select("activity_id,goods_id").Where("id=?", allocationID).Take(&ids).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("%w: allocation %d missing", ErrPromotionState, allocationID)
		}
		return err
	}
	goodsRows, err := mallsale.LockGoods(tx, []uint64{ids.GoodsID})
	if err != nil {
		return err
	}
	var activity ActivityRow
	if err := tx.Clauses(lockUpdate()).Where("id=?", ids.ActivityID).Take(&activity).Error; err != nil {
		return err
	}
	var allocation AllocationRow
	if err := tx.Clauses(lockUpdate()).Where("id=?", allocationID).Take(&allocation).Error; err != nil {
		return err
	}
	if allocation.Source != "finite_goods" && allocation.Source != "unlimited" {
		return fmt.Errorf("%w: allocation source %s", ErrPromotionState, allocation.Source)
	}
	// Source identity is the old activity/allocation/goods row, NOT the goods'
	// current pointer. A new promotion on the same goods must not block an accepted
	// old unit, and must not be treated as this unit's destination.
	if activity.PolicyVersion != 2 || activity.AllocationID != allocation.ID || activity.GoodsID != ids.GoodsID ||
		allocation.ActivityID != activity.ID || allocation.GoodsID != ids.GoodsID || goodsRows[0].ID != ids.GoodsID ||
		allocation.Source != activity.AllocationSource || allocation.Total < 1 || allocation.Total > 1000000 {
		return fmt.Errorf("%w: old activity/allocation/source identity does not match", ErrPromotionState)
	}
	ticket, err := lockTicket(tx, voucher)
	if err != nil {
		return err
	}
	if ticket == nil || ticket.ActivityID != activity.ID || ticket.Status != SeckillTimeout {
		return fmt.Errorf("%w: voucher %s is not a timeout ticket of activity %d", ErrPromotionState, voucher, activity.ID)
	}
	// The timeout closure is only authoritative when the durable create intent
	// matches the same immutable snapshot.
	var createOutbox OutboxRow
	if err := tx.Where("voucher_no=? AND kind=?", voucher, OutboxCreateOrder).Take(&createOutbox).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("%w: voucher %s has no create intent", ErrPromotionState, voucher)
		}
		return err
	}
	ev, err := DecodeOrderEvent(createOutbox.Payload)
	if err != nil || ev.Voucher != voucher || ev.ActivityID != activity.ID || ev.TenantID != ticket.TenantID {
		return fmt.Errorf("%w: create intent does not match timeout ticket", ErrPromotionState)
	}
	// A complete policy2 intent must also name the allocation it reserved; a legacy
	// intent has no managed allocation metadata and keeps the established shape.
	if ev.PolicyVersion == seckill.PolicyPromotionDeadline && ev.AllocationID != allocation.ID {
		return fmt.Errorf("%w: create intent names a foreign allocation", ErrPromotionState)
	}
	// An identical replay is a no-op and must be checked BEFORE the current-D
	// destination or the budget guard. The original ledger row is the immutable
	// identity; recomputing the destination at now could reroute a pool return to
	// ordinary_goods after D and double-return the unit.
	var existing InventoryReturnRow
	replayErr := tx.Where("allocation_id=? AND return_key=? AND kind=1", allocation.ID, voucher).Take(&existing).Error
	if replayErr == nil {
		// Validate the original immutable destination against the allocation source:
		// finite_goods may land in ordinary_goods/activity_pool; unlimited may land in
		// unlimited/activity_pool. Anything else is a damaged ledger and is refused
		// without touching stock.
		if existing.Quantity != 1 || !validReturnDestination(allocation.Source, existing.Destination) {
			return ErrPromotionReturnConflict
		}
		return nil
	}
	if !errors.Is(replayErr, gorm.ErrRecordNotFound) {
		return replayErr
	}
	// A recovery_blocked activity has a closed, untrusted gate. Returning a unit
	// now could route it to activity_pool against a gate whose stop census is not
	// settled. Refuse; the operator retries the stop and then returns the unit.
	if activity.PromotionState == mallsale.StateRecoveryBlocked {
		return fmt.Errorf("%w: activity %d recovery blocked", ErrPromotionState, activity.ID)
	}
	// Return destination is decided by the trusted activity state at now. A stopped
	// activity's durable D (earliest stop instant) closes the window even if end_at
	// is still in the future.
	deadline := activityDeadline(&activity)
	if activity.StopAtMs > 0 && activity.StopAtMs < deadline {
		deadline = activity.StopAtMs
	}
	live := activity.PromotionState == mallsale.StateActive && now.UnixMilli() < deadline
	destination := "activity_pool"
	if !live {
		if allocation.Source == "finite_goods" {
			destination = "ordinary_goods"
		} else {
			destination = "unlimited"
		}
	}
	if allocation.Reserved == 0 {
		return fmt.Errorf("%w: no reserved unit to return", ErrPromotionState)
	}
	if allocation.Version == math.MaxUint64 {
		return fmt.Errorf("%w: allocation version exhausted", ErrPromotionState)
	}
	row := InventoryReturnRow{AllocationID: allocation.ID, ReturnKey: voucher, Kind: 1, Quantity: 1, Destination: destination, Version: allocation.Version + 1, CreatedAtMs: now.UnixMilli()}
	if err := tx.Create(&row).Error; err != nil {
		return err
	}
	if live {
		// Activity pool return: reserved-1 and a durable Redis restock intent. The
		// consumer suppresses the restock if the unit's budget was terminally returned
		// after this intent was written (see ManagedRestockDecision), so a late apply
		// after Stop cannot return the same unit twice.
		result := tx.Model(&AllocationRow{}).Where("id=? AND version=? AND reserved>0", allocation.ID, allocation.Version).
			Updates(map[string]any{"reserved": gorm.Expr("reserved-1"), "version": allocation.Version + 1, "updated_at_ms": now.UnixMilli()})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("%w: pool return counter not applied", ErrPromotionState)
		}
		payload, err := json.Marshal(RestockIntent{ActivityID: activity.ID, TenantID: ticket.TenantID, Voucher: voucher})
		if err != nil {
			return err
		}
		if err := s.EnqueueOutboxTx(ctx, tx, voucher, OutboxRestock, payload, now); err != nil {
			return err
		}
		return nil
	}
	// Terminal return: the unit leaves the reserved pool and is counted in
	// allocation.returned once. Finite destinations add ordinary stock in the same
	// transaction; unlimited only records the ledger.
	result := tx.Model(&AllocationRow{}).Where("id=? AND version=? AND reserved>0", allocation.ID, allocation.Version).
		Updates(map[string]any{"reserved": gorm.Expr("reserved-1"), "returned": gorm.Expr("returned+1"), "version": allocation.Version + 1, "updated_at_ms": now.UnixMilli()})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return fmt.Errorf("%w: terminal return counter not applied", ErrPromotionState)
	}
	if destination == "ordinary_goods" {
		stock := tx.Exec("UPDATE goods SET stock=stock+1 WHERE id=?", activity.GoodsID)
		if stock.Error != nil {
			return stock.Error
		}
		if stock.RowsAffected != 1 {
			return fmt.Errorf("%w: terminal return stock not applied", ErrPromotionState)
		}
	}
	return nil
}

// RestockDecision tells the restock worker whether a pending Redis restock must
// be suppressed. Managed activities suppress restock when the unit's budget was
// already terminally returned (a kind1 terminal return or the kind2 stop return),
// so a delayed intent cannot return the same unit twice. Legacy activities are
// never managed and keep the existing restock behavior unchanged.
type RestockDecision struct {
	Managed  bool
	Suppress bool
}

// ManagedRestockDecision classifies one restock intent. It reads only SQL rows
// and the managed allocation ledger; it never mutates Redis or stock.
func (s *Store) ManagedRestockDecision(ctx context.Context, activityID uint64, voucher string, now time.Time) (RestockDecision, error) {
	if activityID == 0 || activityID > maxExactID || voucher == "" || now.IsZero() {
		return RestockDecision{}, errors.New("seckill restock decision: identity and timestamp required")
	}
	var activity ActivityRow
	err := s.db.WithContext(ctx).Where("id=?", activityID).Take(&activity).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return RestockDecision{}, nil
	}
	if err != nil {
		return RestockDecision{}, err
	}
	if activity.PolicyVersion != 2 || activity.AllocationID == 0 {
		return RestockDecision{}, nil
	}
	decision := RestockDecision{Managed: true}
	// A recovery_blocked activity has a closed, untrusted gate: never restock Redis
	// while its stop census is unsettled.
	if activity.PromotionState == mallsale.StateRecoveryBlocked {
		decision.Suppress = true
		return decision, nil
	}
	var allocation AllocationRow
	if err := s.db.WithContext(ctx).Where("id=?", activity.AllocationID).Take(&allocation).Error; err != nil {
		return RestockDecision{}, err
	}
	var terminal InventoryReturnRow
	err = s.db.WithContext(ctx).Where("allocation_id=? AND return_key=? AND kind=1", allocation.ID, voucher).Take(&terminal).Error
	if err == nil && (terminal.Destination == "ordinary_goods" || terminal.Destination == "unlimited") {
		decision.Suppress = true
		return decision, nil
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return RestockDecision{}, err
	}
	var stop InventoryReturnRow
	err = s.db.WithContext(ctx).Where("allocation_id=? AND return_key=? AND kind=2", allocation.ID, StopReturnKey(activity.ID)).Take(&stop).Error
	if err == nil {
		// A stop already returned all unconsumed budget; the unit is settled.
		decision.Suppress = true
		return decision, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return RestockDecision{}, err
	}
	return decision, nil
}

func lockTicket(tx *gorm.DB, voucher string) (*SeckillOrderRow, error) {
	var row SeckillOrderRow
	err := tx.Clauses(lockUpdate()).Where("voucher_no=?", voucher).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func activityDeadline(a *ActivityRow) int64 {
	deadline := a.EndAt.UnixMilli()
	if a.StopAtMs > 0 && a.StopAtMs < deadline {
		deadline = a.StopAtMs
	}
	return deadline
}

// StopReturnKey is the single terminal stop-return identity of an activity.
func StopReturnKey(activityID uint64) string { return "stop:" + strconv.FormatUint(activityID, 10) }

// validReturnDestination ties a return destination to the allocation source so a
// damaged ledger (e.g. a finite_goods unit "returned" to unlimited) is refused.
func validReturnDestination(source, destination string) bool {
	switch source {
	case "finite_goods":
		return destination == "ordinary_goods" || destination == "activity_pool"
	case "unlimited":
		return destination == "unlimited" || destination == "activity_pool"
	default:
		return false
	}
}

var _ = seckill.RestockKey

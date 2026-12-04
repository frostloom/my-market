package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

var (
	// ErrPendingMissing rejects a resolve-conflict request whose voucher has no
	// live pending reservation: nothing to compensate.
	ErrPendingMissing = errors.New("seckill conflict: no pending reservation for voucher")
	// ErrConflictAmbiguous rejects a request that cannot prove the reservation is
	// a deterministic, unrecoverable BuyerConflict. No mutation happens.
	ErrConflictAmbiguous = errors.New("seckill conflict: reservation is not a proven deterministic buyer conflict")
)

// CompensationIntent is the durable, auditable authorization for undoing one
// BuyerConflict reservation. PendingEvent holds the exact pending Hash value so
// the worker can compare-and-delete it; identity fields are repeated so the
// payload is self-describing for reconciliation. It is additive: kind=3 in
// seckill_outbox, never a fulfillment task and never a timeout restock.
type CompensationIntent struct {
	ActivityID   uint64 `json:"activity_id"`
	TenantID     uint64 `json:"tenant_id"`
	Voucher      string `json:"voucher"`
	PendingEvent string `json:"pending_event"`
}

// ResolveResult is the operator-visible outcome of resolve-conflict.
type ResolveResult struct {
	ActivityID uint64 `json:"activity_id"`
	Voucher    string `json:"voucher"`
	TenantID   uint64 `json:"tenant_id"`
	IntentID   uint64 `json:"intent_id"`
	IntentDone bool   `json:"intent_done"`
}

// ResolveConflict is the only explicit, auditable recovery path for a
// deterministic BuyerConflict: the buyer already owns a durable ticket for this
// activity/tenant, so the new reservation can never be persisted and would keep
// the activity's End blocked forever. It never releases stock itself. It first
// proves every condition, then records a durable idempotent compensation intent
// (outbox kind=3); the consumer worker performs the single Redis apply. Any
// missing/ambiguous fact is refused with no mutation. A replay with the same
// original snapshot is a no-op; a different snapshot is a payload conflict.
func (s *Store) ResolveConflict(ctx context.Context, rdb redis.Cmdable, activityID uint64, voucher string, now time.Time) (*ResolveResult, error) {
	if activityID == 0 || activityID > maxExactID || NilClient(rdb) || now.IsZero() {
		return nil, errors.New("seckill conflict: activity id, Redis and timestamp required")
	}
	raw, err := rdb.HGet(ctx, seckill.PendingKey(activityID), voucher).Result()
	if errors.Is(err, redis.Nil) {
		return nil, fmt.Errorf("%w: activity=%d voucher=%s", ErrPendingMissing, activityID, voucher)
	}
	if err != nil {
		return nil, err
	}
	ev, err := DecodeOrderEvent([]byte(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: pending snapshot: %v", ErrConflictAmbiguous, err)
	}
	if ev.Voucher != voucher || ev.ActivityID != activityID {
		return nil, fmt.Errorf("%w: pending snapshot does not match activity/voucher", ErrConflictAmbiguous)
	}
	// The buyer mark must still point at this voucher. If it does not, the live
	// reservation already belongs to someone/something else and compensating
	// this snapshot could return a unit that is not ours. The worker's Lua
	// re-checks this at apply time; refusing here keeps the intent table clean.
	owner, err := rdb.HGet(ctx, seckill.BuyerKey(activityID), strconv.FormatUint(ev.TenantID, 10)).Result()
	if errors.Is(err, redis.Nil) || (err == nil && owner != voucher) {
		return nil, fmt.Errorf("%w: buyer mark does not point at this voucher", ErrConflictAmbiguous)
	}
	if err != nil {
		return nil, err
	}
	intent := CompensationIntent{ActivityID: ev.ActivityID, TenantID: ev.TenantID, Voucher: ev.Voucher, PendingEvent: raw}
	payload, err := json.Marshal(intent)
	if err != nil {
		return nil, err
	}
	var result ResolveResult
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// No ticket and no durable create intent for this voucher: otherwise the
		// reservation may still become an order and must not be compensated.
		var ticket SeckillOrderRow
		err := tx.Where("voucher_no = ?", voucher).First(&ticket).Error
		if err == nil {
			return fmt.Errorf("%w: voucher already has a ticket", ErrConflictAmbiguous)
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		var creates int64
		if err := tx.Model(&OutboxRow{}).Where("voucher_no = ? AND kind = ?", voucher, OutboxCreateOrder).Count(&creates).Error; err != nil {
			return err
		}
		if creates != 0 {
			return fmt.Errorf("%w: voucher has a durable create-order intent", ErrConflictAmbiguous)
		}
		// A durable different-voucher ticket for the same activity/tenant is the
		// proof that this reservation lost the lifetime-uniqueness race.
		var other SeckillOrderRow
		err = tx.Where("activity_id = ? AND tenant_id = ? AND voucher_no <> ?", activityID, ev.TenantID, voucher).First(&other).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("%w: no durable conflicting ticket for activity/tenant", ErrConflictAmbiguous)
		}
		if err != nil {
			return err
		}
		if err := s.EnqueueOutboxTx(ctx, tx, voucher, OutboxCompensate, payload, now); err != nil {
			return err
		}
		var row OutboxRow
		if err := tx.Where("voucher_no = ? AND kind = ?", voucher, OutboxCompensate).First(&row).Error; err != nil {
			return err
		}
		result = ResolveResult{ActivityID: activityID, Voucher: voucher, TenantID: ev.TenantID, IntentID: row.ID, IntentDone: row.Status == 2}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

// UnfinishedCompensations returns the vouchers in the batch that have a pending
// or quarantined compensation intent. Republish must skip them: re-sending an
// event that an operator is unwinding would race the compare-delete, while the
// durable intent is the only thing allowed to decide that reservation's fate.
func (s *Store) UnfinishedCompensations(ctx context.Context, vouchers []string) (map[string]bool, error) {
	result := make(map[string]bool)
	if len(vouchers) == 0 {
		return result, nil
	}
	var rows []OutboxRow
	if err := s.db.WithContext(ctx).Select("voucher_no").Where("kind=? AND status IN ? AND voucher_no IN ?", OutboxCompensate, []int8{1, 3}, vouchers).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		result[row.VoucherNo] = true
	}
	return result, nil
}

// DecodeCompensation validates one stored compensation intent without touching
// Redis. The embedded pending event must decode to the same immutable snapshot.
// A malformed row reports ErrInvalidEvent so the worker can quarantine it.
func DecodeCompensation(row OutboxRow) (CompensationIntent, error) {
	var intent CompensationIntent
	if err := json.Unmarshal(row.Payload, &intent); err != nil {
		return intent, fmt.Errorf("%w: compensation JSON: %v", ErrInvalidEvent, err)
	}
	if intent.ActivityID == 0 || intent.ActivityID > maxExactID || intent.TenantID == 0 || intent.TenantID > maxExactID || intent.Voucher == "" || intent.PendingEvent == "" {
		return intent, fmt.Errorf("%w: compensation identity", ErrInvalidEvent)
	}
	if intent.Voucher != row.VoucherNo {
		return intent, fmt.Errorf("%w: compensation voucher does not match outbox row", ErrInvalidEvent)
	}
	ev, err := DecodeOrderEvent([]byte(intent.PendingEvent))
	if err != nil {
		return intent, err
	}
	if ev.Voucher != intent.Voucher || ev.ActivityID != intent.ActivityID || ev.TenantID != intent.TenantID {
		return intent, fmt.Errorf("%w: compensation pending event does not match intent identity", ErrInvalidEvent)
	}
	return intent, nil
}

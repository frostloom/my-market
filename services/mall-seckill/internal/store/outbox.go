package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type OutboxKind int8

const (
	OutboxCreateOrder OutboxKind = 1
	OutboxRestock     OutboxKind = 2
	// OutboxCompensate releases a reservation that can never be persisted
	// (deterministic BuyerConflict). It is created only by the explicit operator
	// resolve-conflict path after validating the original pending event, a
	// durable different-voucher ticket for the same activity/tenant, and the
	// absence of any order for the conflicting voucher. It is never produced by
	// a publish error and is distinct from the timeout restock path.
	OutboxCompensate OutboxKind = 3
)

type OutboxRow struct {
	ID         uint64
	VoucherNo  string
	Kind       OutboxKind
	Payload    []byte
	Status     int8
	RetryCount int
	NextRunAt  time.Time
}

func (OutboxRow) TableName() string { return "seckill_outbox" }

// EnqueueOutboxTx participates in the caller's transaction. The no-op duplicate
// write locks the intent; JSON comparison uses MySQL's normalized JSON equality,
// preserving object-order/whitespace idempotency without losing numeric precision.
// Callers must propagate its error so a conflicting transaction is rolled back.
func (s *Store) EnqueueOutboxTx(ctx context.Context, tx *gorm.DB, voucher string, kind OutboxKind, payload []byte, now time.Time) error {
	if tx == nil {
		return errors.New("seckill outbox: transaction is required")
	}
	if kind != OutboxCreateOrder && kind != OutboxRestock && kind != OutboxCompensate {
		return fmt.Errorf("seckill outbox: invalid kind %d", kind)
	}
	db := tx.WithContext(ctx)
	if err := db.Exec(`INSERT INTO seckill_outbox (voucher_no,kind,payload,next_run_at) VALUES (?,?,?,?) ON DUPLICATE KEY UPDATE id=id`, voucher, kind, string(payload), now).Error; err != nil {
		return err
	}
	var matches int
	// The INSERT holds the row lock until caller commit/rollback, including duplicates.
	if err := db.Raw(`SELECT payload = CAST(? AS JSON) FROM seckill_outbox WHERE voucher_no=? AND kind=? FOR UPDATE`, string(payload), voucher, kind).Scan(&matches).Error; err != nil {
		return err
	}
	if matches != 1 {
		return ErrOutboxPayloadConflict
	}
	return nil
}

// CountPendingOutbox counts outbox rows of an activity that still need work:
// pending retries (1) and quarantined failures (3). Done rows (2) are excluded.
// The activity id is read from the committed JSON payload, so rows enqueued for
// other activities never block an End.
func (s *Store) CountPendingOutbox(ctx context.Context, activityID uint64) (int64, error) {
	if activityID == 0 {
		return 0, errors.New("seckill outbox: activity id must be positive")
	}
	var count int64
	err := s.walkOutbox(ctx, true, func(rows []OutboxRow) error {
		for _, row := range rows {
			id, err := payloadActivity(row.Payload)
			if err != nil {
				return fmt.Errorf("outbox %d: cannot safely attribute unfinished intent: %w", row.ID, err)
			}
			if id == activityID {
				count++
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

func (s *Store) PullOutbox(ctx context.Context, kind OutboxKind, now time.Time, limit int) ([]OutboxRow, error) {
	if limit <= 0 {
		return nil, errors.New("seckill outbox: limit must be positive")
	}
	rows := make([]OutboxRow, 0)
	order := "id ASC"
	q := s.db.WithContext(ctx).Where("kind = ? AND status = 1 AND next_run_at <= ?", kind, now)
	if kind == OutboxCreateOrder {
		order = "next_run_at ASC, id ASC"
		// A policy2 create intent belongs to the managed loop: the legacy loop must
		// never claim/defer/fail it. Exclude it by the committed JSON policy marker.
		q = q.Where("COALESCE(JSON_UNQUOTE(JSON_EXTRACT(payload,'$.policy_version')),'') <> '2'")
	}
	err := q.Order(order).Limit(limit).Find(&rows).Error
	return rows, err
}

// WithPendingOutbox serializes one intent across processes using a current row
// read under FOR UPDATE. Callers must use the supplied transaction-bound Store
// for every local update and validate the fresh row, not the earlier Pull snapshot.
// A terminal or newly rescheduled row is skipped before any external action.
// Callback errors roll back local writes; successful backoff/failure writes must
// return nil here and report their action error after this transaction commits.
// External actions remain idempotent and bounded by their caller's context. A
// crash releases ownership when MySQL detects connection loss, not necessarily
// immediately when a remote action's five-second deadline elapses.
func (s *Store) WithPendingOutbox(ctx context.Context, candidate OutboxRow, now time.Time, work func(context.Context, *Store, OutboxRow) error) error {
	if candidate.ID == 0 || work == nil {
		return errors.New("seckill outbox: candidate and callback required")
	}
	// This budget includes waiting for ownership and the action/state transition;
	// the callback receives this same context, not an unbounded parent context.
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row OutboxRow
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, candidate.ID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if row.Kind != candidate.Kind || row.VoucherNo != candidate.VoucherNo {
			return ErrOutboxState
		}
		if row.Status != 1 || row.NextRunAt.After(now) {
			return nil
		}
		return work(ctx, &Store{db: tx}, row)
	})
}

// DeferCreateIntentNotReady moves a staged-policy block out of the current due
// page, without spending dependency retry budget or making business progress.
// Call through WithPendingOutbox's transaction-bound Store and fresh row; retain
// its state/schedule guard so a stale executor cannot overwrite a later deferral.
func (s *Store) DeferCreateIntentNotReady(ctx context.Context, row OutboxRow, now time.Time, cause error) error {
	if row.ID == 0 || row.VoucherNo == "" || row.Kind != OutboxCreateOrder || row.Status != 1 || row.RetryCount < 0 || now.IsZero() || row.NextRunAt.After(now) || cause == nil {
		return ErrOutboxState
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	message := []rune(cause.Error())
	if len(message) > 512 {
		message = message[:512]
	}
	result := s.db.WithContext(ctx).Model(&OutboxRow{}).Where("id=? AND voucher_no=? AND kind=? AND status=1 AND retry_count=? AND next_run_at=?", row.ID, row.VoucherNo, OutboxCreateOrder, row.RetryCount, row.NextRunAt).
		Updates(map[string]any{"next_run_at": now.Add(30 * time.Second), "last_error": string(message)})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrOutboxState
	}
	return nil
}

// MarkOutboxDone is idempotent for already done rows, but never promotes failures.
func (s *Store) MarkOutboxDone(ctx context.Context, id uint64) error {
	result := s.db.WithContext(ctx).Model(&OutboxRow{}).Where("id = ? AND status = 1", id).Update("status", int8(2))
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected > 0 {
		return nil
	}
	var row OutboxRow
	err := s.db.WithContext(ctx).First(&row, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if row.Status == 2 {
		return nil
	}
	return ErrOutboxState
}

// FailOutbox quarantines invalid payloads immediately, without reviving a done
// row or overwriting a concurrent retry. The caller must observe guard/SQL errors.
func (s *Store) FailOutbox(ctx context.Context, row OutboxRow, cause error) error {
	if cause == nil {
		return errors.New("seckill outbox: failure cause is required")
	}
	message := []rune(cause.Error())
	if len(message) > 512 {
		message = message[:512]
	}
	result := s.db.WithContext(ctx).Model(&OutboxRow{}).Where("id = ? AND status = 1 AND retry_count = ?", row.ID, row.RetryCount).
		Updates(map[string]any{"status": int8(3), "last_error": string(message)})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrOutboxState
	}
	return nil
}

// CreateIntentDone reports whether the durable create-order intent for a voucher
// has already been applied (outbox status 2). A persisted ticket alone does not
// mean mall_orders exists: the outbox worker creates it, so the API must not
// advertise pending_payment before this returns true. Missing rows are "not yet
// done", not an error; SQL failures stay observable.
func (s *Store) CreateIntentDone(ctx context.Context, voucher string) (bool, error) {
	if voucher == "" {
		return false, errors.New("seckill outbox: voucher required")
	}
	var row OutboxRow
	err := s.db.WithContext(ctx).Select("id").Where("voucher_no=? AND kind=? AND status=2", voucher, OutboxCreateOrder).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// CountUnfinishedOutbox includes pending and quarantined create-order intents.
func (s *Store) CountUnfinishedOutbox(ctx context.Context, kind OutboxKind) (int64, error) {
	var count int64
	err := s.db.WithContext(ctx).Model(&OutboxRow{}).Where("kind = ? AND status IN ?", kind, []int8{1, 3}).Count(&count).Error
	return count, err
}

// BackoffOutbox uses the observed retry count as an optimistic guard. Stale
// failures cannot overwrite another retry, reopen done rows, or revive failures.
func (s *Store) BackoffOutbox(ctx context.Context, row OutboxRow, cause error) error {
	if cause == nil {
		return errors.New("seckill outbox: backoff cause is required")
	}
	if row.RetryCount < 0 || row.RetryCount >= 5 {
		return ErrOutboxState
	}
	retry := row.RetryCount + 1
	status := int8(1)
	if retry >= 5 {
		status = 3
	}
	message := []rune(cause.Error())
	if len(message) > 512 {
		message = message[:512]
	}
	result := s.db.WithContext(ctx).Model(&OutboxRow{}).Where("id = ? AND status = 1 AND retry_count = ?", row.ID, row.RetryCount).Updates(map[string]any{
		"retry_count": retry, "status": status, "last_error": string(message), "next_run_at": time.Now().Add(time.Duration(1<<retry) * time.Second),
	})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrOutboxState
	}
	return nil
}

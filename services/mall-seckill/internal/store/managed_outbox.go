package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"gorm.io/gorm"
)

// isGoodsNotFound reports only the typed missing-goods error from mallsale.
// Lock/deadlock/timeout/context/connection errors are retryable and excluded.
func isGoodsNotFound(err error) bool {
	var me *mallerr.Error
	return errors.As(err, &me) && me.Code == mallerr.CodeGoodsNotFound
}

var (
	// ErrManagedPayloadConflict is a deterministic, non-retryable create-intent
	// corruption: the immutable payload cannot authorize an authority call. The
	// row is durably failed with its original raw payload retained.
	ErrManagedPayloadConflict = errors.New("seckill outbox: managed create payload conflicts with accepted source")
	// ErrManagedNotReady reports an incomplete/dependency-missing managed intent.
	// The row stays pending and visible; nothing is fabricated or failed.
	ErrManagedNotReady = errors.New("seckill outbox: managed create intent is not ready")
	// ErrManagedDisabled rejects the managed worker path while the explicit
	// deployment switch is off. It is never a silent legacy fallback.
	ErrManagedDisabled = errors.New("seckill outbox: managed tasks are disabled")
)

const (
	managedLease      = 30 * time.Second
	managedNotReady   = 30 * time.Second
	managedBackoffMax = 5 * time.Minute
)

// ManagedOutboxRow is the managed create-lease projection. Legacy OutboxRow and
// its explicit INSERT/SELECT shapes stay untouched so old schemas keep working.
type ManagedOutboxRow struct {
	ID                 uint64
	VoucherNo          string
	Payload            []byte
	Status             int8
	NextRunAt          time.Time
	Generation         uint64
	LeaseOwner         string
	LeaseUntil         int64
	DependencyAttempts uint64
}

// ManagedCreateReceipt is the durable claim fence. It carries the original raw
// payload and owner/generation so only the holder can finish.
type ManagedCreateReceipt struct {
	ID         uint64
	Voucher    string
	Owner      string
	Generation uint64
	Payload    []byte
	Event      seckill.OrderEvent
}

// PullManagedCreate selects due pending managed create intents whose lease is
// free. The policy2 filter is read from the committed JSON, so legacy rows are
// never pulled into the managed path.
func (s *Store) PullManagedCreate(ctx context.Context, now time.Time, limit int) ([]ManagedOutboxRow, error) {
	if limit <= 0 || limit > 100 {
		return nil, errors.New("seckill managed outbox: limit must be 1..100")
	}
	if now.IsZero() {
		return nil, errors.New("seckill managed outbox: timestamp required")
	}
	rows := make([]ManagedOutboxRow, 0)
	err := s.db.WithContext(ctx).Raw(`SELECT id,voucher_no,payload,status,next_run_at,generation,lease_owner,lease_until,dependency_attempts
FROM seckill_outbox
WHERE kind=? AND status=1 AND next_run_at<=? AND lease_until<=?
  AND CAST(JSON_UNQUOTE(JSON_EXTRACT(payload,'$.policy_version')) AS UNSIGNED)=?
ORDER BY next_run_at ASC, id ASC LIMIT ?`, OutboxCreateOrder, now, now.UnixMilli(), seckill.PolicyPromotionDeadline, limit).Scan(&rows).Error
	return rows, err
}

// ClaimManagedCreate validates one accepted source under the canonical
// goods→activity→allocation→ticket→outbox lock order and takes a 30s lease. The
// transaction commits before any authority RPC; no counter/stock moves here.
// A nil receipt with a nil error means the intent is already resolved by the
// ticket's authoritative state and needs no authority call.
func (s *Store) ClaimManagedCreate(ctx context.Context, candidate ManagedOutboxRow, now time.Time) (*ManagedCreateReceipt, error) {
	if candidate.ID == 0 || candidate.VoucherNo == "" || now.IsZero() || now.UnixMilli() <= 0 {
		return nil, errors.New("seckill managed outbox: candidate and timestamp required")
	}
	// Unlocked pre-read only locates immutable anchors and rejects raw corruption
	// before any lock is taken.
	ev, err := decodeManagedPayload(candidate.Payload, candidate.VoucherNo)
	if err != nil {
		// Sample a fresh validated clock so a not-ready deferral/backoff is measured
		// from real time, not a stale caller now.
		fresh, clockErr := s.managedNowValid()
		if clockErr != nil {
			return nil, clockErr
		}
		if errors.Is(err, ErrManagedNotReady) {
			return nil, s.deferManagedNotReady(ctx, candidate, fresh, err)
		}
		return nil, s.failManagedCreate(ctx, candidate, fresh, err)
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	var receipt *ManagedCreateReceipt
	var conflict, notReady error
	resolved := false
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Sample the fresh business clock before source validation so the acceptance
		// window check uses real time after any pre-read, not a stale caller now.
		fresh, clockErr := s.managedNowValid()
		if clockErr != nil {
			return clockErr
		}
		now = fresh
		state, validateErr := s.validateManagedSourceLocked(ctx, tx, ev, now)
		if validateErr != nil {
			switch {
			case errors.Is(validateErr, ErrManagedNotReady):
				notReady = validateErr
				return nil
			case errors.Is(validateErr, ErrManagedPayloadConflict):
				conflict = validateErr
				return nil
			default:
				// Any other error (deadlock, lock-wait timeout, caller-context expiry,
				// connection/SQL failure) is retryable. Propagate it raw so Claim never
				// durably fails a valid accepted intent.
				return validateErr
			}
		}
		if state == managedSourceResolved {
			resolved = true
			return s.markManagedCreateDoneTx(tx, candidate.ID, candidate.VoucherNo, candidate.Generation, now)
		}
		// Outbox is locked last, after goods→activity→allocation→ticket.
		var row ManagedOutboxRow
		if err := tx.Raw(`SELECT id,voucher_no,payload,status,next_run_at,generation,lease_owner,lease_until,dependency_attempts
FROM seckill_outbox WHERE id=? AND kind=? FOR UPDATE`, candidate.ID, OutboxCreateOrder).Scan(&row).Error; err != nil {
			return err
		}
		if row.ID == 0 {
			return ErrNotFound
		}
		// The locked raw must equal the pre-read snapshot; a concurrent rewrite is a
		// conflict, never a silent re-interpretation.
		if row.VoucherNo != candidate.VoucherNo || string(row.Payload) != string(candidate.Payload) {
			conflict = fmt.Errorf("%w: locked payload drifted", ErrManagedPayloadConflict)
			return nil
		}
		// Re-sample the business clock AFTER the SQL lock waits. A long lock wait must
		// not grant a lease that is already partly (or wholly) expired.
		fresh, clockErr = s.managedNowValid()
		if clockErr != nil {
			return clockErr
		}
		// Claim guards use the fresh locked row, not the earlier pull snapshot.
		if row.Status != 1 || row.NextRunAt.After(fresh) || row.LeaseUntil > fresh.UnixMilli() {
			return ErrOutboxState
		}
		if row.Generation != candidate.Generation || row.Generation == math.MaxUint64 || row.DependencyAttempts == math.MaxUint64 {
			return ErrOutboxState
		}
		owner, ownerErr := randomOwner()
		if ownerErr != nil {
			return ownerErr
		}
		generation := row.Generation + 1
		result := tx.Exec(`UPDATE seckill_outbox SET generation=?,lease_owner=?,lease_until=?,dependency_attempts=dependency_attempts+1
WHERE id=? AND kind=? AND status=1 AND generation=? AND lease_until<=?`,
			generation, owner, fresh.Add(managedLease).UnixMilli(), row.ID, OutboxCreateOrder, row.Generation, fresh.UnixMilli())
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrOutboxState
		}
		receipt = &ManagedCreateReceipt{ID: row.ID, Voucher: row.VoucherNo, Owner: owner, Generation: generation, Payload: append([]byte(nil), row.Payload...), Event: ev}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if notReady != nil {
		return nil, s.deferManagedNotReady(ctx, candidate, now, notReady)
	}
	if conflict != nil {
		return nil, s.failManagedCreate(ctx, candidate, now, conflict)
	}
	if resolved {
		return nil, nil
	}
	if receipt == nil {
		return nil, ErrOutboxState
	}
	return receipt, nil
}

// decodeManagedPayload strictly decodes a policy2 snapshot: duplicates and
// unknown top-level fields are rejected before the typed decode can erase them.
func decodeManagedPayload(payload []byte, voucher string) (seckill.OrderEvent, error) {
	var ev seckill.OrderEvent
	if len(payload) == 0 {
		return ev, fmt.Errorf("%w: empty payload", ErrManagedPayloadConflict)
	}
	duplicate, err := seckill.HasDuplicateTopLevelKeys(payload)
	if err != nil {
		return ev, fmt.Errorf("%w: JSON object: %v", ErrManagedPayloadConflict, err)
	}
	if duplicate {
		return ev, fmt.Errorf("%w: duplicate top-level key", ErrManagedPayloadConflict)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return ev, fmt.Errorf("%w: JSON: %v", ErrManagedPayloadConflict, err)
	}
	if err := seckill.ValidatePolicy2Fields(fields); err != nil {
		return ev, fmt.Errorf("%w: %v", ErrManagedPayloadConflict, err)
	}
	// A complete policy2 identity with a missing/null window is a not-ready source
	// (the fields may arrive with a repaired raw), not a durable poison. Any other
	// decode failure is a deterministic conflict.
	if task6b2bIncompleteWindow(fields) {
		return ev, fmt.Errorf("%w: policy2 start/end window incomplete", ErrManagedNotReady)
	}
	ev, err = DecodeOrderEvent(payload)
	if err != nil {
		return ev, fmt.Errorf("%w: %v", ErrManagedPayloadConflict, err)
	}
	if ev.Voucher != voucher {
		return ev, fmt.Errorf("%w: payload voucher mismatch", ErrManagedPayloadConflict)
	}
	if ev.PolicyVersion != seckill.PolicyPromotionDeadline {
		return ev, fmt.Errorf("%w: policy%d on managed path", ErrManagedPayloadConflict, ev.PolicyVersion)
	}
	return ev, nil
}

// task6b2bIncompleteWindow reports a policy2 snapshot whose frozen start/end
// window is absent or null. Such a source is deferred, never failed.
func task6b2bIncompleteWindow(fields map[string]json.RawMessage) bool {
	policy, ok := fields["policy_version"]
	if !ok {
		return false
	}
	var pv uint32
	if json.Unmarshal(policy, &pv) != nil || pv != seckill.PolicyPromotionDeadline {
		return false
	}
	for _, key := range []string{"start_at_ms", "end_at_ms"} {
		raw, ok := fields[key]
		if !ok || string(raw) == "null" {
			return true
		}
	}
	return false
}

// managedSourceState classifies the locked source before a lease is taken.
type managedSourceState int

const (
	managedSourceClaimable managedSourceState = iota + 1
	// managedSourceResolved means the ticket has already advanced past creation
	// (paid/fulfilled/timeout/cancelled), so the order authority call is moot.
	managedSourceResolved
)

// validateManagedSourceLocked checks the fresh payload against the locked
// goods→activity→allocation→ticket rows and the frozen prepare intent. It returns
// ErrManagedNotReady for missing dependencies and ErrManagedPayloadConflict for
// deterministic contradictions. The outbox row is intentionally not locked here.
func (s *Store) validateManagedSourceLocked(ctx context.Context, tx *gorm.DB, ev seckill.OrderEvent, now time.Time) (managedSourceState, error) {
	goodsRows, err := mallsale.LockGoods(tx, []uint64{ev.GoodsID})
	if err != nil {
		// Only a typed missing-goods error is a permanent source conflict. A
		// deadlock (1213), lock-wait timeout (1205), caller-context deadline or any
		// other connection/SQL error is retryable and must NOT durably fail a valid
		// accepted intent.
		if isGoodsNotFound(err) {
			return 0, fmt.Errorf("%w: goods %d: %v", ErrManagedPayloadConflict, ev.GoodsID, err)
		}
		return 0, err
	}
	activity, err := lockActivity(tx, ev.ActivityID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return 0, fmt.Errorf("%w: activity %d missing", ErrManagedPayloadConflict, ev.ActivityID)
		}
		return 0, err
	}
	if activity.PolicyVersion != mallsale.PolicyManaged || activity.AllocationID == 0 {
		return 0, fmt.Errorf("%w: activity %d is not managed", ErrManagedPayloadConflict, ev.ActivityID)
	}
	var allocation AllocationRow
	if err := tx.Clauses(lockUpdate()).Where("id=?", activity.AllocationID).Take(&allocation).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, fmt.Errorf("%w: allocation %d missing", ErrManagedPayloadConflict, activity.AllocationID)
		}
		return 0, err
	}
	ticket, err := lockTicket(tx, ev.Voucher)
	if err != nil {
		return 0, err
	}
	if ticket == nil || ticket.ActivityID != ev.ActivityID || ticket.TenantID != ev.TenantID {
		return 0, fmt.Errorf("%w: ticket does not match accepted source", ErrManagedPayloadConflict)
	}
	if goodsRows[0].ID != ev.GoodsID || activity.GoodsID != ev.GoodsID || allocation.GoodsID != ev.GoodsID || allocation.ActivityID != activity.ID {
		return 0, fmt.Errorf("%w: goods/activity/allocation identity", ErrManagedPayloadConflict)
	}
	if (allocation.Source != "finite_goods" && allocation.Source != "unlimited") || allocation.Source != activity.AllocationSource {
		return 0, fmt.Errorf("%w: allocation source", ErrManagedPayloadConflict)
	}
	if allocation.Total < 1 || allocation.Total > 1000000 {
		return 0, fmt.Errorf("%w: allocation total", ErrManagedPayloadConflict)
	}
	// The frozen prepare intent is the only source anchor; a missing intent is a
	// dependency/not-ready state, not a reason to fabricate fields.
	intent, found, err := loadPrepareIntent(ctx, tx, activity.ID, ev.PromotionVersion, false)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, fmt.Errorf("%w: prepare intent %d:%d missing", ErrManagedNotReady, activity.ID, ev.PromotionVersion)
	}
	p := intent.Payload
	if p.ActivityID != ev.ActivityID || p.GoodsID != ev.GoodsID || p.AllocationID != ev.AllocationID || p.PromotionVersion != ev.PromotionVersion ||
		p.SeckillPriceCent != ev.PriceCent || p.OrdinaryPriceCent != ev.OrdinaryPriceCent || p.StartAtMs != ev.StartAtMs || p.EndAtMs != ev.EndAtMs ||
		p.ItemType != ev.ItemType || p.FaceCent != ev.FaceCent || p.BonusCent != ev.BonusCent {
		return 0, fmt.Errorf("%w: frozen prepare snapshot mismatch", ErrManagedPayloadConflict)
	}
	if activity.StartAt.UnixMilli() != ev.StartAtMs || activity.EndAt.UnixMilli() != ev.EndAtMs {
		return 0, fmt.Errorf("%w: activity window", ErrManagedPayloadConflict)
	}
	switch activity.PromotionState {
	case mallsale.StateActive, mallsale.StateStopped:
	default:
		// preparing/recovery_blocked cannot accept a create yet. This is a dependency
		// state, not a durable source conflict: the intent stays pending and visible.
		return 0, fmt.Errorf("%w: activity promotion state %d", ErrManagedNotReady, activity.PromotionState)
	}
	if activity.PromotionVersion < ev.PromotionVersion || (activity.PromotionState == mallsale.StateActive && activity.PromotionVersion != ev.PromotionVersion) {
		return 0, fmt.Errorf("%w: activity promotion version", ErrManagedPayloadConflict)
	}
	// The accepted instant must lie inside [start, D) where D is the SQL deadline
	// at claim time. A stopped activity keeps its frozen D, never a new window.
	D := activity.EndAt.UnixMilli()
	if activity.StopAtMs > 0 && activity.StopAtMs < D {
		D = activity.StopAtMs
	}
	if ev.CreatedAtMs < ev.StartAtMs || ev.CreatedAtMs >= D {
		return 0, fmt.Errorf("%w: acceptance outside the frozen window", ErrManagedPayloadConflict)
	}
	if now.UnixMilli() < ev.CreatedAtMs {
		// The accepted instant is Redis TIME; a host clock behind it is a retryable
		// operational delay, never a durable source conflict.
		return 0, fmt.Errorf("%w: claim clock behind accepted instant", ErrManagedNotReady)
	}
	switch ticket.Status {
	case SeckillQueued, SeckillPendingPayment:
		return managedSourceClaimable, nil
	case SeckillPaid, SeckillFulfilled, SeckillTimeout, SeckillCancelled:
		// The ticket already advanced through the order authority, so creation must
		// have committed; the intent is resolved without a redundant RPC.
		return managedSourceResolved, nil
	default:
		return 0, fmt.Errorf("%w: unknown ticket status %d", ErrManagedPayloadConflict, ticket.Status)
	}
}

// markManagedCreateDoneTx completes a resolved intent without an RPC. It is
// fenced on the pulled generation and requires no active lease, so it never
// discards another owner's in-flight claim; a lost fence is a visible no-op.
func (s *Store) markManagedCreateDoneTx(tx *gorm.DB, id uint64, voucher string, generation uint64, now time.Time) error {
	result := tx.Exec(`UPDATE seckill_outbox SET status=2,lease_owner='',lease_until=0,last_error=''
WHERE id=? AND voucher_no=? AND kind=? AND status=1 AND generation=? AND lease_until<=?`, id, voucher, OutboxCreateOrder, generation, now.UnixMilli())
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		// Another owner holds the lease or the generation advanced; do not overwrite.
		return ErrOutboxState
	}
	return nil
}

// deferManagedNotReady moves an incomplete managed source out of the current due
// page without spending the poison budget or taking a lease. It is fenced on the
// observed candidate generation/raw so a concurrent claim winner is never
// overwritten by a stale caller.
func (s *Store) deferManagedNotReady(ctx context.Context, candidate ManagedOutboxRow, now time.Time, cause error) error {
	message := []rune(cause.Error())
	if len(message) > 512 {
		message = message[:512]
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	result := s.db.WithContext(ctx).Exec(`UPDATE seckill_outbox SET next_run_at=?,last_error=?
WHERE id=? AND voucher_no=? AND kind=? AND status=1 AND generation=? AND payload=CAST(? AS JSON) AND lease_until<=?`,
		now.Add(managedNotReady), string(message), candidate.ID, candidate.VoucherNo, OutboxCreateOrder, candidate.Generation, string(candidate.Payload), now.UnixMilli())
	if result.Error != nil {
		return errors.Join(cause, result.Error)
	}
	if result.RowsAffected != 1 {
		// The row advanced under a concurrent winner (or the raw changed): the fence
		// refused the write. Report the typed stale state, not the original cause.
		return ErrOutboxState
	}
	return cause
}

// failManagedCreate durably quarantines a deterministic payload/source conflict,
// retaining the original raw payload and cause for operator recovery. It is fenced
// on the observed candidate generation/raw and requires no active lease, so a
// stale caller can never kill a claimed winner.
func (s *Store) failManagedCreate(ctx context.Context, candidate ManagedOutboxRow, now time.Time, cause error) error {
	message := []rune(cause.Error())
	if len(message) > 512 {
		message = message[:512]
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	result := s.db.WithContext(ctx).Exec("UPDATE seckill_outbox SET status=3,last_error=?,lease_owner='',lease_until=0 WHERE id=? AND voucher_no=? AND kind=? AND status=1 AND generation=? AND payload=CAST(? AS JSON) AND lease_until<=?",
		string(message), candidate.ID, candidate.VoucherNo, OutboxCreateOrder, candidate.Generation, string(candidate.Payload), now.UnixMilli())
	if result.Error != nil {
		return errors.Join(cause, result.Error)
	}
	if result.RowsAffected != 1 {
		// A concurrent executor already advanced/claimed the row. The fence refused
		// the write: report the typed stale state rather than a false quarantine.
		return ErrOutboxState
	}
	return cause
}

// FinishManagedCreate closes one claimed lease in a fresh short transaction. The
// same anchor lock order is re-acquired (goods→activity→allocation→ticket→outbox)
// without re-deciding the source; the owner/generation/lease fence is the
// completion authority. Dependency/uncertain failures stay pending with an
// increasing backoff and a separate attempt counter.
func (s *Store) FinishManagedCreate(ctx context.Context, receipt *ManagedCreateReceipt, reply *mallv1.OrderReply, rpcErr error, now time.Time) error {
	if receipt == nil || receipt.ID == 0 || receipt.Owner == "" || receipt.Voucher == "" || now.IsZero() {
		return errors.New("seckill managed outbox: receipt and timestamp required")
	}
	done := rpcErr == nil && validManagedReply(reply, receipt.Event)
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := s.lockManagedAnchors(ctx, tx, receipt.Event); err != nil {
			return err
		}
		var row ManagedOutboxRow
		err := tx.Raw(`SELECT id,voucher_no,payload,status,next_run_at,generation,lease_owner,lease_until,dependency_attempts
FROM seckill_outbox WHERE id=? AND kind=? FOR UPDATE`, receipt.ID, OutboxCreateOrder).Scan(&row).Error
		if err != nil {
			return err
		}
		if row.ID == 0 {
			return ErrNotFound
		}
		if row.VoucherNo != receipt.Voucher || row.Status != 1 || row.Generation != receipt.Generation || row.LeaseOwner != receipt.Owner {
			return ErrOutboxState
		}
		// Fresh clock after reacquiring the anchor locks; a stale provided now must
		// never let an already-expired owner complete.
		fresh, clockErr := s.managedNowValid()
		if clockErr != nil {
			return clockErr
		}
		if row.LeaseUntil <= fresh.UnixMilli() {
			return ErrOutboxState
		}
		// A committed winner must not have its raw rewritten by the finisher.
		if string(row.Payload) != string(receipt.Payload) {
			return ErrOutboxState
		}
		if done {
			result := tx.Exec(`UPDATE seckill_outbox SET status=2,lease_owner='',lease_until=0,last_error=''
WHERE id=? AND status=1 AND generation=? AND lease_owner=?`, row.ID, receipt.Generation, receipt.Owner)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return ErrOutboxState
			}
			return nil
		}
		cause := "authority outcome uncertain"
		if rpcErr != nil {
			cause = rpcErr.Error()
		}
		message := []rune(cause)
		if len(message) > 512 {
			message = message[:512]
		}
		result := tx.Exec(`UPDATE seckill_outbox SET lease_owner='',lease_until=0,next_run_at=?,last_error=?
WHERE id=? AND status=1 AND generation=? AND lease_owner=?`, fresh.Add(managedBackoff(row.DependencyAttempts)), string(message), row.ID, receipt.Generation, receipt.Owner)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrOutboxState
		}
		return nil
	})
}

// lockManagedAnchors re-acquires the canonical lock order for finish without
// re-deciding the source. A missing/foreign anchor is a visible state error.
func (s *Store) lockManagedAnchors(ctx context.Context, tx *gorm.DB, ev seckill.OrderEvent) error {
	if _, err := mallsale.LockGoods(tx, []uint64{ev.GoodsID}); err != nil {
		return fmt.Errorf("%w: goods %d: %v", ErrOutboxState, ev.GoodsID, err)
	}
	activity, err := lockActivity(tx, ev.ActivityID)
	if err != nil {
		return fmt.Errorf("%w: activity %d: %v", ErrOutboxState, ev.ActivityID, err)
	}
	var allocation AllocationRow
	if err := tx.Clauses(lockUpdate()).Where("id=?", activity.AllocationID).Take(&allocation).Error; err != nil {
		return fmt.Errorf("%w: allocation %d: %v", ErrOutboxState, activity.AllocationID, err)
	}
	if _, err := lockTicket(tx, ev.Voucher); err != nil {
		return err
	}
	return nil
}

// validManagedReply accepts only a successful create whose identity, status,
// quote amount/phase and D+30min payment deadline agree with the frozen source.
// Creation is not payment; an unknown/mismatched reply stays pending.
func validManagedReply(reply *mallv1.OrderReply, ev seckill.OrderEvent) bool {
	if reply == nil || reply.GetOrderNo() != ev.Voucher {
		return false
	}
	switch reply.GetStatus() {
	case "created", "paid", "fulfilled", "refunded", "closed":
	default:
		return false
	}
	q := reply.GetQuote()
	if q == nil || q.GetVersion() == 0 {
		return false
	}
	// The quote amount must equal both the reply amount and the phase-appropriate
	// frozen source price (promotion → seckill price, ordinary → ordinary price).
	price := ev.PriceCent
	if q.GetPhase() == "ordinary" {
		price = ev.OrdinaryPriceCent
	} else if q.GetPhase() != "promotion" {
		return false
	}
	if q.GetAmountCent() < 1 || q.GetAmountCent() != price || reply.GetAmountCent() != price {
		return false
	}
	// D is the SQL deadline at create time (min(end, stop)) and must not exceed the
	// frozen accepted end; the payment deadline is exactly D+30min.
	D := q.GetDiscountDeadlineMs()
	if D <= 0 || D > ev.EndAtMs || D < ev.StartAtMs {
		return false
	}
	if q.GetPaymentDeadlineMs() != D+quotePaymentWindowMS {
		return false
	}
	return true
}

// quotePaymentWindowMS is the fixed D+30min payment window (mirrors mall-order).
const quotePaymentWindowMS int64 = 30 * 60 * 1000

// managedBackoff grows with the attempt count, capped, and never spends the
// legacy five-attempt poison budget.
func managedBackoff(attempts uint64) time.Duration {
	if attempts >= 8 {
		return managedBackoffMax
	}
	d := time.Duration(1<<attempts) * time.Second
	if d > managedBackoffMax {
		return managedBackoffMax
	}
	return d
}

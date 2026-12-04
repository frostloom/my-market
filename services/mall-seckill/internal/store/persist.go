package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	mysqldrv "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

type PersistResult int

const (
	Persisted PersistResult = iota + 1
	AlreadyPersisted
	BuyerConflict
)

var (
	ErrInvalidEvent    = errors.New("seckill persist: invalid event")
	ErrVoucherConflict = errors.New("seckill persist: voucher immutable snapshot conflict")
	ErrStockCeiling    = errors.New("seckill persist: activity stock ceiling or missing counter")
)

const maxExactID uint64 = 1<<53 - 1
const maxCent int64 = 99999999999999

// ValidateOrderEvent validates the immutable producer contract without consulting
// mutable goods/activity snapshots. Price >= 1 matches warmup, reservation and
// authority: free seckill is unsupported by the existing payment contract.
func ValidateOrderEvent(ev seckill.OrderEvent) error {
	invalid := func(field string) error { return fmt.Errorf("%w: %s", ErrInvalidEvent, field) }
	if err := ev.ValidateVersions(); err != nil {
		// A policy2 source whose frozen window is absent/invalid is a typed not-ready
		// state (Task9 supplies it); it must stay retryable, never a durable poison.
		if errors.Is(err, seckill.ErrPolicyNotReady) {
			return err
		}
		return invalid(err.Error())
	}
	// Shared validation accepts either reservation shape so an already persisted
	// legacy M policy2 ticket stays readable/replayable. The policy-specific
	// create gates live in PersistOrder/PersistManagedOrder.
	if !seckill.ValidSeckillVoucher(ev.Voucher) {
		return invalid("voucher timestamp/sequence")
	}
	for _, id := range []uint64{ev.ActivityID, ev.TenantID, ev.GoodsID} {
		if id == 0 || id > maxExactID {
			return invalid("id")
		}
	}
	if ev.PriceCent < 1 || ev.PriceCent > maxCent || ev.FaceCent < 0 || ev.FaceCent > maxCent || ev.BonusCent < 0 || ev.BonusCent > maxCent {
		return invalid("cents")
	}
	if ev.ItemType != 1 && ev.ItemType != 2 {
		return invalid("item_type")
	}
	if ev.ItemType == 2 && (ev.FaceCent > maxCent-ev.BonusCent || (ev.FaceCent == 0 && ev.BonusCent == 0)) {
		return invalid("credit total")
	}
	// Positive Unix milliseconds within MySQL DATETIME(3)'s representable range.
	if ev.CreatedAtMs <= 0 || ev.CreatedAtMs > 253402300799999 {
		return invalid("created_ms")
	}
	return nil
}

// ValidatePersistVoucher is the policy-specific create gate shared by the legacy
// and managed persistence entry points: policy0/1 require a legacy M voucher and
// policy2 requires a managed S voucher. Immutable read/replay validation keeps
// using ValidateOrderEvent's wider shape so historical records still load.
func ValidatePersistVoucher(ev seckill.OrderEvent) error {
	invalid := func(field string) error { return fmt.Errorf("%w: %s", ErrInvalidEvent, field) }
	if err := ValidateOrderEvent(ev); err != nil {
		return err
	}
	if ev.PolicyVersion == seckill.PolicyPromotionDeadline {
		if !seckill.ValidManagedVoucher(ev.Voucher) {
			return invalid("managed voucher timestamp/sequence")
		}
		return nil
	}
	if !seckill.ValidLegacyVoucher(ev.Voucher) {
		return invalid("legacy voucher timestamp/sequence")
	}
	return nil
}

// DecodeOrderEvent requires all nine fields, including zero-valued face/bonus.
// Missing/null fields must not become an accidental different immutable snapshot.
// An explicitly versioned policy2 raw additionally runs the strict duplicate-key
// and unknown-field protocol BEFORE the typed decode, so a duplicate/unknown
// top-level key can never be silently collapsed into a different accepted
// snapshot. The legacy unversioned shape keeps its established tolerance.
func DecodeOrderEvent(payload []byte) (seckill.OrderEvent, error) {
	var ev seckill.OrderEvent
	duplicate, err := seckill.HasDuplicateTopLevelKeys(payload)
	if err != nil {
		return ev, fmt.Errorf("%w: JSON object: %v", ErrInvalidEvent, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return ev, fmt.Errorf("%w: JSON: %v", ErrInvalidEvent, err)
	}
	managed, err := rawIsPolicy2(fields)
	if err != nil {
		return ev, fmt.Errorf("%w: %v", ErrInvalidEvent, err)
	}
	if managed {
		if duplicate {
			return ev, fmt.Errorf("%w: duplicate top-level key", ErrInvalidEvent)
		}
		if err := seckill.ValidatePolicy2Fields(fields); err != nil {
			return ev, fmt.Errorf("%w: %v", ErrInvalidEvent, err)
		}
	} else if duplicate {
		// A duplicate policy marker can hide a policy2 snapshot (2 then 1); reject
		// rather than let the last value decide. Pure legacy raws carry no policy
		// version and keep their established tolerance.
		if _, ok := fields["policy_version"]; ok {
			return ev, fmt.Errorf("%w: duplicate top-level key", ErrInvalidEvent)
		}
	}
	for _, key := range []string{"voucher", "activity_id", "tenant_id", "goods_id", "price_cent", "face_cent", "bonus_cent", "item_type", "created_ms"} {
		raw, ok := fields[key]
		if !ok || string(raw) == "null" {
			return ev, fmt.Errorf("%w: missing/null %s", ErrInvalidEvent, key)
		}
	}
	if err := seckill.ValidateVersionFields(fields); err != nil {
		if errors.Is(err, seckill.ErrPolicyNotReady) {
			// A policy2 source missing its frozen window stays a typed not-ready
			// state; the consumer must retry, not poison the durable raw.
			return ev, err
		}
		return ev, fmt.Errorf("%w: %v", ErrInvalidEvent, err)
	}
	if err := json.Unmarshal(payload, &ev); err != nil {
		return ev, fmt.Errorf("%w: JSON fields: %v", ErrInvalidEvent, err)
	}
	return ev, ValidateOrderEvent(ev)
}

// rawIsPolicy2 reports whether the raw top-level object explicitly declares
// policy_version=2. A duplicate policy_version is not decidable here (the caller
// rejects duplicates before relying on this), so the last value is not trusted:
// an unparsable/absent marker is treated as non-policy2 only when no policy
// version key exists at all.
func rawIsPolicy2(fields map[string]json.RawMessage) (bool, error) {
	raw, ok := fields["policy_version"]
	if !ok {
		return false, nil
	}
	if string(raw) == "null" {
		return false, errors.New("null policy_version")
	}
	var pv uint32
	if err := json.Unmarshal(raw, &pv); err != nil {
		return false, errors.New("invalid policy_version")
	}
	return pv == seckill.PolicyPromotionDeadline, nil
}

// MatchesPersistedEvent checks all immutable snapshot fields, not just voucher
// existence. It is read-only: republishing must never persist/increment stock.
func (s *Store) MatchesPersistedEvent(ctx context.Context, ev seckill.OrderEvent) (bool, error) {
	if err := ValidateOrderEvent(ev); err != nil {
		return false, err
	}
	ticket, err := s.GetTicket(ctx, ev.Voucher)
	if err != nil || ticket == nil {
		return false, err
	}
	var intent OutboxRow
	err = s.db.WithContext(ctx).Where("voucher_no=? AND kind=?", ev.Voucher, OutboxCreateOrder).First(&intent).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, ErrVoucherConflict
	}
	if err != nil {
		return false, err
	}
	original, decodeErr := DecodeOrderEvent(intent.Payload)
	if decodeErr != nil || original != ev || ticket.ActivityID != ev.ActivityID || ticket.TenantID != ev.TenantID || ticket.CreatedAt.UnixMilli() != ev.CreatedAtMs {
		return false, ErrVoucherConflict
	}
	return true, nil
}

// legacyAuthorityPolicy protects staged consumers from using the old creation
// clock/15min arbitration for any ticket whose activity is a durable policy2
// promotion, regardless of the managed worker flag or the presence of an intent.
// The activity policy is consulted FIRST so a managed ticket with a missing or
// legacy intent is never routed to the legacy 15-minute path. Historical tickets
// on genuine legacy activities retain their established behavior.
func (s *Store) legacyAuthorityPolicy(ctx context.Context, ticket SeckillOrderRow) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	voucher := ticket.VoucherNo
	// Read the whole activity row (SELECT *) so a pre-alter-007 layout without the
	// policy columns loads with GORM's zero defaults instead of failing 1054. Any
	// genuine SQL/context error still propagates. A missing activity is explicit.
	var activity ActivityRow
	err := s.db.WithContext(ctx).First(&activity, ticket.ActivityID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("%w: activity %d missing", ErrPromotionState, ticket.ActivityID)
	}
	if err != nil {
		return err
	}
	switch activity.PolicyVersion {
	case mallsale.PolicyManaged:
		// Any policy2 activity is refused by the legacy path; the managed worker owns it.
		return seckill.ErrPolicyNotReady
	case 0, 1:
		// legacy/independent: continue with the established intent checks below.
	default:
		// Unknown policy is never silently treated as legacy.
		return fmt.Errorf("%w: activity %d unknown policy %d", ErrPromotionState, activity.ID, activity.PolicyVersion)
	}
	var intent OutboxRow
	err = s.db.WithContext(ctx).Where("voucher_no=? AND kind=?", voucher, OutboxCreateOrder).First(&intent).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// An S voucher is managed-only: a legacy activity ticket carrying one is a
		// visible source conflict, never processed by the legacy 15-minute path.
		if seckill.ValidManagedVoucher(voucher) {
			return seckill.ErrPolicyNotReady
		}
		// Reuse immutable event's exact timestamp/sequence validation, without
		// fabricating price or promotion metadata for an unversioned ticket.
		if !seckill.ValidLegacyVoucher(voucher) {
			return ErrInvalidEvent
		}
		return nil
	}
	if err != nil {
		return err
	}
	ev, err := DecodeOrderEvent(intent.Payload)
	if err != nil {
		return err
	}
	if ev.Voucher != voucher || ev.ActivityID != ticket.ActivityID || ev.TenantID != ticket.TenantID || ev.CreatedAtMs != ticket.CreatedAt.UnixMilli() {
		return ErrVoucherConflict
	}
	if ev.PolicyVersion == seckill.PolicyPromotionDeadline {
		return seckill.ErrPolicyNotReady
	}
	return nil
}

// PersistOrder is SQL-only. Any failed statement rolls back ticket, counter and
// outbox together. Redis pending removal belongs to the post-commit handler.
func (s *Store) PersistOrder(ctx context.Context, ev seckill.OrderEvent) (PersistResult, error) {
	if ev.PolicyVersion == seckill.PolicyPromotionDeadline {
		return 0, seckill.ErrPolicyNotReady
	}
	// Legacy creation is M-only. The managed replay path keeps its wider shared
	// validation so a historical policy2 M record still loads.
	if err := ValidatePersistVoucher(ev); err != nil {
		return 0, err
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	payload, err := json.Marshal(ev)
	if err != nil {
		return 0, err
	}
	now := time.Now()
	result := Persisted
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		activity, lockErr := lockActivity(tx, ev.ActivityID)
		if errors.Is(lockErr, ErrNotFound) {
			return ErrStockCeiling
		}
		if lockErr != nil {
			return lockErr
		}
		// Existing immutable events still replay after End; no new ticket may
		// enter an ended activity, even if an old transport attempts redelivery.
		if activity.Status == 3 {
			matches, matchErr := (&Store{db: tx}).MatchesPersistedEvent(ctx, ev)
			if matchErr != nil {
				return matchErr
			}
			if matches {
				result = AlreadyPersisted
				return nil
			}
			// Task9b2a: a frozen legacy activity (policy0 with a persisted cutover
			// record) still admits one genuinely pre-freeze legacy event that has its
			// exact original Redis pending snapshot and buyer mark. That event was
			// accepted by the old inclusive buy window, so it must not be stranded by
			// the later freeze. Everything else — including a brand-new post-freeze
			// event — is refused, and policy2 never reaches this branch.
			admits, admitErr := s.legacyCutoverAdmitsEvent(ctx, tx, activity, ev)
			if admitErr != nil {
				return admitErr
			}
			if !admits {
				return ErrStockCeiling
			}
			if err := s.persistLegacyFrozenTicket(ctx, tx, ev, payload, now); err != nil {
				return err
			}
			result = Persisted
			return nil
		}
		row := SeckillOrderRow{VoucherNo: ev.Voucher, ActivityID: ev.ActivityID, TenantID: ev.TenantID, Status: SeckillPendingPayment, CreatedAt: time.UnixMilli(ev.CreatedAtMs), UpdatedAt: now}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		counter := tx.Exec("UPDATE seckill_activities SET sold_stock=sold_stock+1 WHERE id=? AND sold_stock>=0 AND sold_stock<total_stock", ev.ActivityID)
		if counter.Error != nil {
			return counter.Error
		}
		if counter.RowsAffected != 1 {
			return ErrStockCeiling
		}
		return s.EnqueueOutboxTx(ctx, tx, ev.Voucher, OutboxCreateOrder, payload, now)
	})
	if err == nil {
		return result, nil
	}
	var duplicate *mysqldrv.MySQLError
	if !errors.As(err, &duplicate) || duplicate.Number != 1062 {
		if !errors.Is(err, ErrStockCeiling) {
			return 0, err
		}
		// Preserve global voucher-collision precedence, including an event whose
		// mismatched activity is absent or already ended.
		ticket, readErr := s.GetTicket(ctx, ev.Voucher)
		if readErr != nil {
			return 0, readErr
		}
		if ticket == nil {
			return 0, err
		}
		matches, readErr := s.MatchesPersistedEvent(ctx, ev)
		if readErr != nil {
			return 0, readErr
		}
		if !matches {
			return 0, ErrVoucherConflict
		}
		return AlreadyPersisted, nil
	}
	// Reread committed winner only after rollback, outside REPEATABLE READ's
	// failed INSERT transaction. Voucher collisions take precedence over buyer conflicts.
	ticket, readErr := s.GetTicket(ctx, ev.Voucher)
	if readErr != nil {
		return 0, readErr
	}
	if ticket != nil {
		matches, readErr := s.MatchesPersistedEvent(ctx, ev)
		if readErr != nil {
			return 0, readErr
		}
		if !matches {
			return 0, ErrVoucherConflict
		}
		return AlreadyPersisted, nil
	}
	var buyer SeckillOrderRow
	readErr = s.db.WithContext(ctx).Where("activity_id=? AND tenant_id=?", ev.ActivityID, ev.TenantID).First(&buyer).Error
	if readErr == nil {
		return BuyerConflict, nil
	}
	if !errors.Is(readErr, gorm.ErrRecordNotFound) {
		return 0, readErr
	}
	return 0, err
}

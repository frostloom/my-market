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
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

// PersistManagedOrder is the policy2 SQL acceptance path. It is only reachable
// when the explicit managedTasks switch is on and a promotion Redis dependency
// was injected. It proves the accepted source against the frozen prepare intent
// and the exact Redis pending/buyer evidence before writing the ticket, the
// accepted counters and the durable create intent in one transaction.
//
// Active first persist: ticket + activity.sold_stock++ + allocation.Reserved++
// under a total/version guard. A stopped (late) persist must instead reuse the
// trusted closed-gate census: the unit was already counted in Reserved as a
// Redis-only pending, so only the ticket, sold_stock and outbox are written.
func (s *Store) PersistManagedOrder(ctx context.Context, ev seckill.OrderEvent) (PersistResult, error) {
	if !s.managedTasks {
		return 0, ErrManagedDisabled
	}
	if seckill.NilCmdable(s.promotionRedis) {
		return 0, ErrPromotionNotReady
	}
	if err := ValidateOrderEvent(ev); err != nil {
		return 0, err
	}
	if ev.PolicyVersion != seckill.PolicyPromotionDeadline || ev.TransportVersion != seckill.TransportRocketMQ {
		return 0, fmt.Errorf("%w: managed persist requires policy2/transport2", ErrInvalidEvent)
	}
	// New managed acceptance is S-only. A legacy M policy2 ticket stays readable
	// through the existing SQL replay paths, but it has no per-prefix index.
	if !seckill.ValidManagedVoucher(ev.Voucher) {
		return 0, fmt.Errorf("%w: managed persist requires an S voucher", ErrInvalidEvent)
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return 0, err
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	now, err := s.managedNowValid()
	if err != nil {
		return 0, err
	}
	result := Persisted
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		txStore := &Store{db: tx, managedTasks: true, promotionRedis: s.promotionRedis, managedClock: s.managedClock}
		state, opErr := txStore.lockManagedPersistSource(ctx, tx, ev, now)
		if opErr != nil {
			return opErr
		}
		switch state {
		case managedPersistAlready:
			result = AlreadyPersisted
			return nil
		case managedPersistBuyerConflict:
			return errBuyerConflictSentinel
		case managedPersistActive:
			if err := txStore.incrementActiveAllocation(ctx, tx, ev, now); err != nil {
				return err
			}
		case managedPersistStopped:
			if err := txStore.verifyStoppedCensus(ctx, tx, ev); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%w: unknown managed persist state", ErrPromotionState)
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
		if result == Persisted {
			return Persisted, nil
		}
		return result, nil
	}
	if errors.Is(err, errBuyerConflictSentinel) {
		return BuyerConflict, nil
	}
	return s.resolveManagedPersistFailure(ctx, ev, err)
}

// errBuyerConflictSentinel is internal: a deterministic activity/tenant conflict
// discovered under the locks. It is translated to BuyerConflict by the caller.
var errBuyerConflictSentinel = errors.New("seckill persist: buyer already owns another ticket")

type managedPersistState int

const (
	managedPersistActive managedPersistState = iota + 1
	managedPersistStopped
	managedPersistAlready
	managedPersistBuyerConflict
)

// lockManagedPersistSource locks goods→activity→allocation→ticket and validates
// the accepted source. It never writes.
func (s *Store) lockManagedPersistSource(ctx context.Context, tx *gorm.DB, ev seckill.OrderEvent, now time.Time) (managedPersistState, error) {
	goodsRows, err := mallsale.LockGoods(tx, []uint64{ev.GoodsID})
	if err != nil {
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
	if ticket != nil {
		if ticket.ActivityID != ev.ActivityID || ticket.TenantID != ev.TenantID {
			return 0, ErrVoucherConflict
		}
		var intent OutboxRow
		err := tx.Where("voucher_no=? AND kind=?", ev.Voucher, OutboxCreateOrder).Take(&intent).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, ErrVoucherConflict
		}
		if err != nil {
			return 0, err
		}
		original, decodeErr := DecodeOrderEvent(intent.Payload)
		if decodeErr != nil || original != ev || ticket.CreatedAt.UnixMilli() != ev.CreatedAtMs {
			return 0, ErrVoucherConflict
		}
		return managedPersistAlready, nil
	}
	// No ticket: any other durable ticket for the same activity/tenant wins.
	var other SeckillOrderRow
	err = tx.Where("activity_id=? AND tenant_id=? AND voucher_no<>?", ev.ActivityID, ev.TenantID, ev.Voucher).First(&other).Error
	if err == nil {
		return managedPersistBuyerConflict, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, err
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
	// The accepted instant must lie inside [start, D) where D is the SQL deadline
	// at acceptance; a stopped activity keeps its frozen D.
	D := activity.EndAt.UnixMilli()
	if activity.StopAtMs > 0 && activity.StopAtMs < D {
		D = activity.StopAtMs
	}
	if ev.CreatedAtMs < ev.StartAtMs || ev.CreatedAtMs >= D {
		return 0, fmt.Errorf("%w: acceptance outside the frozen window", ErrManagedPayloadConflict)
	}
	if now.UnixMilli() < ev.CreatedAtMs {
		// CreatedAtMs comes from Redis TIME; a consumer host clock behind Redis is
		// an operational delay, never a durable source conflict. Retry with the
		// original raw instead of isolating a valid accepted unit.
		return 0, fmt.Errorf("%w: persist clock behind accepted instant", ErrManagedNotReady)
	}
	switch activity.PromotionState {
	case mallsale.StateActive:
		if activity.PromotionVersion != ev.PromotionVersion || activity.Status != 2 {
			return 0, fmt.Errorf("%w: active activity version/status", ErrManagedPayloadConflict)
		}
	case mallsale.StateStopped:
		// The stop increments the version once; the accepted source keeps its
		// original version, and a later stop can never reopen the window.
		if activity.PromotionVersion != ev.PromotionVersion && activity.PromotionVersion != ev.PromotionVersion+1 {
			return 0, fmt.Errorf("%w: stopped activity version", ErrManagedPayloadConflict)
		}
	case mallsale.StateRecoveryBlocked:
		// The gate is closed but the census is not trusted. Keep the accepted unit
		// pending until an operator repairs and retries Stop.
		return 0, fmt.Errorf("%w: activity %d recovery blocked", ErrManagedNotReady, activity.ID)
	default:
		// preparing: not purchasable yet, retryable dependency state.
		return 0, fmt.Errorf("%w: activity promotion state %d", ErrManagedNotReady, activity.PromotionState)
	}
	if err := s.verifyManagedRedisEvidence(ctx, activity, &allocation, ev); err != nil {
		return 0, err
	}
	if activity.PromotionState == mallsale.StateStopped {
		return managedPersistStopped, nil
	}
	return managedPersistActive, nil
}

// verifyManagedRedisEvidence proves the exact accepted unit still exists in
// Redis: the pending raw equals the event, the buyer mark owns the voucher, and
// the managed snapshot agrees with the SQL activity/allocation.
func (s *Store) verifyManagedRedisEvidence(ctx context.Context, activity *ActivityRow, allocation *AllocationRow, ev seckill.OrderEvent) error {
	typ, err := s.promotionRedis.Type(ctx, seckill.PendingKey(ev.ActivityID)).Result()
	if err != nil {
		return err
	}
	if typ != "hash" {
		return fmt.Errorf("%w: pending key type %s", ErrManagedNotReady, typ)
	}
	raw, err := s.promotionRedis.HGet(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher).Result()
	if errors.Is(err, redis.Nil) {
		return fmt.Errorf("%w: accepted pending %s is missing", ErrManagedNotReady, ev.Voucher)
	}
	if err != nil {
		return err
	}
	pending, err := DecodeOrderEvent([]byte(raw))
	if err != nil || pending != ev {
		return fmt.Errorf("%w: pending snapshot does not match accepted source", ErrManagedPayloadConflict)
	}
	owner, err := s.promotionRedis.HGet(ctx, seckill.BuyerKey(ev.ActivityID), fmt.Sprintf("%d", ev.TenantID)).Result()
	if errors.Is(err, redis.Nil) || (err == nil && owner != ev.Voucher) {
		return fmt.Errorf("%w: buyer mark does not own %s", ErrManagedNotReady, ev.Voucher)
	}
	if err != nil {
		return err
	}
	meta, present, err := seckill.ReadManagedMeta(ctx, s.promotionRedis, ev.ActivityID)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrManagedNotReady, err)
	}
	if !present {
		return fmt.Errorf("%w: managed snapshot missing", ErrManagedNotReady)
	}
	// The gate CAS advances the Redis promotion version on stop, so a stopped
	// snapshot legitimately carries ev.PromotionVersion+1; an active snapshot
	// must still carry the accepted version exactly.
	versionOK := meta.PromotionVersion == ev.PromotionVersion ||
		(activity.PromotionState == mallsale.StateStopped && meta.PromotionVersion == ev.PromotionVersion+1)
	if !versionOK || meta.AllocationID != allocation.ID || meta.GoodsID != activity.GoodsID ||
		meta.PriceCent != ev.PriceCent || meta.OrdinaryPrice != ev.OrdinaryPriceCent || meta.StartAtMS != ev.StartAtMs || meta.EndAtMS != ev.EndAtMs {
		return fmt.Errorf("%w: managed snapshot does not match accepted source", ErrManagedPayloadConflict)
	}
	switch activity.PromotionState {
	case mallsale.StateActive:
		if meta.Status != 2 || meta.StopAtMS != 0 {
			return fmt.Errorf("%w: active activity snapshot is not an open gate", ErrManagedNotReady)
		}
	case mallsale.StateStopped:
		if meta.Status != 3 || meta.StopAtMS <= 0 {
			return fmt.Errorf("%w: stopped activity snapshot is not a closed gate", ErrManagedNotReady)
		}
	}
	return nil
}

// incrementActiveAllocation is the active first-persist budget move. The accepted
// sold_stock counter is incremented by the caller; this only reserves the
// allocation unit under an exact version/total guard.
func (s *Store) incrementActiveAllocation(ctx context.Context, tx *gorm.DB, ev seckill.OrderEvent, now time.Time) error {
	var allocation AllocationRow
	if err := tx.Clauses(lockUpdate()).Where("id=?", ev.AllocationID).Take(&allocation).Error; err != nil {
		return fmt.Errorf("%w: allocation %d", ErrManagedPayloadConflict, ev.AllocationID)
	}
	if allocation.Version == ^uint64(0) {
		return fmt.Errorf("%w: allocation version exhausted", ErrPromotionState)
	}
	result := tx.Model(&AllocationRow{}).Where("id=? AND version=? AND reserved<total", allocation.ID, allocation.Version).
		Updates(map[string]any{"reserved": gorm.Expr("reserved+1"), "version": allocation.Version + 1, "updated_at_ms": now.UnixMilli()})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrStockCeiling
	}
	return nil
}

// verifyStoppedCensus proves the closed-gate census still covers this late
// accepted unit. Reserved was calibrated at Stop to SQL live + Redis-only pending
// + closed awaiting, so the ticket must be inserted without another Reserved++.
// It deliberately does not re-run the Redis stock invariant: a Stop may already
// have written the kind2 unused-budget return, which that invariant assumes has
// not happened yet. It still requires a closed managed snapshot whose identity
// and version agree with SQL, exact pending ownership, and the calibrated
// reserved/sold counters.
func (s *Store) verifyStoppedCensus(ctx context.Context, tx *gorm.DB, ev seckill.OrderEvent) error {
	activity, err := lockActivity(tx, ev.ActivityID)
	if err != nil {
		return err
	}
	var allocation AllocationRow
	if err := tx.Clauses(lockUpdate()).Where("id=?", activity.AllocationID).Take(&allocation).Error; err != nil {
		return err
	}
	live, closedAwaiting, sold, err := s.stoppedCensusLocked(ctx, tx, activity, &allocation)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrManagedNotReady, err)
	}
	if allocation.Reserved != live+closedAwaiting || allocation.Sold != sold {
		return fmt.Errorf("%w: stopped census does not cover accepted unit (reserved=%d live=%d closed=%d sold=%d/%d)", ErrManagedNotReady, allocation.Reserved, live, closedAwaiting, allocation.Sold, sold)
	}
	if live+closedAwaiting+sold+allocation.Returned > allocation.Total {
		return fmt.Errorf("%w: stopped census exceeds allocation total", ErrManagedNotReady)
	}
	return nil
}

// stoppedCensusLocked derives the post-stop accounting without the Redis stock
// equality check. The accepted unit must be visible as SQL live or Redis-only
// pending; a persisted voucher with a still-present pending entry counts once.
func (s *Store) stoppedCensusLocked(ctx context.Context, tx *gorm.DB, activity *ActivityRow, allocation *AllocationRow) (live, closedAwaiting, sold uint64, err error) {
	vouchers := make(map[string]bool)
	timeout := make(map[string]bool)
	err = eachTicket(ctx, tx, activity.ID, func(t SeckillOrderRow) error {
		if t.VoucherNo == "" || vouchers[t.VoucherNo] {
			return fmt.Errorf("%w: duplicate/empty ticket voucher", ErrPromotionRecoveryBlocked)
		}
		vouchers[t.VoucherNo] = true
		switch t.Status {
		case SeckillQueued, SeckillPendingPayment:
			live++
		case SeckillPaid, SeckillFulfilled, SeckillCancelled:
			sold++
		case SeckillTimeout:
			timeout[t.VoucherNo] = true
		default:
			return fmt.Errorf("%w: unknown ticket status %d", ErrPromotionRecoveryBlocked, t.Status)
		}
		return nil
	})
	if err != nil {
		return 0, 0, 0, err
	}
	returnedUnits := map[string]bool{}
	err = eachReturn(ctx, tx, allocation.ID, func(r InventoryReturnRow) error {
		if r.Quantity < 1 || r.Quantity > 1000000 {
			return fmt.Errorf("%w: return quantity", ErrPromotionRecoveryBlocked)
		}
		if r.Kind == 1 {
			returnedUnits[r.ReturnKey] = true
		}
		return nil
	})
	if err != nil {
		return 0, 0, 0, err
	}
	for voucher := range timeout {
		if !returnedUnits[voucher] {
			closedAwaiting++
		}
	}
	meta, present, err := seckill.ReadManagedMeta(ctx, s.promotionRedis, activity.ID)
	if err != nil {
		return 0, 0, 0, err
	}
	if !present {
		return 0, 0, 0, fmt.Errorf("%w: managed snapshot missing", ErrPromotionRecoveryBlocked)
	}
	if meta.Status != 3 || meta.StopAtMS <= 0 || meta.PromotionVersion != activity.PromotionVersion ||
		meta.AllocationID != allocation.ID || meta.GoodsID != activity.GoodsID ||
		meta.PriceCent != activity.PriceCent || meta.OrdinaryPrice != activity.OrdinaryPriceCent ||
		meta.StartAtMS != activity.StartAt.UnixMilli() || meta.EndAtMS != activity.EndAt.UnixMilli() {
		return 0, 0, 0, fmt.Errorf("%w: managed snapshot does not match the stopped SQL state", ErrPromotionRecoveryBlocked)
	}
	pending, err := s.readPendingVouchers(ctx, s.promotionRedis, activity.ID, vouchers)
	if err != nil {
		return 0, 0, 0, err
	}
	live += uint64(pending)
	return live, closedAwaiting, sold, nil
}

// resolveManagedPersistFailure classifies a rolled-back transaction. A duplicate
// key is re-read from a fresh transaction (never REPEATABLE READ's absence
// snapshot) and compared against the immutable accepted source.
func (s *Store) resolveManagedPersistFailure(ctx context.Context, ev seckill.OrderEvent, err error) (PersistResult, error) {
	var duplicate *mysqldrv.MySQLError
	if !errors.As(err, &duplicate) || duplicate.Number != 1062 {
		if errors.Is(err, ErrStockCeiling) {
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
		}
		return 0, err
	}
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

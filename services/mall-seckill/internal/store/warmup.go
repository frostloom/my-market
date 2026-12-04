package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/frostloom/my-market/pkg/quota"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

var (
	// ErrWarmupState rejects warmup of an activity that is not a live draft, or
	// whose window has already ended.
	ErrWarmupState = errors.New("seckill activity is not warmable")
	// ErrEndBlocked rejects End while recovery work could still need the keys.
	ErrEndBlocked = errors.New("seckill activity cannot end yet")
)

// Warmup materializes the Redis snapshot and stock for a draft activity and then
// persists the online status. Warmup is idempotent: the Lua snapshot refreshes
// only while no buyer/pending state exists, so a retry after a failed DB write
// cannot reset consumed inventory or double-initialize.
func (s *Store) Warmup(ctx context.Context, rdb redis.Cmdable, id uint64, now time.Time) (created bool, err error) {
	if now.IsZero() || now.UnixMilli() <= 0 || now.UnixMilli() > 253402300799999 {
		return false, fmt.Errorf("%w: invalid warmup timestamp", ErrWarmupState)
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var operationErr error
		created, operationErr = s.warmupLocked(ctx, tx, rdb, id, now)
		return operationErr
	})
	return created, err
}

func (s *Store) warmupLocked(ctx context.Context, tx *gorm.DB, rdb redis.Cmdable, id uint64, now time.Time) (created bool, err error) {
	row, err := lockActivity(tx, id)
	if err != nil {
		return false, err
	}
	// A frozen legacy activity is permanently closed: no warmup may recreate or
	// refresh its snapshot, because that would let the old producer mint new M
	// vouchers after the cutover freeze.
	cutover, err := s.legacyCutoverForActivity(ctx, tx, id)
	if err != nil {
		return false, err
	}
	if cutover != nil {
		return false, fmt.Errorf("%w: activity %d is frozen for legacy cutover", ErrWarmupState, id)
	}
	if row.PolicyVersion != 0 || row.PromotionState != 0 {
		return false, fmt.Errorf("%w: managed activity requires durable prepare", ErrWarmupState)
	}
	// start_at may already be past (load testing needs an immediately live
	// activity). Status 2 is an idempotent retry of a warmup whose DB write or
	// previous attempt already went online; ended/closing rows never warm.
	if (row.Status != 1 && row.Status != 2) || !row.EndAt.After(now) {
		return false, fmt.Errorf("%w: id=%d status=%d end_at=%s", ErrWarmupState, id, row.Status, row.EndAt.Format(time.RFC3339))
	}
	// Existing payments require amount > 0: reject free activities before Redis
	// materialization or online transition, rather than accepting unpayable tickets.
	if row.PriceCent < 1 {
		return false, fmt.Errorf("%w: seckill price must be at least one cent", ErrWarmupState)
	}
	remain := int(row.TotalStock) - int(row.SoldStock)
	if remain < 0 {
		remain = 0
	}
	// The snapshot carries every pricing element (design §13.10) so mall-order
	// never re-reads goods after warmup. Seckill price comes from the activity;
	// face/bonus/item type come from the goods row frozen at this moment.
	var goods struct {
		ItemType  int8  `gorm:"column:type"`
		FaceCent  int64 `gorm:"column:face_value_cent"`
		BonusCent int64 `gorm:"column:bonus_cent"`
	}
	if err := tx.Table("goods").Select("type, face_value_cent, bonus_cent").Where("id = ?", row.GoodsID).Take(&goods).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, fmt.Errorf("%w: goods %d for activity %d", ErrNotFound, row.GoodsID, id)
		}
		return false, err
	}
	if goods.ItemType != 1 && goods.ItemType != 2 {
		return false, fmt.Errorf("%w: unsupported seckill item type", ErrWarmupState)
	}
	// Refuse an invalid SQL credit snapshot before Lua or the online transition.
	// Components are bounded before subtraction; never add potentially huge cents.
	if goods.ItemType == 2 && (goods.FaceCent < 0 || goods.FaceCent > quota.MaxCashLua || goods.BonusCent < 0 || goods.BonusCent > quota.MaxCashLua || goods.FaceCent > quota.MaxCashLua-goods.BonusCent || (goods.FaceCent == 0 && goods.BonusCent == 0)) {
		return false, fmt.Errorf("%w: seckill credit total must be positive and within cash ceiling", ErrWarmupState)
	}
	meta := seckill.Meta{
		ActivityID: id,
		GoodsID:    row.GoodsID,
		PriceCent:  row.PriceCent,
		FaceCent:   goods.FaceCent,
		BonusCent:  goods.BonusCent,
		ItemType:   goods.ItemType,
		StartAtMs:  row.StartAt.UnixMilli(),
		EndAtMs:    row.EndAt.UnixMilli(),
		Status:     2,
	}
	created, err = seckill.Warmup(ctx, rdb, meta, remain)
	if err != nil {
		if errors.Is(err, seckill.ErrClosed) || errors.Is(err, seckill.ErrClosing) {
			return false, fmt.Errorf("%w: %w", ErrWarmupState, err)
		}
		return false, err
	}
	// End cannot change this row while its lock is held. A failed write/commit
	// leaves the snapshot for an idempotent retry; never drop recovery keys on
	// ambiguous SQL failure.
	if err := tx.Model(&ActivityRow{}).Where("id = ? AND status IN ?", id, []int8{1, 2}).
		Updates(map[string]any{"status": int8(2), "redis_key": seckill.StockKey(id)}).Error; err != nil {
		return false, err
	}
	return created, nil
}

// End finishes an activity: close the reservation gate atomically, prove no
// recovery work can still need the keys, persist status=3, then remove Redis
// state. A proven blocker reopens the gate so the activity keeps serving; an
// inspection that cannot establish safety leaves the gate closed.
func (s *Store) End(ctx context.Context, rdb redis.Cmdable, id uint64, now time.Time) error {
	if now.IsZero() {
		return errors.New("seckill: end requires a timestamp")
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	var blocked error
	var owner string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var operationErr error
		owner, blocked, operationErr = s.endLocked(ctx, tx, rdb, id)
		return operationErr
	})
	if err != nil {
		return err
	}
	if blocked != nil {
		return blocked
	}
	// SQL is durably ended before destructive cleanup. Commit errors above never
	// reopen the gate, even when the transaction outcome was ambiguous.
	dropped, err := dropActivityGate(ctx, rdb, id, owner)
	if err != nil || !dropped {
		return fmt.Errorf("%w: ended activity %d redis cleanup: %w", ErrEndBlocked, id, errors.Join(err, errors.New("cleanup incomplete")))
	}
	return nil
}

func (s *Store) endLocked(ctx context.Context, tx *gorm.DB, rdb redis.Cmdable, id uint64) (owner string, blocked, resultErr error) {
	row, err := lockActivity(tx, id)
	if err != nil {
		return "", nil, err
	}
	// A frozen legacy activity keeps its closed gate and preserved keys as the
	// cutover evidence. Refuse End BEFORE the gate CAS or any destructive drop;
	// only a later explicitly scoped cleanup may remove that evidence.
	cutover, err := s.legacyCutoverForActivity(ctx, tx, id)
	if err != nil {
		return "", nil, err
	}
	if cutover != nil {
		return "", nil, fmt.Errorf("%w: activity %d is frozen for legacy cutover; evidence preserved", ErrEndBlocked, id)
	}
	// A managed recovery_blocked activity still needs its Redis keys for the stop
	// census. Refuse End before the gate CAS or any destructive drop; the operator
	// repairs and retries Stop instead. Legacy rows (policy/state 0) are untouched.
	if row.PolicyVersion != 0 && row.PromotionState == 4 {
		return "", nil, fmt.Errorf("%w: activity %d is recovery_blocked; retry Stop after repair", ErrEndBlocked, id)
	}
	ended := row.Status == 3
	if row.Status != 2 && !ended {
		return "", nil, fmt.Errorf("%w: id=%d status=%d", ErrEndBlocked, id, row.Status)
	}
	owner, gated, err := closeActivityGate(ctx, rdb, id)
	if err != nil {
		return "", nil, err
	}
	if !gated && !ended {
		return "", nil, fmt.Errorf("%w: activity %d has no warmup snapshot to gate", ErrEndBlocked, id)
	}
	blocker := func(cause error) (string, error, error) {
		if !ended {
			if err := reopenActivityGate(ctx, rdb, id, owner); err != nil {
				return owner, nil, errors.Join(cause, err)
			}
		}
		return owner, cause, nil
	}
	unsafe := func(cause error) (string, error, error) {
		return owner, nil, fmt.Errorf("%w: activity %d left closing: %w", ErrEndBlocked, id, cause)
	}
	// A pending reservation cannot move into SQL while this activity lock is held.
	pendingKeys, err := rdb.HLen(ctx, seckill.PendingKey(id)).Result()
	if err != nil {
		return unsafe(fmt.Errorf("inspect pending reservations: %w", err))
	}
	if pendingKeys > 0 {
		return blocker(fmt.Errorf("%w: id=%d has %d pending reservations", ErrEndBlocked, id, pendingKeys))
	}
	var live int64
	if err := tx.Model(&SeckillOrderRow{}).Where("activity_id=? AND status IN ?", id, []int8{SeckillQueued, SeckillPendingPayment, SeckillPaid, SeckillFulfilled}).Count(&live).Error; err != nil {
		return unsafe(fmt.Errorf("count live tickets: %w", err))
	}
	if live > 0 {
		return blocker(fmt.Errorf("%w: id=%d has %d live tickets", ErrEndBlocked, id, live))
	}
	pending, err := (&Store{db: tx}).CountPendingOutbox(ctx, id)
	if err != nil {
		return unsafe(fmt.Errorf("count unfinished outbox: %w", err))
	}
	if pending > 0 {
		return blocker(fmt.Errorf("%w: id=%d has %d unfinished outbox rows", ErrEndBlocked, id, pending))
	}
	if !ended {
		if err := tx.Model(&ActivityRow{}).Where("id = ? AND status = 2", id).Update("status", int8(3)).Error; err != nil {
			return unsafe(fmt.Errorf("activity db transition failed: %w", err))
		}
	}
	return owner, nil, nil
}

// metaStatus reports whether a warmup snapshot exists and is readable.
func (s *Store) metaStatus(ctx context.Context, rdb redis.Cmdable, id uint64) (bool, error) {
	_, err := rdb.HGet(ctx, seckill.MetaKey(id), "status").Result()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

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
	row, err := s.GetActivity(ctx, id)
	if err != nil {
		return false, err
	}
	if row == nil {
		return false, ErrNotFound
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
	if err := s.db.WithContext(ctx).Table("goods").Select("type, face_value_cent, bonus_cent").Where("id = ?", row.GoodsID).Take(&goods).Error; err != nil {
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
	if goods.ItemType == 2 && (goods.FaceCent < 0 || goods.FaceCent > quota.MaxCashLua || goods.BonusCent < 0 || goods.BonusCent > quota.MaxCashLua || goods.FaceCent > quota.MaxCashLua-goods.BonusCent) {
		return false, fmt.Errorf("%w: seckill credit total exceeds cash ceiling", ErrWarmupState)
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
	if err := s.SetActivityOnline(ctx, id, seckill.StockKey(id)); err != nil {
		// Never report success for a half-applied warmup. The DB refused to go
		// online (typically because End won the race), so this warmup must not
		// leave a live snapshot behind for an ended activity. DropState writes the
		// permanent closed marker and is a no-op on an already-dropped activity.
		if errors.Is(err, ErrEndBlocked) {
			if dropped, dropErr := seckill.DropState(ctx, rdb, id); dropErr != nil || !dropped {
				return false, fmt.Errorf("%w (rollback redis snapshot failed: dropped=%v err=%v)", err, dropped, dropErr)
			}
		}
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
	row, err := s.GetActivity(ctx, id)
	if err != nil {
		return err
	}
	if row == nil {
		return ErrNotFound
	}
	ended := row.Status == 3
	if row.Status != 2 && !ended {
		return fmt.Errorf("%w: id=%d status=%d", ErrEndBlocked, id, row.Status)
	}

	// Gate first: once meta.status=3 no new reservation can succeed, so the
	// inspection below is a real upper bound rather than a moving target.
	if err := seckill.MarkClosing(ctx, rdb, id); err != nil {
		return err
	}
	// A missing/malformed meta means the gate was never established; from here
	// on every failure keeps the activity closed instead of serving unsafely.
	gated, err := s.metaStatus(ctx, rdb, id)
	if err != nil {
		return fmt.Errorf("%w: inspect meta of activity %d: %w", seckill.ErrCorruptState, id, err)
	}
	if !gated && !ended {
		return fmt.Errorf("%w: activity %d has no warmup snapshot to gate", ErrEndBlocked, id)
	}

	// blocker reports a proven reason the activity must stay live.
	blocker := func(cause error) error {
		// An ended SQL activity is never reopened, including a failed cleanup retry.
		if ended {
			return cause
		}
		if openErr := seckill.MarkOpen(ctx, rdb, id); openErr != nil {
			return fmt.Errorf("%w (reopen failed: %v)", cause, openErr)
		}
		return cause
	}
	// unsafe reports that safety could not be established: stay closed, retryable.
	unsafe := func(cause error) error {
		return fmt.Errorf("%w: activity %d left closing: %w", ErrEndBlocked, id, cause)
	}

	live, err := s.CountLiveTickets(ctx, id)
	if err != nil {
		return unsafe(fmt.Errorf("count live tickets: %w", err))
	}
	if live > 0 {
		return blocker(fmt.Errorf("%w: id=%d has %d live tickets", ErrEndBlocked, id, live))
	}
	pending, err := s.CountPendingOutbox(ctx, id)
	if err != nil {
		return unsafe(fmt.Errorf("count outbox rows: %w", err))
	}
	if pending > 0 {
		return blocker(fmt.Errorf("%w: id=%d has %d unfinished outbox rows", ErrEndBlocked, id, pending))
	}
	pendingKeys, err := rdb.HLen(ctx, seckill.PendingKey(id)).Result()
	if err != nil {
		return unsafe(fmt.Errorf("inspect pending reservations: %w", err))
	}
	if pendingKeys > 0 {
		return blocker(fmt.Errorf("%w: id=%d has %d pending reservations", ErrEndBlocked, id, pendingKeys))
	}

	// Durable state change before destructive Redis removal: a failed SQL write
	// must not leave the only recovery keys deleted. The DB still says online in
	// that case, so the gate is reopened to match it and the activity keeps serving.
	if !ended {
		if err := s.SetActivityStatus(ctx, id, 3); err != nil {
			return blocker(fmt.Errorf("%w: activity %d db transition failed: %w", ErrEndBlocked, id, err))
		}
	}
	dropped, err := seckill.DropState(ctx, rdb, id)
	if err != nil {
		// The DB already says ended, so the gate must stay closed; DropState is
		// idempotent and the operator retries without re-serving buyers.
		return unsafe(fmt.Errorf("redis drop: %w", err))
	}
	if !dropped {
		return unsafe(errors.New("redis keys could not be dropped safely"))
	}
	return nil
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

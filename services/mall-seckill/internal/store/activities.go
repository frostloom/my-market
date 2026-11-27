package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
)

type ActivityRow struct {
	ID, GoodsID           uint64
	PriceCent             int64 `gorm:"column:seckill_price_cent"`
	TotalStock, SoldStock int32
	RedisKey              string
	StartAt, EndAt        time.Time
	Status                int8
}

func (ActivityRow) TableName() string { return "seckill_activities" }

func (s *Store) ListActivities(ctx context.Context) ([]ActivityRow, error) {
	rows := make([]ActivityRow, 0)
	err := s.db.WithContext(ctx).Where("status = ?", 2).Order("start_at ASC, id ASC").Find(&rows).Error
	return rows, err
}

func (s *Store) GetActivity(ctx context.Context, id uint64) (*ActivityRow, error) {
	var row ActivityRow
	err := s.db.WithContext(ctx).First(&row, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// SetActivityOnline atomically persists both the online status and warmed key.
// It only applies while the row is still a draft or already online, so a warmup
// that resumes after End cannot move an ended activity back to status 2. An
// ended/closing row reports ErrEndBlocked.
func (s *Store) SetActivityOnline(ctx context.Context, id uint64, redisKey string) error {
	result := s.db.WithContext(ctx).Model(&ActivityRow{}).Where("id = ? AND status IN ?", id, []int8{1, 2}).
		Updates(map[string]any{"status": int8(2), "redis_key": redisKey})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected > 0 {
		return nil
	}
	// MySQL reports changed, not matched, rows: an already-online row with the
	// same key is an idempotent success. Any other surviving state (ended or
	// closing) is refused so a late warmup cannot reopen it.
	row, err := s.GetActivity(ctx, id)
	if err != nil {
		return err
	}
	if row == nil {
		return ErrNotFound
	}
	if row.Status == 2 && row.RedisKey == redisKey {
		return nil
	}
	return fmt.Errorf("%w: activity %d status=%d", ErrEndBlocked, id, row.Status)
}

func (s *Store) SetActivityStatus(ctx context.Context, id uint64, status int8) error {
	result := s.db.WithContext(ctx).Model(&ActivityRow{}).Where("id = ?", id).Update("status", status)
	return s.activityUpdateResult(ctx, id, result)
}

func (s *Store) activityUpdateResult(ctx context.Context, id uint64, result *gorm.DB) error {
	if result.Error != nil {
		return result.Error
	}
	// MySQL normally reports changed, not matched rows; unchanged existing rows
	// are idempotent successes, while missing activities are visibly returned.
	if result.RowsAffected == 0 {
		row, err := s.GetActivity(ctx, id)
		if err != nil {
			return err
		}
		if row == nil {
			return ErrNotFound
		}
	}
	return nil
}

func (s *Store) CountLiveTickets(ctx context.Context, activityID uint64) (int64, error) {
	var count int64
	err := s.db.WithContext(ctx).Model(&SeckillOrderRow{}).Where("activity_id = ? AND status IN ?", activityID, []int8{SeckillQueued, SeckillPendingPayment, SeckillPaid, SeckillFulfilled}).Count(&count).Error
	return count, err
}

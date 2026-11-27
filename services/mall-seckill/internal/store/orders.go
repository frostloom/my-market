package store

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

const (
	SeckillQueued int8 = iota + 1
	SeckillPendingPayment
	SeckillPaid
	SeckillFulfilled
	SeckillTimeout
	SeckillCancelled
)

type SeckillOrderRow struct {
	ID                   uint64
	VoucherNo            string
	ActivityID, TenantID uint64
	Status               int8
	CreatedAt, UpdatedAt time.Time
}

func (SeckillOrderRow) TableName() string { return "seckill_orders" }

func (s *Store) GetTicket(ctx context.Context, voucher string) (*SeckillOrderRow, error) {
	var row SeckillOrderRow
	err := s.db.WithContext(ctx).Where("voucher_no = ?", voucher).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

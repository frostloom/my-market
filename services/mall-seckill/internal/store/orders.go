package store

import (
	"context"
	"errors"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"google.golang.org/grpc"
	"gorm.io/gorm"
)

// OrderStateClient is the generated authority boundary shared by consumer and T7.
type OrderStateClient interface {
	CreateSeckillOrder(context.Context, *mallv1.CreateSeckillOrderReq, ...grpc.CallOption) (*mallv1.OrderReply, error)
	GetSeckillOrderState(context.Context, *mallv1.GetSeckillOrderStateReq, ...grpc.CallOption) (*mallv1.SeckillOrderStateReply, error)
	ExpireSeckillOrder(context.Context, *mallv1.ExpireSeckillOrderReq, ...grpc.CallOption) (*mallv1.ExpireSeckillOrderReply, error)
}

var _ OrderStateClient = mallv1.NewOrderServiceClient(nil)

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

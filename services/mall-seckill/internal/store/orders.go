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

// ListTickets reads deterministic bounded keysets; limit<=0 returns all rows.
func (s *Store) ListTickets(ctx context.Context, activityID uint64, statuses []int8, limit int) ([]SeckillOrderRow, error) {
	if activityID == 0 {
		return nil, errors.New("seckill tickets: activity id must be positive")
	}
	rows := make([]SeckillOrderRow, 0)
	var after uint64
	for {
		size := 100
		if limit > 0 && limit-len(rows) < size {
			size = limit - len(rows)
		}
		q := s.db.WithContext(ctx).Where("activity_id=? AND id>?", activityID, after)
		if len(statuses) > 0 {
			q = q.Where("status IN ?", statuses)
		}
		var batch []SeckillOrderRow
		if err := q.Order("id ASC").Limit(size).Find(&batch).Error; err != nil {
			return nil, err
		}
		rows = append(rows, batch...)
		if len(batch) < size || (limit > 0 && len(rows) >= limit) {
			return rows, nil
		}
		after = batch[len(batch)-1].ID
	}
}

// ExistingVouchers performs one IN query for the supplied batch. Callers scanning
// pending hashes bound each batch, rather than issuing per-voucher reads.
func (s *Store) ExistingVouchers(ctx context.Context, vouchers []string) (map[string]bool, error) {
	result := make(map[string]bool)
	if len(vouchers) == 0 {
		return result, nil
	}
	var rows []SeckillOrderRow
	if err := s.db.WithContext(ctx).Select("voucher_no").Where("voucher_no IN ?", vouchers).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		result[row.VoucherNo] = true
	}
	return result, nil
}

// GetTicketByBuyer uses the durable lifetime-unique (activity_id, tenant_id)
// index to recover a voucher even when the original HTTP acknowledgement was lost.
func (s *Store) GetTicketByBuyer(ctx context.Context, activityID, tenantID uint64) (*SeckillOrderRow, error) {
	if activityID == 0 || tenantID == 0 {
		return nil, errors.New("seckill tickets: activity and tenant required")
	}
	var row SeckillOrderRow
	err := s.db.WithContext(ctx).Where("activity_id=? AND tenant_id=?", activityID, tenantID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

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

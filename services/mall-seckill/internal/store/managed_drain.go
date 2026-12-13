package store

import (
	"context"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
)

// ManagedDrainCounts is the read-only handover preflight projection.
type ManagedDrainCounts struct {
	UnfinishedOutbox int64 `json:"unfinished_outbox"`
	PendingTickets   int64 `json:"pending_tickets"`
}

func (s *Store) ManagedDrainCounts(ctx context.Context) (ManagedDrainCounts, error) {
	var counts ManagedDrainCounts
	err := s.db.WithContext(ctx).Raw(`SELECT
  (SELECT COUNT(*) FROM seckill_outbox
   WHERE kind=? AND status IN (1,3)
     AND CAST(JSON_UNQUOTE(JSON_EXTRACT(payload,'$.policy_version')) AS UNSIGNED)=?) AS unfinished_outbox,
  (SELECT COUNT(*) FROM seckill_orders
   WHERE voucher_no LIKE 'S%' AND status IN (?,?)) AS pending_tickets`,
		OutboxCreateOrder, seckill.PolicyPromotionDeadline,
		SeckillQueued, SeckillPendingPayment).Scan(&counts).Error
	return counts, err
}

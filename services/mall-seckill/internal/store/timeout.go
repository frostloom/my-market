package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"gorm.io/gorm"
)

const authorityTimeout = 5 * time.Second

// NilClient also rejects typed-nil boundaries before calling an RPC/producer.
func NilClient(v any) bool {
	if v == nil {
		return true
	}
	r := reflect.ValueOf(v)
	switch r.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return r.IsNil()
	}
	return false
}

// scanTickets advances a bounded keyset even when every authority response leaves
// the first batch unchanged. Restarting the process resets safely to id zero.
func (s *Store) scanTickets(ctx context.Context, scan *ticketScan, now time.Time, limit int, timeout bool) ([]SeckillOrderRow, error) {
	if limit <= 0 || limit > 1000 {
		return nil, errors.New("seckill ticket scan: limit must be 1..1000")
	}
	query := s.db.WithContext(ctx).Where("id > ?", scan.after)
	if timeout {
		query = query.Where("status=? AND created_at < ?", SeckillPendingPayment, now.Add(-15*time.Minute))
	} else {
		// Fulfilled is still observable: a later authority refund must advance the
		// ticket to cancelled, without reversing inventory or starving later IDs.
		query = query.Where("status IN ?", []int8{SeckillPendingPayment, SeckillPaid, SeckillFulfilled})
	}
	var rows []SeckillOrderRow
	if err := query.Order("id ASC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		scan.after = 0
	}
	return rows, nil
}
func authorityState(ctx context.Context, orders OrderStateClient, voucher string) (*mallv1.SeckillOrderStateReply, error) {
	rpcCtx, cancel := context.WithTimeout(ctx, authorityTimeout)
	defer cancel()
	reply, err := orders.GetSeckillOrderState(rpcCtx, &mallv1.GetSeckillOrderStateReq{OrderNo: voucher})
	if err != nil {
		return nil, err
	}
	if reply == nil {
		return nil, errors.New("seckill authority: nil state")
	}
	if reply.Exists && reply.Kind != 3 {
		return nil, errors.New("seckill authority: order kind mismatch")
	}
	return reply, nil
}
func authorityExpire(ctx context.Context, orders OrderStateClient, voucher string) (bool, error) {
	rpcCtx, cancel := context.WithTimeout(ctx, authorityTimeout)
	defer cancel()
	reply, err := orders.ExpireSeckillOrder(rpcCtx, &mallv1.ExpireSeckillOrderReq{OrderNo: voucher})
	if err != nil {
		return false, err
	}
	if reply == nil {
		return false, errors.New("seckill authority: nil expiry")
	}
	if reply.Expired && (reply.Status != "closed" || reply.ClosedReason != "timeout") {
		return false, errors.New("seckill authority: inconsistent expiry")
	}
	return reply.Expired, nil
}

// RestockIntent is numeric JSON, matching CountPendingOutbox's activity filter.
type RestockIntent struct {
	ActivityID uint64 `json:"activity_id"`
	TenantID   uint64 `json:"tenant_id"`
	Voucher    string `json:"voucher"`
}

// transitionTimeout is shared by sweep and sync. A losing old-state guard changes
// nothing; any SQL/counter/outbox error rolls the entire transition back.
func (s *Store) transitionTimeout(ctx context.Context, row SeckillOrderRow, now time.Time) (bool, error) {
	changed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&SeckillOrderRow{}).Where("id=? AND voucher_no=? AND status=?", row.ID, row.VoucherNo, row.Status).Updates(map[string]any{"status": SeckillTimeout, "updated_at": now})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return nil
		}
		counter := tx.Exec("UPDATE seckill_activities SET sold_stock=sold_stock-1 WHERE id=? AND sold_stock>0", row.ActivityID)
		if counter.Error != nil {
			return counter.Error
		}
		if counter.RowsAffected != 1 {
			return errors.New("seckill timeout: missing or exhausted sold counter")
		}
		b, err := json.Marshal(RestockIntent{ActivityID: row.ActivityID, TenantID: row.TenantID, Voucher: row.VoucherNo})
		if err != nil {
			return err
		}
		if err := s.EnqueueOutboxTx(ctx, tx, row.VoucherNo, OutboxRestock, b, now); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed && err == nil, err
}

// CloseTimedOutSeckill never touches Redis. Candidate age is only a SQL filter;
// mall-order's own CreatedAt+15min and locked Expire arbitration authorize restock.
func (s *Store) CloseTimedOutSeckill(ctx context.Context, orders OrderStateClient, now time.Time, limit int) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if NilClient(orders) {
		return 0, errors.New("seckill timeout: order client required")
	}
	scan := &s.timeoutScan
	scan.mu.Lock()
	defer scan.mu.Unlock()
	rows, err := s.scanTickets(ctx, scan, now, limit, true)
	if err != nil {
		return 0, err
	}
	count := 0
	var result error
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return count, errors.Join(result, err)
		}
		if err := s.legacyAuthorityPolicy(ctx, row); err != nil {
			if errors.Is(err, seckill.ErrPolicyNotReady) {
				// A policy2 ticket belongs to the managed loops; skip it silently
				// instead of logging a permanent failure every pass.
				scan.after = row.ID
				continue
			}
			result = errors.Join(result, err)
			scan.after = row.ID
			continue
		}
		reply, err := authorityState(ctx, orders, row.VoucherNo)
		var expired bool
		if err == nil && reply.Exists {
			expired, err = authorityExpire(ctx, orders, row.VoucherNo)
		}
		if err == nil && expired {
			var changed bool
			changed, err = s.transitionTimeout(ctx, row, now)
			if changed {
				count++
			}
		}
		if err != nil {
			result = errors.Join(result, fmt.Errorf("timeout %s: %w", row.VoucherNo, err))
		}
		scan.after = row.ID
	}
	return count, result
}

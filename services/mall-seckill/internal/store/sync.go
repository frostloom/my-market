package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
)

// SyncTicketStates moves forward only; refunded/user cancellation retains sold
// inventory as agreed. A timeout observation must also pass authority Expire's
// deadline check, then use exactly the same atomic transition as the sweep.
func (s *Store) SyncTicketStates(ctx context.Context, orders OrderStateClient, now time.Time, limit int) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if NilClient(orders) {
		return 0, errors.New("seckill sync: order client required")
	}
	scan := &s.syncScan
	scan.mu.Lock()
	defer scan.mu.Unlock()
	rows, err := s.scanTickets(ctx, scan, now, limit, false)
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
		if err == nil && reply.Exists {
			target := row.Status
			switch reply.Status {
			case "created": // A stale observation must never regress paid -> pending.
			case "paid":
				target = SeckillPaid
			case "fulfilled":
				target = SeckillFulfilled
			case "closed":
				switch reply.ClosedReason {
				case "timeout":
					target = SeckillTimeout
				case "user":
					target = SeckillCancelled
				default:
					err = errors.New("seckill authority: unknown closure reason")
				}
			case "refunded":
				target = SeckillCancelled
			default:
				err = errors.New("seckill authority: unknown order state")
			}
			if err == nil && target == SeckillTimeout {
				// Neither a paid nor fulfilled local snapshot can legitimately time
				// out. Preserve contradictory evidence; never authorize restock.
				if row.Status == SeckillPaid || row.Status == SeckillFulfilled {
					err = errors.New("seckill sync: timeout contradicts paid or fulfilled ticket")
				} else {
					var expired bool
					expired, err = authorityExpire(ctx, orders, row.VoucherNo)
					if err == nil && expired {
						var changed bool
						changed, err = s.transitionTimeout(ctx, row, now)
						if changed {
							count++
						}
					}
				}
			} else if err == nil && target > row.Status {
				res := s.db.WithContext(ctx).Model(&SeckillOrderRow{}).Where("id=? AND status=?", row.ID, row.Status).Updates(map[string]any{"status": target, "updated_at": now})
				err = res.Error
				if err == nil && res.RowsAffected == 1 {
					count++
				}
			}
		}
		if err != nil {
			result = errors.Join(result, fmt.Errorf("sync %s: %w", row.VoucherNo, err))
		}
		scan.after = row.ID
	}
	return count, result
}

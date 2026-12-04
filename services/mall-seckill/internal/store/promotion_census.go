package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

// censusPendingCalls bounds the number of HSCAN calls per pending hash page loop.
const censusPendingCalls = censusBudget/censusPage + 1

// eachTicket visits the activity's tickets in id keyset pages of censusPage. The
// aggregate budget bounds total work under the held activity locks.
func eachTicket(ctx context.Context, tx *gorm.DB, activityID uint64, visit func(SeckillOrderRow) error) error {
	var after uint64
	seen := 0
	for {
		var page []SeckillOrderRow
		if err := tx.WithContext(ctx).Where("activity_id=? AND id>?", activityID, after).Order("id ASC").Limit(censusPage).Find(&page).Error; err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		for _, row := range page {
			seen++
			if seen > censusBudget {
				return fmt.Errorf("%w: ticket census budget exceeded", ErrPromotionRecoveryBlocked)
			}
			if err := visit(row); err != nil {
				return err
			}
		}
		after = page[len(page)-1].ID
		if len(page) < censusPage {
			return nil
		}
	}
}

// eachReturn visits the allocation's returns in id keyset pages of censusPage.
func eachReturn(ctx context.Context, tx *gorm.DB, allocationID uint64, visit func(InventoryReturnRow) error) error {
	return eachReturnBudget(ctx, tx, allocationID, censusPage, returnCensusBudget, visit)
}

// eachReturnBudget is the single paged return walker used by both the census and
// the stopped-replay ledger. Production always passes censusPage/censusBudget;
// tests pass a smaller budget to exercise the real rejection branch without
// seeding a million rows. No global mutable budget exists.
func eachReturnBudget(ctx context.Context, tx *gorm.DB, allocationID uint64, pageSize, budget int, visit func(InventoryReturnRow) error) error {
	if pageSize < 1 || budget < 1 {
		return errors.New("seckill return scan: page and budget must be positive")
	}
	var after uint64
	seen := 0
	for {
		var page []InventoryReturnRow
		if err := tx.WithContext(ctx).Where("allocation_id=? AND id>?", allocationID, after).Order("id ASC").Limit(pageSize).Find(&page).Error; err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		for _, row := range page {
			seen++
			if seen > budget {
				return fmt.Errorf("%w: return census budget exceeded", ErrPromotionRecoveryBlocked)
			}
			if err := visit(row); err != nil {
				return err
			}
		}
		after = page[len(page)-1].ID
		if len(page) < pageSize {
			return nil
		}
	}
}

// eachRestock visits this activity's pending/quarantined restock intents in id
// keyset pages. The SQL join filters by the activity's own tickets so no DB-wide
// pull happens; the payload's activity_id must then agree exactly. A malformed
// in-activity intent blocks the census rather than being skipped.
func eachRestock(ctx context.Context, tx *gorm.DB, activityID uint64, visit func(voucher string) error) error {
	var after uint64
	seen := 0
	for {
		var page []struct {
			ID        uint64
			VoucherNo string
			Payload   []byte
		}
		if err := tx.WithContext(ctx).Table("seckill_outbox AS o").
			Select("o.id,o.voucher_no,o.payload").
			Joins("JOIN seckill_orders AS t ON t.voucher_no=o.voucher_no").
			Where("o.kind=? AND o.status IN ? AND t.activity_id=? AND o.id>?", OutboxRestock, []int8{1, 3}, activityID, after).
			Order("o.id ASC").Limit(censusPage).Find(&page).Error; err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		for _, row := range page {
			seen++
			if seen > censusBudget {
				return fmt.Errorf("%w: restock census budget exceeded", ErrPromotionRecoveryBlocked)
			}
			id, err := payloadActivity(row.Payload)
			if err != nil || id != activityID {
				return fmt.Errorf("%w: restock intent %d cannot be attributed to activity %d", ErrPromotionRecoveryBlocked, row.ID, activityID)
			}
			if err := visit(row.VoucherNo); err != nil {
				return err
			}
		}
		after = page[len(page)-1].ID
		if len(page) < censusPage {
			return nil
		}
	}
}

// deriveCensusLocked computes the trusted census WITHOUT writing anything. It is
// shared by the read-only operator census and the stop path, which calibrates
// derived counters separately under its own transaction.
func (s *Store) deriveCensusLocked(ctx context.Context, tx *gorm.DB, activity *ActivityRow, allocation *AllocationRow, snapshotExpected bool) (stopCensus, error) {
	census := stopCensus{Total: allocation.Total}
	vouchers := make(map[string]bool)
	timeout := make(map[string]bool)
	err := eachTicket(ctx, tx, activity.ID, func(t SeckillOrderRow) error {
		if t.VoucherNo == "" || vouchers[t.VoucherNo] {
			return fmt.Errorf("%w: duplicate/empty ticket voucher", ErrPromotionRecoveryBlocked)
		}
		vouchers[t.VoucherNo] = true
		switch t.Status {
		case SeckillQueued, SeckillPendingPayment:
			census.Live++
		case SeckillPaid, SeckillFulfilled, SeckillCancelled:
			census.Sold++
		case SeckillTimeout:
			timeout[t.VoucherNo] = true
		default:
			return fmt.Errorf("%w: unknown ticket status %d", ErrPromotionRecoveryBlocked, t.Status)
		}
		return nil
	})
	if err != nil {
		return census, err
	}
	// Ledger: kind1 terminal returns and kind2 stop returns both leave the budget.
	returnedUnits := map[string]bool{}
	seen := map[string]bool{}
	err = eachReturn(ctx, tx, allocation.ID, func(r InventoryReturnRow) error {
		if r.Quantity < 1 || r.Quantity > 1000000 {
			return fmt.Errorf("%w: return quantity", ErrPromotionRecoveryBlocked)
		}
		switch r.Kind {
		case 1:
			returnedUnits[r.ReturnKey] = true
			if r.Destination == "ordinary_goods" || r.Destination == "unlimited" {
				census.Returned += r.Quantity
			} else if r.Destination != "activity_pool" {
				return fmt.Errorf("%w: return destination %s", ErrPromotionRecoveryBlocked, r.Destination)
			}
		case 2:
			census.Returned += r.Quantity
		default:
			return fmt.Errorf("%w: return kind %d", ErrPromotionRecoveryBlocked, r.Kind)
		}
		identity := fmt.Sprintf("%d:%s", r.Kind, r.ReturnKey)
		if seen[identity] {
			return fmt.Errorf("%w: duplicate return identity", ErrPromotionRecoveryBlocked)
		}
		seen[identity] = true
		return nil
	})
	if err != nil {
		return census, err
	}
	for voucher := range timeout {
		if !returnedUnits[voucher] {
			census.ClosedAwaiting++
		}
	}
	meta, present, err := seckill.ReadManagedMeta(ctx, s.promotionRedis, activity.ID)
	if err != nil {
		return census, fmt.Errorf("%w: %v", ErrPromotionRecoveryBlocked, err)
	}
	if !snapshotExpected && present {
		return census, fmt.Errorf("%w: unexpected managed snapshot", ErrPromotionRecoveryBlocked)
	}
	if present {
		census.HasSnapshot = true
		// The gate CAS advanced the Redis version; accept either the SQL version
		// (before stop) or the next version with status 3 (after the gate closed).
		versionOK := meta.PromotionVersion == activity.PromotionVersion || (meta.Status == 3 && meta.PromotionVersion == activity.PromotionVersion+1)
		if !versionOK || meta.AllocationID != allocation.ID || meta.GoodsID != activity.GoodsID || meta.AllocationSource != allocation.Source || meta.PriceCent != activity.PriceCent || meta.OrdinaryPrice != activity.OrdinaryPriceCent || meta.StartAtMS != activity.StartAt.UnixMilli() || meta.EndAtMS != activity.EndAt.UnixMilli() {
			return census, fmt.Errorf("%w: managed meta does not match SQL", ErrPromotionRecoveryBlocked)
		}
		pending, err := s.readPendingVouchers(ctx, s.promotionRedis, activity.ID, vouchers)
		if err != nil {
			return census, err
		}
		census.Live += uint64(pending)
		stock, err := s.readStock(ctx, s.promotionRedis, activity.ID)
		if err != nil {
			return census, err
		}
		census.RedisRemain = stock
		unapplied, err := s.countUnappliedRestocks(ctx, tx, activity.ID, s.promotionRedis)
		if err != nil {
			return census, err
		}
		census.UnappliedRestk = unapplied
		// Independent Redis invariant: every unit currently deducted from Redis is
		// live, sold, awaiting an unapplied restock, or terminally returned (terminal
		// returns never restock Redis). A closed unit whose restock already applied is
		// back in Redis stock and is not deducted; an unapplied one is counted here.
		deducted := census.Live + census.Sold + census.UnappliedRestk + census.Returned
		if census.Total < deducted || census.RedisRemain != census.Total-deducted {
			return census, fmt.Errorf("%w: redis=%d total=%d live=%d sold=%d restock=%d returned=%d", ErrPromotionRecoveryBlocked, census.RedisRemain, census.Total, census.Live, census.Sold, census.UnappliedRestk, census.Returned)
		}
	} else if census.Live != 0 || census.Sold != 0 || allocation.Reserved != 0 || allocation.Sold != 0 {
		return census, fmt.Errorf("%w: no snapshot but SQL has live/sold units", ErrPromotionRecoveryBlocked)
	}
	if census.Returned != allocation.Returned {
		return census, fmt.Errorf("%w: ledger=%d counter=%d", ErrPromotionRecoveryBlocked, census.Returned, allocation.Returned)
	}
	return census, nil
}

// censusLocked is the stop-path census: derive plus a locked calibration of the
// derived reserved/sold counters. The calibration is guarded by the allocation
// version so a future caller outside the lock cannot silently no-op.
func (s *Store) censusLocked(ctx context.Context, tx *gorm.DB, activity *ActivityRow, allocation *AllocationRow, snapshotExpected bool) (stopCensus, error) {
	census, err := s.deriveCensusLocked(ctx, tx, activity, allocation, snapshotExpected)
	if err != nil {
		return census, err
	}
	calibratedReserved := census.Live + census.ClosedAwaiting
	if allocation.Reserved != calibratedReserved || allocation.Sold != census.Sold {
		result := tx.Model(&AllocationRow{}).Where("id=? AND version=?", allocation.ID, allocation.Version).
			Updates(map[string]any{"reserved": calibratedReserved, "sold": census.Sold})
		if result.Error != nil {
			return census, result.Error
		}
		if result.RowsAffected != 1 {
			return census, fmt.Errorf("%w: allocation calibration not applied", ErrPromotionState)
		}
	}
	return census, nil
}

// CensusResult is the operator-visible outcome of one managed census pass. It is
// strictly read-only: differences are reported, never auto-repaired into stock or
// allocation counters.
type CensusResult struct {
	ActivityID uint64
	Trusted    bool
	Census     stopCensus
	Detail     string
}

// CensusManaged reports the trusted census of a managed activity under
// goods→activity→allocation locks. It derives only; it never writes stock,
// allocation counters or any other row.
func (s *Store) CensusManaged(ctx context.Context, id uint64, now time.Time) (CensusResult, error) {
	if id == 0 || id > maxExactID || now.IsZero() {
		return CensusResult{}, errors.New("seckill census: activity and timestamp required")
	}
	if seckill.NilCmdable(s.promotionRedis) {
		return CensusResult{}, ErrPromotionNotReady
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	result := CensusResult{ActivityID: id}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var goodsID uint64
		if err := tx.Table("seckill_activities").Select("goods_id").Where("id=?", id).Scan(&goodsID).Error; err != nil {
			return err
		}
		if goodsID == 0 {
			return ErrNotFound
		}
		if _, err := mallsale.LockGoods(tx, []uint64{goodsID}); err != nil {
			return err
		}
		activity, err := lockActivity(tx, id)
		if err != nil {
			return err
		}
		if activity.PolicyVersion != 2 || activity.AllocationID == 0 {
			return fmt.Errorf("%w: activity %d is not managed", ErrPromotionState, id)
		}
		var allocation AllocationRow
		if err := tx.Clauses(lockUpdate()).Where("id=?", activity.AllocationID).Take(&allocation).Error; err != nil {
			return err
		}
		_, present, err := seckill.ReadManagedMeta(ctx, s.promotionRedis, id)
		if err != nil {
			result.Detail = err.Error()
			return nil
		}
		census, err := s.deriveCensusLocked(ctx, tx, activity, &allocation, present)
		if err != nil {
			result.Detail = err.Error()
			return nil
		}
		result.Trusted = true
		result.Census = census
		return nil
	})
	if err != nil {
		return CensusResult{}, err
	}
	return result, nil
}

// readPendingVouchers counts Redis-only pending events that are not yet
// persisted, using bounded HSCAN pages. Each voucher snapshot must decode exactly
// and belong to this activity; the buyer mark must own it. A persisted voucher
// that still has a pending hash entry counts once (SQL), not twice.
func (s *Store) readPendingVouchers(ctx context.Context, rdb redis.Cmdable, activityID uint64, persisted map[string]bool) (int, error) {
	typ, err := rdb.Type(ctx, seckill.PendingKey(activityID)).Result()
	if err != nil {
		return 0, err
	}
	if typ == "none" {
		return 0, nil
	}
	if typ != "hash" {
		return 0, fmt.Errorf("%w: pending key type %s", ErrPromotionRecoveryBlocked, typ)
	}
	count := 0
	seenVouchers := map[string]bool{}
	entries := 0
	var cursor uint64
	for calls := 0; ; calls++ {
		if calls > censusPendingCalls {
			return 0, fmt.Errorf("%w: pending scan budget exceeded", ErrPromotionRecoveryBlocked)
		}
		values, next, err := rdb.HScan(ctx, seckill.PendingKey(activityID), cursor, "*", censusPage).Result()
		if err != nil {
			return 0, err
		}
		for i := 0; i+1 < len(values); i += 2 {
			voucher, raw := values[i], values[i+1]
			entries++
			if entries > censusBudget {
				return 0, fmt.Errorf("%w: pending census budget exceeded", ErrPromotionRecoveryBlocked)
			}
			if seenVouchers[voucher] {
				continue
			}
			seenVouchers[voucher] = true
			ev, err := DecodeOrderEvent([]byte(raw))
			if err != nil || ev.Voucher != voucher || ev.ActivityID != activityID {
				return 0, fmt.Errorf("%w: malformed pending voucher %s", ErrPromotionRecoveryBlocked, voucher)
			}
			if persisted[voucher] {
				// Already represented by its SQL ticket; the handoff cleanup is pending.
				continue
			}
			owner, err := rdb.HGet(ctx, seckill.BuyerKey(activityID), strconv.FormatUint(ev.TenantID, 10)).Result()
			if err != nil || owner != voucher {
				return 0, fmt.Errorf("%w: pending buyer ownership %s", ErrPromotionRecoveryBlocked, voucher)
			}
			count++
		}
		if next == 0 {
			return count, nil
		}
		cursor = next
	}
}

// countUnappliedRestocks counts timeout units whose Redis restock Set marker is
// not yet present. Rows are filtered by activity in SQL (see eachRestock); a
// wrong-typed marker is corrupt and blocks the census.
func (s *Store) countUnappliedRestocks(ctx context.Context, tx *gorm.DB, activityID uint64, rdb redis.Cmdable) (uint64, error) {
	typ, err := rdb.Type(ctx, seckill.RestockKey(activityID)).Result()
	if err != nil {
		return 0, err
	}
	if typ != "none" && typ != "set" {
		return 0, fmt.Errorf("%w: restock marker type %s", ErrPromotionRecoveryBlocked, typ)
	}
	var count uint64
	err = eachRestock(ctx, tx, activityID, func(voucher string) error {
		if typ == "set" {
			applied, err := rdb.SIsMember(ctx, seckill.RestockKey(activityID), voucher).Result()
			if err != nil {
				return err
			}
			if applied {
				return nil
			}
		}
		count++
		return nil
	})
	return count, err
}

func (s *Store) readStock(ctx context.Context, rdb redis.Cmdable, activityID uint64) (uint64, error) {
	typ, err := rdb.Type(ctx, seckill.StockKey(activityID)).Result()
	if err != nil {
		return 0, err
	}
	if typ != "string" {
		return 0, fmt.Errorf("%w: stock key type %s", ErrPromotionRecoveryBlocked, typ)
	}
	raw, err := rdb.Get(ctx, seckill.StockKey(activityID)).Result()
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || n > 1000000 {
		return 0, fmt.Errorf("%w: stock value", ErrPromotionRecoveryBlocked)
	}
	return n, nil
}

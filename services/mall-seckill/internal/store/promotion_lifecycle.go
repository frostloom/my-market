package store

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	mysqldrv "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	// ErrPromotionNotReady rejects managed prepare/stop while no explicit Redis
	// dependency was injected. It is a visible operational error, never a silent
	// ordinary fallback.
	ErrPromotionNotReady = errors.New("seckill promotion: managed Redis dependency is not configured")
	// ErrPromotionState reports SQL/Redis state that cannot authorize the managed
	// lifecycle. It keeps the gate closed and surfaces recovery work.
	ErrPromotionState = errors.New("seckill promotion: managed lifecycle state is not actionable")
	// ErrPromotionReturnConflict rejects a return whose identity already exists
	// with a different quantity/destination, or an unauthorized return payload.
	ErrPromotionReturnConflict = errors.New("seckill promotion: inventory return identity conflict")
	// ErrPromotionRecoveryBlocked reports an untrustworthy census. The gate stays
	// closed, no stock is written and recovery must be inspected by an operator.
	ErrPromotionRecoveryBlocked = errors.New("seckill promotion: recovery blocked by untrusted census")
	// ErrPromotionRejected is a deterministic, non-retryable prepare rejection:
	// stopped/foreign version, missing intent or snapshot drift. The broker adapter
	// must durably isolate it before ACK so it cannot redeliver forever. It is
	// deliberately distinct from ErrPromotionState (undecidable local state), which
	// stays unacknowledged for a retry after repair.
	ErrPromotionRejected = errors.New("seckill promotion: prepare rejected by durable state")
)

// censusPage bounds every census scan page; censusBudget bounds the aggregate
// number of tickets/restock rows examined under the activity locks.
const (
	censusPage   = 100
	censusBudget = 1000000
	// returnCensusBudget allows one extra row beyond the unit ceiling: the maximum
	// finite quantity (1,000,000) can produce 1,000,000 per-voucher unit returns
	// plus the single kind2 stop-budget return. Tickets and restocks stay at
	// censusBudget; only the return-ledger walker widens.
	returnCensusBudget = censusBudget + 1
)

// CampaignEndPayload is the durable Go→Trade command that closes one allocated
// campaign and returns its still-sellable remainder to ordinary stock.
type CampaignEndPayload struct {
	ActivityID       uint64 `json:"activity_id"`
	AllocationID     uint64 `json:"allocation_id"`
	PromotionVersion uint64 `json:"promotion_version"`
}

func lockUpdate() clause.Locking { return clause.Locking{Strength: "UPDATE"} }

// prepareIntentID is the frozen durable intent identity of one promotion version.
func prepareIntentID(activityID, version uint64) string {
	return fmt.Sprintf("promotion.prepare:%d:%d", activityID, version)
}

// promotionIntent is the parsed durable prepare intent. It is the only prepare
// source: every field is read from SQL, never re-read from goods.
type promotionIntent struct {
	PayloadRaw string
	EventType  string
	Topic      string
	Aggregate  string
	Schema     uint32
	Version    uint64
	Payload    PreparePayload
}

// loadPrepareIntent reads and validates the exact immutable intent for one
// activity/version. A missing row reports found=false; malformed identity is a
// hard error so the caller never guesses. lock selects FOR UPDATE for callers
// inside the prepare transaction (goods→activity→allocation→outbox order).
func loadPrepareIntent(ctx context.Context, db *gorm.DB, activityID, version uint64, lock bool) (promotionIntent, bool, error) {
	var intent promotionIntent
	var row struct {
		EventType, Topic, AggregateID string
		SchemaVersion                 uint32
		AggregateVersion              uint64
		PayloadRaw                    []byte
	}
	q := db.WithContext(ctx).Table("mall_message_outbox").
		Select("event_type,topic,aggregate_id,schema_version,aggregate_version,payload_raw")
	if lock {
		q = q.Clauses(lockUpdate())
	}
	err := q.Where("event_id=?", prepareIntentID(activityID, version)).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return intent, false, nil
	}
	if err != nil {
		return intent, false, err
	}
	if row.EventType != seckill.PromotionPrepareEventType || row.Topic != seckill.PromotionTopic || row.AggregateID != strconv.FormatUint(activityID, 10) || row.SchemaVersion != 1 || row.AggregateVersion != version {
		return intent, false, fmt.Errorf("%w: prepare intent identity", ErrPromotionRejected)
	}
	var p PreparePayload
	if err := json.Unmarshal(row.PayloadRaw, &p); err != nil {
		return intent, false, fmt.Errorf("%w: prepare payload: %v", ErrPromotionRejected, err)
	}
	if p.SchemaVersion != 1 || p.ActivityID != activityID || p.PromotionVersion != version || p.AllocationID == 0 || (p.AllocationSource != "finite_goods" && p.AllocationSource != "unlimited") || p.Quantity < 1 || p.Quantity > 1000000 {
		return intent, false, fmt.Errorf("%w: prepare payload fields", ErrPromotionRejected)
	}
	if p.StartAtMs <= 0 || p.EndAtMs <= p.StartAtMs || p.EffectiveDeadlineMs != p.EndAtMs || p.OrdinaryPriceCent < 1 || p.SeckillPriceCent < 1 || p.SeckillPriceCent > p.OrdinaryPriceCent {
		return intent, false, fmt.Errorf("%w: prepare payload window/price", ErrPromotionRejected)
	}
	if p.ItemType != 1 && p.ItemType != 2 {
		return intent, false, fmt.Errorf("%w: prepare payload item type", ErrPromotionRejected)
	}
	intent = promotionIntent{PayloadRaw: string(row.PayloadRaw), EventType: row.EventType, Topic: row.Topic, Aggregate: row.AggregateID, Schema: row.SchemaVersion, Version: row.AggregateVersion, Payload: p}
	return intent, true, nil
}

// prepareMatchesSQL re-validates the frozen intent against the current locked
// SQL rows. Goods/activity/allocation identity, quantity/source/version and the
// goods pointer must all agree; any drift refuses the prepare before Redis.
func prepareMatchesSQL(activity *ActivityRow, allocation *AllocationRow, goods *mallsale.GoodsRow, p PreparePayload) error {
	if activity.ID != p.ActivityID || activity.GoodsID != p.GoodsID || activity.PolicyVersion != 2 || activity.AllocationID != p.AllocationID || activity.AllocationSource != p.AllocationSource || activity.PromotionVersion != p.PromotionVersion {
		return fmt.Errorf("%w: activity identity/version", ErrPromotionRejected)
	}
	if activity.TotalStock != p.Quantity || activity.PriceCent != p.SeckillPriceCent || activity.OrdinaryPriceCent != p.OrdinaryPriceCent || activity.StartAt.UnixMilli() != p.StartAtMs || activity.EndAt.UnixMilli() != p.EndAtMs || activity.EffectiveDeadlineMs != p.EffectiveDeadlineMs {
		return fmt.Errorf("%w: activity snapshot", ErrPromotionRejected)
	}
	if activity.PromotionState != mallsale.StatePreparing && activity.PromotionState != mallsale.StateActive {
		return fmt.Errorf("%w: activity promotion state %d", ErrPromotionState, activity.PromotionState)
	}
	if allocation.ID != p.AllocationID || allocation.ActivityID != p.ActivityID || allocation.GoodsID != p.GoodsID || allocation.Source != p.AllocationSource || allocation.Total != uint64(p.Quantity) || allocation.Version != p.PromotionVersion {
		return fmt.Errorf("%w: allocation identity", ErrPromotionRejected)
	}
	if allocation.Reserved > allocation.Total || allocation.Sold > allocation.Total-allocation.Reserved || allocation.Returned > allocation.Total-allocation.Reserved-allocation.Sold {
		return fmt.Errorf("%w: allocation counters", ErrPromotionState)
	}
	if goods.ID != p.GoodsID || goods.ActivePromotionID != p.ActivityID || goods.SaleModeVersion == 0 {
		return fmt.Errorf("%w: goods pointer", ErrPromotionRejected)
	}
	// Fulfillment type/face/bonus/ordinary price are frozen in the payload at
	// configure time; prepare must NOT re-read them from the current goods row, so
	// later merchant edits cannot drift the accepted snapshot.
	return nil
}

// PreparePromotion applies the durable prepare intent to Redis. It holds
// goods→activity→allocation→outbox locks, re-validates the frozen intent against
// SQL, creates the managed snapshot with status=preparing, and commits the SQL
// preparing→active transition in the same transaction. Redis activation is a
// separate exact-version CAS after commit: a crash between them leaves the gate
// closed and a retry converges because both steps are idempotent.
func (s *Store) PreparePromotion(ctx context.Context, id uint64) error {
	if id == 0 || id > maxExactID {
		return mallerr.E(mallerr.CodeInvalidParam, false, "活动 ID 不在精确整数范围")
	}
	if seckill.NilCmdable(s.promotionRedis) {
		return ErrPromotionNotReady
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	var version uint64
	var activate bool
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var opErr error
		version, activate, opErr = s.prepareLocked(ctx, tx, id)
		return opErr
	})
	if err != nil {
		return err
	}
	if !activate {
		return nil
	}
	// SQL is durably active. Publishing the Redis gate is a version CAS; a failure
	// leaves it closed (preparing) and the caller retries idempotently.
	_, err = seckill.ActivateManaged(ctx, s.promotionRedis, id, version)
	return err
}

func (s *Store) prepareLocked(ctx context.Context, tx *gorm.DB, id uint64) (version uint64, activate bool, err error) {
	// goods_id is immutable; read it unlocked only to establish the lock order
	// goods→activity→allocation. Every business decision uses the locked rows.
	var goodsID uint64
	if err := tx.WithContext(ctx).Table("seckill_activities").Select("goods_id").Where("id=?", id).Scan(&goodsID).Error; err != nil {
		return 0, false, err
	}
	if goodsID == 0 {
		return 0, false, ErrNotFound
	}
	goodsRows, err := mallsale.LockGoods(tx, []uint64{goodsID})
	if err != nil {
		return 0, false, err
	}
	activity, err := lockActivity(tx, id)
	if err != nil {
		return 0, false, err
	}
	if activity.PolicyVersion != 2 || activity.AllocationID == 0 {
		return 0, false, fmt.Errorf("%w: activity %d is not a managed promotion", ErrPromotionRejected, id)
	}
	if activity.PromotionState == mallsale.StateStopped {
		return 0, false, fmt.Errorf("%w: activity %d already stopped", ErrPromotionRejected, id)
	}
	if activity.PromotionState == mallsale.StateRecoveryBlocked {
		// Recovery-blocked is retryable after operator repair, not a permanent
		// poison: keep it unacknowledged so a later prepare can converge.
		return 0, false, fmt.Errorf("%w: activity %d recovery blocked", ErrPromotionState, id)
	}
	var allocation AllocationRow
	if err := tx.Clauses(lockUpdate()).Where("id=?", activity.AllocationID).Take(&allocation).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, false, fmt.Errorf("%w: allocation %d missing", ErrPromotionState, activity.AllocationID)
		}
		return 0, false, err
	}
	intent, found, err := loadPrepareIntent(ctx, tx, id, activity.PromotionVersion, true)
	if err != nil {
		return 0, false, err
	}
	if !found {
		return 0, false, fmt.Errorf("%w: prepare intent %d missing", ErrPromotionRejected, id)
	}
	if err := prepareMatchesSQL(activity, &allocation, &goodsRows[0], intent.Payload); err != nil {
		return 0, false, err
	}
	if _, err := seckill.PrepareManaged(ctx, s.promotionRedis, seckill.ManagedPrepare{
		ActivityID:          intent.Payload.ActivityID,
		GoodsID:             intent.Payload.GoodsID,
		PriceCent:           intent.Payload.SeckillPriceCent,
		FaceCent:            intent.Payload.FaceCent,
		BonusCent:           intent.Payload.BonusCent,
		ItemType:            intent.Payload.ItemType,
		StartAtMs:           intent.Payload.StartAtMs,
		EndAtMs:             intent.Payload.EndAtMs,
		AllocationID:        intent.Payload.AllocationID,
		AllocationSource:    intent.Payload.AllocationSource,
		Total:               uint64(intent.Payload.Quantity),
		PromotionVersion:    intent.Payload.PromotionVersion,
		OrdinaryPriceCent:   intent.Payload.OrdinaryPriceCent,
		EffectiveDeadlineMs: intent.Payload.EffectiveDeadlineMs,
	}); err != nil {
		return 0, false, err
	}
	if activity.PromotionState == mallsale.StateActive && activity.Status == 2 {
		// Already committed; still publish the gate (idempotent CAS) in case the
		// previous activation failed after the SQL commit.
		return activity.PromotionVersion, true, nil
	}
	if activity.PromotionState != mallsale.StatePreparing || activity.Status != 1 {
		return 0, false, fmt.Errorf("%w: activity %d state=%d status=%d", ErrPromotionState, id, activity.PromotionState, activity.Status)
	}
	if goodsRows[0].SaleMode != mallsale.Preparing || goodsRows[0].SaleModeVersion == math.MaxUint64 {
		return 0, false, fmt.Errorf("%w: goods mode/version", ErrPromotionState)
	}
	// SQL activation and the goods pointer version increment are one transaction.
	if err := tx.Model(&ActivityRow{}).Where("id=? AND promotion_state=? AND promotion_version=?", id, mallsale.StatePreparing, activity.PromotionVersion).
		Updates(map[string]any{"promotion_state": mallsale.StateActive, "status": int8(2), "redis_key": seckill.StockKey(id)}).Error; err != nil {
		return 0, false, err
	}
	if err := tx.Table("goods").Where("id=? AND sale_mode=?", goodsID, mallsale.Preparing).
		Updates(map[string]any{"sale_mode": mallsale.Promotion, "sale_mode_version": goodsRows[0].SaleModeVersion + 1}).Error; err != nil {
		return 0, false, err
	}
	return activity.PromotionVersion, true, nil
}

// StopPromotion closes a managed promotion. It locks goods→activity→allocation,
// fixes D=min(end_at, server now), CAS-closes the Redis gate, then runs a bounded
// immutable-voucher census under the same locks. Only budget no unit can ever
// consume is returned, once, as kind2 stop:<activityID>; a differing or
// untrustworthy census keeps the gate closed and reports recovery_blocked.
func (s *Store) StopPromotion(ctx context.Context, id, expectedVersion uint64, now time.Time) error {
	if id == 0 || id > maxExactID || expectedVersion == 0 || expectedVersion > maxExactID {
		return mallerr.E(mallerr.CodeInvalidParam, false, "活动 ID 或版本无效")
	}
	if now.IsZero() || now.UnixMilli() <= 0 || now.UnixMilli() > mallsale.MaxEpochMS {
		return mallerr.E(mallerr.CodeInvalidParam, false, "停止时间无效")
	}
	if seckill.NilCmdable(s.promotionRedis) {
		return ErrPromotionNotReady
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	var blocked error
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var opErr error
		blocked, opErr = s.stopLocked(ctx, tx, id, expectedVersion, now)
		return opErr
	})
	if err != nil {
		return err
	}
	return blocked
}

// stopCensus is the trusted SQL/Redis accounting snapshot of one managed activity.
type stopCensus struct {
	Total          uint64
	Returned       uint64
	Live           uint64 // SQL queued/pending_payment + Redis-only pending, deduped
	Sold           uint64 // paid/fulfilled/cancelled inventory units
	ClosedAwaiting uint64 // timeout tickets with no kind1 return yet
	UnappliedRestk uint64 // timeout units whose Redis restock intent has not applied
	RedisRemain    uint64
	HasSnapshot    bool
}

func (c stopCensus) unused() (uint64, error) {
	used := c.Live + c.Sold + c.ClosedAwaiting
	if c.Returned > c.Total || used > c.Total-c.Returned {
		return 0, fmt.Errorf("%w: returned=%d live=%d sold=%d closed=%d total=%d", ErrPromotionRecoveryBlocked, c.Returned, c.Live, c.Sold, c.ClosedAwaiting, c.Total)
	}
	return c.Total - c.Returned - used, nil
}

func (s *Store) stopLocked(ctx context.Context, tx *gorm.DB, id, expectedVersion uint64, now time.Time) (blocked, resultErr error) {
	var goodsID uint64
	if err := tx.WithContext(ctx).Table("seckill_activities").Select("goods_id").Where("id=?", id).Scan(&goodsID).Error; err != nil {
		return nil, err
	}
	if goodsID == 0 {
		return nil, ErrNotFound
	}
	goodsRows, err := mallsale.LockGoods(tx, []uint64{goodsID})
	if err != nil {
		return nil, err
	}
	activity, err := lockActivity(tx, id)
	if err != nil {
		return nil, err
	}
	if activity.PolicyVersion != 2 || activity.AllocationID == 0 {
		return nil, fmt.Errorf("%w: activity %d is not managed", ErrPromotionState, id)
	}
	var allocation AllocationRow
	if err := tx.Clauses(lockUpdate()).Where("id=?", activity.AllocationID).Take(&allocation).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w: allocation missing", ErrPromotionState)
		}
		return nil, err
	}
	// Idempotent replay of an already committed stop: prove it by the ledger and
	// return no-op. D never moves forward. Only the stop request's own expected
	// version (the pre-stop version) or the committed version is a replay; a stale
	// or foreign version is a conflict.
	if activity.PromotionState == mallsale.StateStopped {
		if expectedVersion != activity.PromotionVersion && expectedVersion+1 != activity.PromotionVersion {
			return nil, mallerr.E(mallerr.CodeIdempotencyConflict, false, "活动已停止且版本不匹配")
		}
		if err := verifyStopLedger(ctx, tx, &allocation); err != nil {
			return err, nil
		}
		return nil, nil
	}
	// A previously blocked stop committed promotion_state=4 with the earliest D.
	// Retrying must reuse that D and the existing Redis version fence: never
	// re-advance the gate or reactivate the activity.
	if activity.PromotionState == mallsale.StateRecoveryBlocked {
		if expectedVersion != activity.PromotionVersion && expectedVersion+1 != activity.PromotionVersion {
			return nil, mallerr.E(mallerr.CodeIdempotencyConflict, false, "活动恢复阻断且版本不匹配")
		}
		D := activity.StopAtMs
		if D <= 0 {
			D = minDeadline(activity.EndAt.UnixMilli(), now.UnixMilli())
		}
		if D <= 0 || D > mallsale.MaxEpochMS {
			return nil, fmt.Errorf("%w: stop deadline", ErrPromotionState)
		}
		return s.finishBlockedStop(ctx, tx, activity, &allocation, &goodsRows[0], D)
	}
	if activity.PromotionVersion != expectedVersion {
		return nil, mallerr.E(mallerr.CodeIdempotencyConflict, false, "活动停止版本不匹配")
	}
	if activity.PromotionState != mallsale.StatePreparing && activity.PromotionState != mallsale.StateActive {
		return nil, fmt.Errorf("%w: activity state %d", ErrPromotionState, activity.PromotionState)
	}
	endMs := activity.EndAt.UnixMilli()
	D := minDeadline(endMs, now.UnixMilli())
	if existing := activity.StopAtMs; existing > 0 && existing < D {
		D = existing
	}
	if D <= 0 || D > mallsale.MaxEpochMS {
		return nil, fmt.Errorf("%w: stop deadline", ErrPromotionState)
	}
	if activity.PromotionVersion == math.MaxUint64 {
		return nil, fmt.Errorf("%w: promotion version exhausted", ErrPromotionState)
	}
	nextVersion := activity.PromotionVersion + 1
	owner, err := randomOwner()
	if err != nil {
		return nil, err
	}
	gate, err := seckill.StopManagedGate(ctx, s.promotionRedis, id, activity.PromotionVersion, nextVersion, D, owner)
	if err != nil {
		if errors.Is(err, seckill.ErrPromotionVersion) {
			return fmt.Errorf("%w: %v", ErrPromotionRecoveryBlocked, err), nil
		}
		return nil, err
	}
	// A retry after an ambiguous SQL commit re-enters with a fresh (later) server
	// clock. The Redis gate retains the earliest stop instant, so clamp D to it and
	// never move the durable deadline forward.
	if meta, present, metaErr := seckill.ReadManagedMeta(ctx, s.promotionRedis, id); metaErr == nil && present && meta.StopAtMS > 0 && meta.StopAtMS < D {
		D = meta.StopAtMS
	}
	// The census runs under the held locks after the gate closed. No pending can
	// move into SQL meanwhile, and no buyer can enter a closed gate.
	census, censusErr := s.censusLocked(ctx, tx, activity, &allocation, gate != seckill.StopGateAbsent)
	var unused uint64
	if censusErr == nil {
		unused, censusErr = census.unused()
	}
	if censusErr != nil {
		if errors.Is(censusErr, ErrPromotionRecoveryBlocked) {
			// Persist the durable recovery_blocked state (state4 + earliest D) with
			// returns/stock/allocation untouched, then surface the error AFTER commit.
			if err := s.commitBlockedStop(ctx, tx, activity, D, nextVersion); err != nil {
				return nil, err
			}
			return censusErr, nil
		}
		// A SQL/dependency failure rolls back; the gate stays closed.
		return nil, censusErr
	}
	if unused > 0 {
		// A failed return write is a SQL error: roll back and keep the gate closed.
		if err := s.writeStopReturnTx(ctx, tx, activity, &allocation, &goodsRows[0], unused, D); err != nil {
			return nil, err
		}
	}
	// Mark stopped even without a Redis snapshot (preparing cancel). The durable
	// return ledger (possibly absent when unused is zero) and version increment are
	// the recovery proof.
	if err := s.updateActivityStopTx(tx, activity, D, nextVersion, mallsale.StateStopped); err != nil {
		return nil, err
	}
	if goodsRows[0].SaleModeVersion == math.MaxUint64 {
		return nil, fmt.Errorf("%w: goods version exhausted", ErrPromotionState)
	}
	// Ordinary mode is restored; the activity pointer/metadata stay for recovery.
	result := tx.Table("goods").Where("id=? AND sale_mode IN ? AND sale_mode_version=?", goodsID, []int8{mallsale.Preparing, mallsale.Promotion}, goodsRows[0].SaleModeVersion).
		Updates(map[string]any{"sale_mode": mallsale.Ordinary, "sale_mode_version": goodsRows[0].SaleModeVersion + 1})
	if result.Error != nil {
		return nil, result.Error
	}
	if result.RowsAffected != 1 {
		return nil, fmt.Errorf("%w: goods stop transition not applied", ErrPromotionState)
	}
	if err := s.enqueueCampaignEndTx(ctx, tx, activity, &allocation, nextVersion, D); err != nil {
		return nil, err
	}
	return nil, nil
}

func minDeadline(a, b int64) int64 {
	if b < a {
		return b
	}
	return a
}

// updateActivityStopTx advances the stop version and fixes D. The exact-version
// guard makes a concurrent/stale writer a visible failure rather than a silent
// no-op; an unchanged-but-already-correct row (MySQL reports changed rows) is an
// idempotent success only when the reread matches the requested target exactly.
func (s *Store) updateActivityStopTx(tx *gorm.DB, activity *ActivityRow, D int64, nextVersion uint64, state int8) error {
	result := tx.Model(&ActivityRow{}).Where("id=? AND promotion_version=?", activity.ID, activity.PromotionVersion).
		Updates(map[string]any{
			"promotion_state":       state,
			"status":                int8(3),
			"stop_at_ms":            D,
			"effective_deadline_ms": D,
			"promotion_version":     nextVersion,
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 1 {
		return nil
	}
	var row ActivityRow
	if err := tx.Where("id=?", activity.ID).Take(&row).Error; err != nil {
		return err
	}
	if row.PromotionState == state && row.PromotionVersion == nextVersion && row.StopAtMs == D && row.EffectiveDeadlineMs == D && row.Status == 3 {
		return nil
	}
	return fmt.Errorf("%w: stop state transition not applied", ErrPromotionState)
}

// commitBlockedStop persists the durable recovery_blocked outcome. It touches only
// the activity row: returns, stock and allocation stay exactly as they were, so a
// later operator repair can retry the stop against an unchanged census.
func (s *Store) commitBlockedStop(ctx context.Context, tx *gorm.DB, activity *ActivityRow, D int64, nextVersion uint64) error {
	return s.updateActivityStopTx(tx, activity, D, nextVersion, mallsale.StateRecoveryBlocked)
}

// finishBlockedStop retries a recovery_blocked stop using its committed earliest
// D and the existing Redis version fence. It never re-advances the gate; on a now
// trusted census it writes the single stop return and converges to stopped.
func (s *Store) finishBlockedStop(ctx context.Context, tx *gorm.DB, activity *ActivityRow, allocation *AllocationRow, goods *mallsale.GoodsRow, D int64) (blocked, resultErr error) {
	_, present, err := seckill.ReadManagedMeta(ctx, s.promotionRedis, activity.ID)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPromotionRecoveryBlocked, err), nil
	}
	census, censusErr := s.censusLocked(ctx, tx, activity, allocation, present)
	var unused uint64
	if censusErr == nil {
		unused, censusErr = census.unused()
	}
	if censusErr != nil {
		if errors.Is(censusErr, ErrPromotionRecoveryBlocked) {
			// Keep state4; only refresh the earliest D (never forward).
			if err := s.updateActivityStopTx(tx, activity, D, activity.PromotionVersion, mallsale.StateRecoveryBlocked); err != nil {
				return nil, err
			}
			return censusErr, nil
		}
		return nil, censusErr
	}
	if unused > 0 {
		if err := s.writeStopReturnTx(ctx, tx, activity, allocation, goods, unused, D); err != nil {
			return nil, err
		}
	}
	if err := s.updateActivityStopTx(tx, activity, D, activity.PromotionVersion, mallsale.StateStopped); err != nil {
		return nil, err
	}
	if goods.SaleModeVersion == math.MaxUint64 {
		return nil, fmt.Errorf("%w: goods version exhausted", ErrPromotionState)
	}
	result := tx.Table("goods").Where("id=? AND sale_mode IN ? AND sale_mode_version=?", activity.GoodsID, []int8{mallsale.Preparing, mallsale.Promotion}, goods.SaleModeVersion).
		Updates(map[string]any{"sale_mode": mallsale.Ordinary, "sale_mode_version": goods.SaleModeVersion + 1})
	if result.Error != nil {
		return nil, result.Error
	}
	if result.RowsAffected != 1 {
		return nil, fmt.Errorf("%w: goods stop transition not applied", ErrPromotionState)
	}
	if err := s.enqueueCampaignEndTx(ctx, tx, activity, allocation, activity.PromotionVersion, D); err != nil {
		return nil, err
	}
	return nil, nil
}

// enqueueCampaignEndTx joins the stop transaction. A failed insert rolls back
// the local stop; a retry reuses the same stable event identity.
func (s *Store) enqueueCampaignEndTx(ctx context.Context, tx *gorm.DB, activity *ActivityRow, allocation *AllocationRow, promotionVersion uint64, occurredAtMs int64) error {
	if tx == nil || activity == nil || allocation == nil || activity.ID == 0 || allocation.ID == 0 ||
		allocation.ActivityID != activity.ID || promotionVersion == 0 || occurredAtMs <= 0 {
		return fmt.Errorf("%w: campaign-end identity", ErrPromotionState)
	}
	payload, err := json.Marshal(CampaignEndPayload{
		ActivityID: activity.ID, AllocationID: allocation.ID, PromotionVersion: promotionVersion,
	})
	if err != nil {
		return err
	}
	eventID := fmt.Sprintf("%s:%d:%d", seckill.CampaignEndRequestedType, activity.ID, promotionVersion)
	result := tx.WithContext(ctx).Exec(`INSERT INTO mall_message_outbox
(event_id,topic,event_type,schema_version,aggregate_id,aggregate_version,occurred_at_ms,payload_raw,payload,deliver_at,next_run_at,status,created_at,updated_at)
VALUES (?,?,?,2,?,?,?,?,?,0,?,1,?,?)
ON DUPLICATE KEY UPDATE event_id=event_id`,
		eventID, seckill.RocketMQTopic, seckill.CampaignEndRequestedType,
		strconv.FormatUint(activity.ID, 10), promotionVersion, occurredAtMs,
		string(payload), string(payload), occurredAtMs, occurredAtMs, occurredAtMs)
	if result.Error != nil {
		return result.Error
	}
	var accepted struct {
		PayloadRaw                    []byte
		EventType, Topic, AggregateID string
		SchemaVersion                 uint32
		AggregateVersion              uint64
		DeliverAt                     int64
	}
	if err := tx.WithContext(ctx).Table("mall_message_outbox").
		Select("payload_raw,event_type,topic,aggregate_id,schema_version,aggregate_version,deliver_at").
		Where("event_id=?", eventID).Take(&accepted).Error; err != nil {
		return err
	}
	if string(accepted.PayloadRaw) != string(payload) ||
		accepted.EventType != seckill.CampaignEndRequestedType ||
		accepted.Topic != seckill.RocketMQTopic ||
		accepted.AggregateID != strconv.FormatUint(activity.ID, 10) ||
		accepted.SchemaVersion != 2 ||
		accepted.AggregateVersion != promotionVersion ||
		accepted.DeliverAt != 0 {
		return fmt.Errorf("%w: campaign-end immutable intent conflict", ErrPromotionState)
	}
	return nil
}

// verifyStopLedger proves an already-stopped activity's return ledger matches the
// allocation counter, so a repeated stop is a no-op rather than a new return.
func verifyStopLedger(ctx context.Context, tx *gorm.DB, allocation *AllocationRow) error {
	return verifyStopLedgerBudget(ctx, tx, allocation, censusPage, returnCensusBudget)
}

// verifyStopLedgerBudget proves an already-stopped activity's return ledger using
// the same bounded id-keyset paging as the census, so the replay path cannot load
// every return under the held locks. It preserves the kind/source/quantity checks
// and refuses (never partially trusts) on budget/ctx failure.
func verifyStopLedgerBudget(ctx context.Context, tx *gorm.DB, allocation *AllocationRow, pageSize, budget int) error {
	var sum uint64
	err := eachReturnBudget(ctx, tx, allocation.ID, pageSize, budget, func(r InventoryReturnRow) error {
		if r.Quantity < 1 || r.Quantity > 1000000 {
			return fmt.Errorf("%w: return quantity", ErrPromotionRecoveryBlocked)
		}
		switch r.Kind {
		case 1:
			if r.Destination == "ordinary_goods" || r.Destination == "unlimited" {
				sum += r.Quantity
			} else if r.Destination != "activity_pool" {
				return fmt.Errorf("%w: return destination %s", ErrPromotionRecoveryBlocked, r.Destination)
			}
		case 2:
			sum += r.Quantity
		default:
			return fmt.Errorf("%w: return kind %d", ErrPromotionRecoveryBlocked, r.Kind)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if sum != allocation.Returned {
		return fmt.Errorf("%w: stopped ledger=%d counter=%d", ErrPromotionRecoveryBlocked, sum, allocation.Returned)
	}
	return nil
}

// writeStopReturnTx writes the single kind2 stop return and, for finite
// destinations, adds the unused quantity to ordinary goods stock in the same
// transaction. Unlimited destinations keep a ledger entry only.
func (s *Store) writeStopReturnTx(ctx context.Context, tx *gorm.DB, activity *ActivityRow, allocation *AllocationRow, goods *mallsale.GoodsRow, unused uint64, D int64) error {
	if unused > 1000000 {
		return fmt.Errorf("%w: unused %d exceeds ceiling", ErrPromotionRecoveryBlocked, unused)
	}
	if allocation.Version == math.MaxUint64 {
		return fmt.Errorf("%w: allocation version exhausted", ErrPromotionState)
	}
	destination := "unlimited"
	if allocation.Source == "finite_goods" {
		destination = "ordinary_goods"
		if int64(goods.Stock) > math.MaxInt32-int64(unused) {
			return fmt.Errorf("%w: goods stock overflow", ErrPromotionRecoveryBlocked)
		}
	}
	key := StopReturnKey(activity.ID)
	row := InventoryReturnRow{AllocationID: allocation.ID, ReturnKey: key, Kind: 2, Quantity: unused, Destination: destination, Version: allocation.Version + 1, CreatedAtMs: D}
	if err := tx.Create(&row).Error; err != nil {
		var duplicate *mysqldrv.MySQLError
		if !errors.As(err, &duplicate) || duplicate.Number != 1062 {
			return err
		}
		// Same identity must replay the identical immutable payload.
		var existing InventoryReturnRow
		if err := tx.Where("allocation_id=? AND return_key=? AND kind=2", allocation.ID, key).Take(&existing).Error; err != nil {
			return err
		}
		if existing.Quantity != unused || existing.Destination != destination {
			return ErrPromotionReturnConflict
		}
		return nil
	}
	if destination == "ordinary_goods" {
		stock := tx.Exec("UPDATE goods SET stock=stock+? WHERE id=?", unused, activity.GoodsID)
		if stock.Error != nil {
			return stock.Error
		}
		if stock.RowsAffected != 1 {
			return fmt.Errorf("%w: stop return stock not applied", ErrPromotionState)
		}
	}
	result := tx.Model(&AllocationRow{}).Where("id=? AND version=?", allocation.ID, allocation.Version).
		Updates(map[string]any{"returned": gorm.Expr("returned+?", unused), "version": allocation.Version + 1, "updated_at_ms": D})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return fmt.Errorf("%w: stop return counter not applied", ErrPromotionState)
	}
	return nil
}

func randomOwner() (string, error) {
	var b [16]byte
	if _, err := crand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Task9b1 natural promotion deadline. The receipt lives in its own seckill-owned
// table keyed by activity, never mall_deadline_tasks (whose key is order_no and
// whose consumer is the order worker). The deadline is the ORIGINAL accepted
// activity end: a manual stop or a recovery pass never moves it.
const (
	promotionDeadlineAction    = 5 * time.Second
	promotionDeadlineLease     = 30 * time.Second
	promotionDeadlineRetryMax  = 5 * time.Minute
	promotionDeadlineScanLimit = 100
	promotionDeadlineWindow    = 24 * time.Hour
)

var (
	// ErrPromotionDeadlineRejected is a deterministic, non-retryable task/source
	// rejection (missing/foreign task, wrong activity/version/due). The caller
	// durably fails the receipt and isolates the broker message before ACK.
	ErrPromotionDeadlineRejected = errors.New("seckill promotion deadline: task/source rejected")
	// ErrPromotionDeadlineConflict rejects an immutable scheduling conflict for an
	// existing task/outbox identity. The accepted row is never rewritten.
	ErrPromotionDeadlineConflict = errors.New("seckill promotion deadline: immutable scheduling conflict")
	// ErrPromotionDeadlineStale is a stale/foreign delivery: the claimed
	// generation is newer than the SQL receipt. It is a deterministic malformed
	// message (isolate before ACK) but NOT proof the receipt itself is bad, so the
	// durable task is left pending for its real generation/owner.
	ErrPromotionDeadlineStale = errors.New("seckill promotion deadline: stale delivery generation")
	// ErrPromotionDeadlineNotDue is a retryable early wake. The receipt stays
	// pending and no business write happens before its own due.
	ErrPromotionDeadlineNotDue = errors.New("seckill promotion deadline: receipt is not due")
	// ErrPromotionDeadlineState reports an undecidable lease/state race. It is
	// retryable (backoff), never a permanent poison.
	ErrPromotionDeadlineState = errors.New("seckill promotion deadline: receipt state is not actionable")
)

// promotionDeadlineRow is the SQL receipt projection.
type promotionDeadlineRow struct {
	ID               uint64
	ActivityID       uint64
	TaskType         string
	PromotionVersion uint64
	DueAt            int64
	Status           int8
	Generation       uint64
	AttemptCount     uint64
	LeaseOwner       string
	LeaseUntil       int64
	NextRunAt        int64
	LastError        string
	CreatedAt        int64
	UpdatedAt        int64
}

func (promotionDeadlineRow) TableName() string { return "mall_promotion_deadlines" }

// promotionDeadlineReceipt is the durable claim fence handed to the stop phase.
type promotionDeadlineReceipt struct {
	ID                       uint64
	Owner                    string
	Generation               uint64
	ActivityID               uint64
	PromotionVersion         uint64
	ActivityPromotionVersion uint64
	DueAt                    int64
}

// SchedulePromotionDeadlineTx registers the natural end receipt and its DELAY
// outbox intent in the caller's Configure transaction, together with the
// allocation/preparing/intent rows. The due is the original accepted EndAt and
// the occurred instant is the acceptance instant; neither is derived from a
// worker clock. An existing identical task/outbox is an idempotent no-op; a
// differing due/raw/occurred is a conflict and is never overwritten.
func SchedulePromotionDeadlineTx(ctx context.Context, tx *gorm.DB, activity *ActivityRow, createdAt time.Time) error {
	if tx == nil {
		return errors.New("seckill promotion deadline: transaction required")
	}
	if activity == nil || activity.ID == 0 || activity.ID > mallsale.MaxExactID || activity.PromotionVersion == 0 || activity.PromotionVersion > mallsale.MaxExactID {
		return fmt.Errorf("%w: activity identity", ErrPromotionDeadlineRejected)
	}
	if createdAt.IsZero() || createdAt.UnixMilli() <= 0 || createdAt.UnixMilli() > mallsale.MaxEpochMS {
		return fmt.Errorf("%w: acceptance instant", ErrPromotionDeadlineRejected)
	}
	due := activity.EndAt.UnixMilli()
	if due <= 0 || due > mallsale.MaxEpochMS {
		return fmt.Errorf("%w: activity end", ErrPromotionDeadlineRejected)
	}
	created := createdAt.UnixMilli()
	nextRun := due - promotionDeadlineWindow.Milliseconds()
	if nextRun < 1 {
		nextRun = 1
	}
	db := tx.WithContext(ctx)
	if err := db.Exec(`INSERT INTO mall_promotion_deadlines (activity_id,task_type,promotion_version,due_at,status,generation,attempt_count,lease_owner,lease_until,next_run_at,last_error,created_at,updated_at)
VALUES (?,?,?,?,1,0,0,'',0,?,'',?,?) ON DUPLICATE KEY UPDATE id=id`,
		activity.ID, seckill.PromotionDeadlineTaskType, activity.PromotionVersion, due, nextRun, created, created).Error; err != nil {
		return err
	}
	var row promotionDeadlineRow
	if err := db.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("activity_id=? AND task_type=? AND promotion_version=?", activity.ID, seckill.PromotionDeadlineTaskType, activity.PromotionVersion).
		Take(&row).Error; err != nil {
		return err
	}
	if row.DueAt != due || row.ActivityID != activity.ID || row.PromotionVersion != activity.PromotionVersion {
		return fmt.Errorf("%w: task due/identity", ErrPromotionDeadlineConflict)
	}
	payload, err := json.Marshal(seckill.PromotionDeadlinePayload{TaskID: row.ID, Generation: row.Generation, ActivityID: activity.ID, PromotionVersion: activity.PromotionVersion})
	if err != nil {
		return err
	}
	eventID := seckill.PromotionDeadlineEventID(row.ID, row.Generation)
	if err := db.Exec(`INSERT INTO mall_message_outbox (event_id,topic,event_type,schema_version,aggregate_id,aggregate_version,occurred_at_ms,payload_raw,payload,deliver_at,next_run_at,status,created_at,updated_at)
VALUES (?,?,?,1,?,?,?,?,?,?,?,1,?,?) ON DUPLICATE KEY UPDATE event_id=event_id`,
		eventID, seckill.PromotionDeadlineTopic, seckill.PromotionDeadlineEventType, strconv.FormatUint(activity.ID, 10), activity.PromotionVersion, created, payload, string(payload), due, nextRun, created, created).Error; err != nil {
		return err
	}
	var accepted struct {
		EventID, Topic, EventType, AggregateID string
		SchemaVersion                          uint32
		AggregateVersion                       uint64
		OccurredAtMs, DeliverAt                int64
		PayloadRaw                             []byte
	}
	if err := db.Table("mall_message_outbox").Select("event_id,topic,event_type,aggregate_id,schema_version,aggregate_version,occurred_at_ms,deliver_at,payload_raw").Where("event_id=?", eventID).Take(&accepted).Error; err != nil {
		return err
	}
	if accepted.EventID != eventID || accepted.Topic != seckill.PromotionDeadlineTopic || accepted.EventType != seckill.PromotionDeadlineEventType ||
		accepted.AggregateID != strconv.FormatUint(activity.ID, 10) || accepted.SchemaVersion != 1 || accepted.AggregateVersion != activity.PromotionVersion ||
		accepted.OccurredAtMs != created || accepted.DeliverAt != due || string(accepted.PayloadRaw) != string(payload) {
		return fmt.Errorf("%w: outbox identity/raw", ErrPromotionDeadlineConflict)
	}
	return nil
}

// ProcessPromotionDeadline executes one natural end under three independent 5s
// phases. Phase 1 claims under goods→activity→allocation→deadline and commits;
// phase 2 calls the existing Stop core with the fresh SQL activity version and
// holds no deadline lock; phase 3 fences the completion on the claim owner.
// SQL/Redis/context/version races stay pending with backoff, never poison. Only
// a deterministic task/source contradiction is a permanent rejection.
func (s *Store) ProcessPromotionDeadline(ctx context.Context, id, generation uint64) error {
	if id == 0 || id > mallsale.MaxExactID || generation > mallsale.MaxExactID {
		return fmt.Errorf("%w: identity", ErrPromotionDeadlineRejected)
	}
	if seckill.NilCmdable(s.promotionRedis) {
		return ErrPromotionNotReady
	}
	// The outer clock is only a cheap pre-check. The claim re-samples the business
	// clock AFTER its SQL locks so a lock wait can never grant an already-expired
	// 30s lease.
	if _, err := s.managedNowValid(); err != nil {
		return err
	}
	receipt, err := s.claimPromotionDeadline(ctx, id, generation)
	if err != nil {
		return err
	}
	if receipt == nil {
		// Already done or a stale generation: an idempotent skip.
		return nil
	}
	// Phase 2: the natural stop reuses the canonical Stop core with a FRESH clock
	// sampled after the claim commit. D is clamped to the original end only when
	// the fresh instant is not already past it; execution time never extends D.
	fresh, err := s.managedNowValid()
	if err != nil {
		return errors.Join(err, s.releasePromotionDeadline(ctx, receipt, err))
	}
	stopNow := fresh
	if due := time.UnixMilli(receipt.DueAt); stopNow.Before(due) {
		stopNow = due
	}
	stopCtx, stopCancel := context.WithTimeout(ctx, promotionDeadlineAction)
	stopErr := s.StopPromotion(stopCtx, receipt.ActivityID, receipt.ActivityPromotionVersion, stopNow)
	stopCancel()
	if stopErr != nil {
		// Any non-deterministic Stop outcome releases the lease and backs off. A
		// state4/recovery_blocked stop keeps its closed-gate evidence and retries at
		// the original D; it is never durably failed here.
		finishErr := s.releasePromotionDeadline(ctx, receipt, stopErr)
		return errors.Join(stopErr, finishErr)
	}
	return s.finishPromotionDeadline(ctx, receipt)
}

// claimPromotionDeadline validates one receipt under the canonical lock order and
// takes a 30s lease. It returns (nil, nil) for a done receipt or an older
// generation. All deterministic contradictions are permanent rejections. The
// business clock is re-sampled inside the transaction AFTER goods/activity/
// allocation/deadline locks, so the due/lease guards and the 30s lease use the
// real post-wait instant.
func (s *Store) claimPromotionDeadline(ctx context.Context, id, generation uint64) (*promotionDeadlineReceipt, error) {
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	var receipt *promotionDeadlineReceipt
	var rejected, notDue error
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var identity promotionDeadlineRow
		if err := tx.Where("id=?", id).Take(&identity).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				rejected = fmt.Errorf("%w: task %d missing", ErrPromotionDeadlineRejected, id)
				return nil
			}
			return err
		}
		if identity.TaskType != seckill.PromotionDeadlineTaskType {
			rejected = fmt.Errorf("%w: task type %q", ErrPromotionDeadlineRejected, identity.TaskType)
			return nil
		}
		if identity.Status == 2 || identity.Status == 3 {
			return nil
		}
		if identity.Status != 1 {
			rejected = fmt.Errorf("%w: task status %d", ErrPromotionDeadlineRejected, identity.Status)
			return nil
		}
		if generation > identity.Generation {
			rejected = fmt.Errorf("%w: delivery generation %d>%d", ErrPromotionDeadlineStale, generation, identity.Generation)
			return nil
		}
		if generation < identity.Generation {
			return nil // an older delivery; the current generation/recovery owns the task
		}
		var goodsID uint64
		if err := tx.Table("seckill_activities").Select("goods_id").Where("id=?", identity.ActivityID).Scan(&goodsID).Error; err != nil {
			return err
		}
		if goodsID == 0 {
			rejected = fmt.Errorf("%w: activity %d missing", ErrPromotionDeadlineRejected, identity.ActivityID)
			return nil
		}
		if _, err := mallsale.LockGoods(tx, []uint64{goodsID}); err != nil {
			if isGoodsNotFound(err) {
				rejected = fmt.Errorf("%w: goods %d missing", ErrPromotionDeadlineRejected, goodsID)
				return nil
			}
			return err
		}
		activity, err := lockActivity(tx, identity.ActivityID)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				rejected = fmt.Errorf("%w: activity %d missing", ErrPromotionDeadlineRejected, identity.ActivityID)
				return nil
			}
			return err
		}
		if activity.PolicyVersion != mallsale.PolicyManaged || activity.AllocationID == 0 {
			rejected = fmt.Errorf("%w: activity %d is not managed", ErrPromotionDeadlineRejected, identity.ActivityID)
			return nil
		}
		var allocation AllocationRow
		if err := tx.Clauses(lockUpdate()).Where("id=?", activity.AllocationID).Take(&allocation).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("%w: allocation missing", ErrPromotionDeadlineState)
			}
			return err
		}
		if allocation.ActivityID != activity.ID || allocation.GoodsID != goodsID {
			rejected = fmt.Errorf("%w: allocation identity", ErrPromotionDeadlineRejected)
			return nil
		}
		var row promotionDeadlineRow
		if err := tx.Clauses(lockUpdate()).Where("id=?", id).Take(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("%w: locked task missing", ErrPromotionDeadlineState)
			}
			return err
		}
		// The task version is the original accepted version. A manual stop advances
		// the activity version by one, but the task never moves; a future version or
		// a rewritten due is a deterministic contradiction with zero stock effect.
		if row.ActivityID != activity.ID || row.PromotionVersion > activity.PromotionVersion || activity.PromotionVersion > row.PromotionVersion+1 {
			rejected = fmt.Errorf("%w: task/activity version drift", ErrPromotionDeadlineRejected)
			return nil
		}
		if row.DueAt != activity.EndAt.UnixMilli() {
			rejected = fmt.Errorf("%w: task due %d != activity end %d", ErrPromotionDeadlineRejected, row.DueAt, activity.EndAt.UnixMilli())
			return nil
		}
		// Re-sample the business clock AFTER the goods/activity/allocation/deadline
		// row locks. A long lock wait must not grant a lease that is already partly
		// (or wholly) expired, and the due check must judge the real instant.
		now, clockErr := s.managedNowValid()
		if clockErr != nil {
			return clockErr
		}
		if row.DueAt > now.UnixMilli() {
			notDue = fmt.Errorf("%w: due %d > now %d", ErrPromotionDeadlineNotDue, row.DueAt, now.UnixMilli())
			return nil
		}
		if row.LeaseUntil > now.UnixMilli() || row.NextRunAt > now.UnixMilli() {
			return fmt.Errorf("%w: receipt is leased or deferred", ErrPromotionDeadlineState)
		}
		if row.Generation == math.MaxUint64 || row.AttemptCount == math.MaxUint64 {
			return fmt.Errorf("%w: counter overflow", ErrPromotionDeadlineState)
		}
		owner, ownerErr := randomOwner()
		if ownerErr != nil {
			return ownerErr
		}
		next := row.Generation + 1
		result := tx.Exec(`UPDATE mall_promotion_deadlines SET generation=?,attempt_count=attempt_count+1,lease_owner=?,lease_until=?,updated_at=?
WHERE id=? AND status=1 AND generation=? AND lease_until<=?`,
			next, owner, now.Add(promotionDeadlineLease).UnixMilli(), now.UnixMilli(), row.ID, row.Generation, now.UnixMilli())
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("%w: claim fence lost", ErrPromotionDeadlineState)
		}
		receipt = &promotionDeadlineReceipt{
			ID: row.ID, Owner: owner, Generation: next,
			ActivityID: activity.ID, PromotionVersion: row.PromotionVersion,
			ActivityPromotionVersion: activity.PromotionVersion, DueAt: row.DueAt,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if rejected != nil {
		return nil, rejected
	}
	if notDue != nil {
		return nil, notDue
	}
	return receipt, nil
}

// finishPromotionDeadline marks the claimed receipt done only after the Stop
// core returned a trusted outcome. It re-acquires the canonical anchor lock order
// (goods→activity→allocation→task) in a fresh short transaction and fences on the
// claim owner/generation/lease; a lost claim is a visible failure rather than a
// silent overwrite.
func (s *Store) finishPromotionDeadline(ctx context.Context, receipt *promotionDeadlineReceipt) error {
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var goodsID uint64
		if err := tx.Table("seckill_activities").Select("goods_id").Where("id=?", receipt.ActivityID).Scan(&goodsID).Error; err != nil {
			return err
		}
		if goodsID == 0 {
			return fmt.Errorf("%w: finish activity missing", ErrPromotionDeadlineState)
		}
		if _, err := mallsale.LockGoods(tx, []uint64{goodsID}); err != nil {
			return err
		}
		activity, err := lockActivity(tx, receipt.ActivityID)
		if err != nil {
			return err
		}
		// The Stop core returned success, so the activity must now be durably
		// stopped. Anything else is a lost/foreign outcome and must not be marked
		// done from a stale claim.
		if activity.PromotionState != mallsale.StateStopped || activity.Status != 3 {
			return fmt.Errorf("%w: finish activity state=%d status=%d", ErrPromotionDeadlineState, activity.PromotionState, activity.Status)
		}
		var allocation AllocationRow
		if err := tx.Clauses(lockUpdate()).Where("id=?", activity.AllocationID).Take(&allocation).Error; err != nil {
			return err
		}
		var row promotionDeadlineRow
		if err := tx.Clauses(lockUpdate()).Where("id=?", receipt.ID).Take(&row).Error; err != nil {
			return err
		}
		// Re-sample the business clock AFTER all locks; a stale pre-lock instant
		// must not decide lease expiry or write an old updated_at.
		now, clockErr := s.managedNowValid()
		if clockErr != nil {
			return clockErr
		}
		if row.Status != 1 || row.Generation != receipt.Generation || row.LeaseOwner != receipt.Owner || row.LeaseUntil <= now.UnixMilli() {
			return fmt.Errorf("%w: finish fence lost", ErrPromotionDeadlineState)
		}
		result := tx.Exec(`UPDATE mall_promotion_deadlines SET status=2,lease_owner='',lease_until=0,last_error='',updated_at=?
WHERE id=? AND status=1 AND generation=? AND lease_owner=?`,
			now.UnixMilli(), receipt.ID, receipt.Generation, receipt.Owner)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("%w: finish fence lost", ErrPromotionDeadlineState)
		}
		return nil
	})
}

// releasePromotionDeadline returns a claimed receipt to pending with a capped
// backoff. A dependency/version/state4 failure is retryable and never permanent.
func (s *Store) releasePromotionDeadline(ctx context.Context, receipt *promotionDeadlineReceipt, cause error) error {
	now, err := s.managedNowValid()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, promotionDeadlineAction)
	defer cancel()
	backoff := promotionDeadlineBackoff(receipt.Generation)
	result := s.db.WithContext(ctx).Exec(`UPDATE mall_promotion_deadlines SET lease_owner='',lease_until=0,next_run_at=?,last_error=?,updated_at=?
WHERE id=? AND status=1 AND generation=? AND lease_owner=?`,
		now.Add(backoff).UnixMilli(), promotionError(cause), now.UnixMilli(), receipt.ID, receipt.Generation, receipt.Owner)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return fmt.Errorf("%w: release fence lost", ErrPromotionDeadlineState)
	}
	return nil
}

// failPromotionDeadline durably quarantines a deterministic task/source
// contradiction while retaining the original identity for operator recovery. It
// never overrides a live claim: an active lease keeps the row pending for its
// owner, and a concurrent done/failed row is an idempotent no-op. The clock is
// range-validated before it is used in the lease predicate/updated_at.
func (s *Store) failPromotionDeadline(ctx context.Context, id uint64, cause error) error {
	ctx, cancel := context.WithTimeout(ctx, promotionDeadlineAction)
	defer cancel()
	now, err := s.managedNowValid()
	if err != nil {
		return err
	}
	result := s.db.WithContext(ctx).Exec(`UPDATE mall_promotion_deadlines SET status=3,lease_owner='',lease_until=0,last_error=?,updated_at=?
WHERE id=? AND status=1 AND lease_until<=?`, promotionError(cause), now.UnixMilli(), id, now.UnixMilli())
	if result.Error != nil {
		return result.Error
	}
	return nil
}

func promotionDeadlineBackoff(generation uint64) time.Duration {
	if generation >= 8 {
		return promotionDeadlineRetryMax
	}
	d := time.Duration(1<<generation) * time.Second
	if d > promotionDeadlineRetryMax {
		return promotionDeadlineRetryMax
	}
	return d
}

// HandlePromotionDeadline validates one delivered promotion.deadline envelope
// against the exact four-field payload and the SQL task anchor, then runs the
// bounded Process core. A deterministic malformed/foreign envelope is returned
// as a rejection the broker adapter durably isolates before ACK; dependency,
// not-due and state errors stay unacknowledged for redelivery.
func (s *Store) HandlePromotionDeadline(ctx context.Context, env mallmq.Envelope) error {
	if env.EventType != seckill.PromotionDeadlineEventType || env.SchemaVersion != 1 || env.AggregateVersion == 0 || env.OccurredAtMs <= 0 {
		return fmt.Errorf("%w: envelope identity", ErrPromotionDeadlineRejected)
	}
	p, err := seckill.DecodePromotionDeadlinePayload(env.Payload)
	if err != nil {
		return fmt.Errorf("%w: payload: %v", ErrPromotionDeadlineRejected, err)
	}
	if env.EventID != seckill.PromotionDeadlineEventID(p.TaskID, p.Generation) || env.AggregateID != strconv.FormatUint(p.ActivityID, 10) || env.AggregateVersion != p.PromotionVersion {
		return fmt.Errorf("%w: envelope/aggregate identity", ErrPromotionDeadlineRejected)
	}
	var anchor struct {
		ActivityID       uint64
		PromotionVersion uint64
		DueAt            int64
	}
	if err := s.db.WithContext(ctx).Table("mall_promotion_deadlines").Select("activity_id,promotion_version,due_at").Where("id=?", p.TaskID).Take(&anchor).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("%w: task %d missing", ErrPromotionDeadlineRejected, p.TaskID)
		}
		return err
	}
	if anchor.ActivityID != p.ActivityID || anchor.PromotionVersion != p.PromotionVersion {
		return fmt.Errorf("%w: task anchor mismatch", ErrPromotionDeadlineRejected)
	}
	if err := s.ProcessPromotionDeadline(ctx, p.TaskID, p.Generation); err != nil {
		if errors.Is(err, ErrPromotionDeadlineRejected) {
			// Keep the durable failed evidence before the broker isolates the raw.
			if markErr := s.failPromotionDeadline(ctx, p.TaskID, err); markErr != nil {
				return errors.Join(err, markErr)
			}
		}
		return err
	}
	return nil
}

// IsPromotionDeadlineMalformed reports a deterministic rejection the broker
// adapter must durably isolate before ACK. Dependency/not-due/state errors are
// retryable and excluded.
func IsPromotionDeadlineMalformed(err error) bool {
	return errors.Is(err, ErrPromotionDeadlineRejected) || errors.Is(err, ErrPromotionDeadlineStale)
}

// RelayPromotionDeadlineIntents publishes due deadline intents only. The outbox
// row keeps its DELAY topic/due/raw; a past-due wake is forwarded on the NORMAL
// reservation topic with zero delay. Delivery acceptance is not task completion.
func (s *Store) RelayPromotionDeadlineIntents(ctx context.Context, delay, normal mallmq.Publisher, now time.Time, limit int) error {
	if limit < 1 || limit > promotionDeadlineScanLimit {
		return errors.New("seckill promotion deadline: relay limit must be 1..100")
	}
	if now.IsZero() || now.UnixMilli() <= 0 {
		return errors.New("seckill promotion deadline: relay requires a positive timestamp")
	}
	if delay == nil || normal == nil {
		return errors.New("seckill promotion deadline: both NORMAL and DELAY publishers are required")
	}
	start := time.Now()
	clock := func() int64 { return now.UnixMilli() + time.Since(start).Milliseconds() }
	var failures []error
	for i := 0; i < limit; i++ {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		callCtx, cancel := context.WithTimeout(ctx, promotionDeadlineAction)
		row, err := s.claimPromotionDeadlineIntent(callCtx, clock())
		if err != nil {
			cancel()
			return errors.Join(append(failures, err)...)
		}
		if row == nil {
			cancel()
			break
		}
		sendErr := validatePromotionDeadlineIntent(*row)
		if sendErr == nil {
			env := mallmq.Envelope{EventID: row.EventID, EventType: row.EventType, SchemaVersion: row.SchemaVersion, AggregateID: row.AggregateID, AggregateVersion: row.AggregateVersion, OccurredAtMs: row.OccurredAtMs, Payload: json.RawMessage(row.PayloadRaw)}
			if row.DeliverAt <= clock() {
				sendErr = normal.Publish(callCtx, seckill.PromotionTopic, env, time.Time{})
			} else {
				sendErr = delay.Publish(callCtx, seckill.PromotionDeadlineTopic, env, time.UnixMilli(row.DeliverAt).UTC())
			}
		}
		if sendErr == nil {
			sendErr = callCtx.Err()
		}
		cancel()
		markCtx, markCancel := context.WithTimeout(ctx, promotionDeadlineAction)
		poison := sendErr != nil && validatePromotionDeadlineIntent(*row) != nil
		if poison {
			err = s.failPromotion(markCtx, *row, sendErr)
		} else {
			err = s.finishPromotion(markCtx, *row, clock(), sendErr)
		}
		markCancel()
		if err != nil {
			failures = append(failures, fmt.Errorf("mark promotion deadline %d: %w", row.ID, err))
		}
		if sendErr != nil {
			failures = append(failures, fmt.Errorf("publish promotion deadline %d: %w", row.ID, sendErr))
		}
	}
	return errors.Join(failures...)
}

// claimPromotionDeadlineIntent claims at most one due DELAY deadline row. Only
// this owned topic/type is eligible, so foreign low IDs never consume the budget.
func (s *Store) claimPromotionDeadlineIntent(ctx context.Context, now int64) (*promotionOutboxRow, error) {
	owner, err := promotionOwner()
	if err != nil {
		return nil, err
	}
	var claimed *promotionOutboxRow
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row promotionOutboxRow
		err := tx.Table("mall_message_outbox").
			Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			Where("status=1 AND next_run_at<=? AND lease_until<=? AND deliver_at>0 AND deliver_at<=? AND topic=? AND event_type=?", now, now, now+promotionDeadlineWindow.Milliseconds(), seckill.PromotionDeadlineTopic, seckill.PromotionDeadlineEventType).
			Order("next_run_at, id").Take(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if row.Generation == ^uint64(0) || row.AttemptCount == ^uint64(0) {
			return errors.New("seckill promotion deadline: counter overflow")
		}
		next := row.Generation + 1
		attempt := row.AttemptCount + 1
		result := tx.Table("mall_message_outbox").
			Where("id=? AND status=1 AND generation=? AND lease_until<=?", row.ID, row.Generation, now).
			Updates(map[string]any{"generation": next, "attempt_count": attempt, "lease_owner": owner, "lease_until": now + promotionLease.Milliseconds(), "updated_at": now})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrOutboxState
		}
		row.Generation, row.AttemptCount, row.LeaseOwner, row.LeaseUntil = next, attempt, owner, now+promotionLease.Milliseconds()
		claimed = &row
		return nil
	})
	return claimed, err
}

// validatePromotionDeadlineIntent checks the frozen DELAY envelope identity and
// exact four-field payload against the row.
func validatePromotionDeadlineIntent(row promotionOutboxRow) error {
	if row.Topic != seckill.PromotionDeadlineTopic || row.EventType != seckill.PromotionDeadlineEventType || row.DeliverAt <= 0 || row.SchemaVersion != 1 || row.AggregateVersion == 0 {
		return fmt.Errorf("%w: row identity", ErrPromotionDeadlineConflict)
	}
	p, err := seckill.DecodePromotionDeadlinePayload(row.PayloadRaw)
	if err != nil {
		return fmt.Errorf("%w: payload: %v", ErrPromotionDeadlineConflict, err)
	}
	if p.ActivityID == 0 || strconv.FormatUint(p.ActivityID, 10) != row.AggregateID || p.PromotionVersion != row.AggregateVersion || row.EventID != seckill.PromotionDeadlineEventID(p.TaskID, p.Generation) {
		return fmt.Errorf("%w: aggregate identity", ErrPromotionDeadlineConflict)
	}
	return nil
}

// RunDuePromotionDeadlines runs one bounded, fair recovery pass over two
// independent sub-scans with separate keyset cursors: (1) managed activities
// missing a natural-deadline registration, scheduled from the activity's
// original acceptance instant and end; (2) pending receipts that are due and
// lease-free. A low bad ID advances the cursor so it can never starve higher
// IDs, and the cursor wraps at the tail.
func (s *Store) RunDuePromotionDeadlines(ctx context.Context, now time.Time, limit int) error {
	if limit < 1 || limit > promotionDeadlineScanLimit {
		return errors.New("seckill promotion deadline: recovery limit must be 1..100")
	}
	if now.IsZero() || now.UnixMilli() <= 0 || now.UnixMilli() > mallsale.MaxEpochMS {
		return errors.New("seckill promotion deadline: recovery requires a valid timestamp")
	}
	var failures []error
	var missing []struct {
		ID               uint64
		PromotionVersion uint64
		EndAt            time.Time
		CreatedAt        time.Time
	}
	err := s.scanDeadlineCursor("missing_registration", func(after uint64) (uint64, error) {
		if err := s.db.WithContext(ctx).Table("seckill_activities AS a").
			Select("a.id,a.promotion_version,a.end_at,a.created_at").
			Where("a.policy_version=? AND a.promotion_state IN ? AND a.id>? AND NOT EXISTS (SELECT 1 FROM mall_promotion_deadlines d WHERE d.activity_id=a.id AND d.task_type=? AND d.promotion_version=a.promotion_version)", mallsale.PolicyManaged, []int8{mallsale.StatePreparing, mallsale.StateActive}, after, seckill.PromotionDeadlineTaskType).
			Order("a.id").Limit(limit).Scan(&missing).Error; err != nil {
			return 0, err
		}
		if len(missing) == 0 {
			return 0, nil
		}
		return missing[len(missing)-1].ID, nil
	})
	if err != nil {
		failures = append(failures, err)
	}
	for _, candidate := range missing {
		activity := &ActivityRow{ID: candidate.ID, PromotionVersion: candidate.PromotionVersion, EndAt: candidate.EndAt}
		callCtx, cancel := context.WithTimeout(ctx, promotionDeadlineAction)
		err := s.db.WithContext(callCtx).Transaction(func(tx *gorm.DB) error {
			return SchedulePromotionDeadlineTx(callCtx, tx, activity, candidate.CreatedAt)
		})
		cancel()
		if err != nil {
			failures = append(failures, fmt.Errorf("promotion deadline registration %d: %w", candidate.ID, err))
		}
	}
	var due []promotionDeadlineRow
	err = s.scanDeadlineCursor("due_receipt", func(after uint64) (uint64, error) {
		if err := s.db.WithContext(ctx).Where("status=1 AND due_at<=? AND next_run_at<=? AND lease_until<=? AND id>?", now.UnixMilli(), now.UnixMilli(), now.UnixMilli(), after).
			Order("id").Limit(limit).Find(&due).Error; err != nil {
			return 0, err
		}
		if len(due) == 0 {
			return 0, nil
		}
		return due[len(due)-1].ID, nil
	})
	if err != nil {
		failures = append(failures, err)
	}
	for _, row := range due {
		callCtx, cancel := context.WithTimeout(ctx, 3*promotionDeadlineAction)
		err := s.ProcessPromotionDeadline(callCtx, row.ID, row.Generation)
		cancel()
		if err != nil {
			failures = append(failures, fmt.Errorf("promotion deadline %d: %w", row.ID, err))
		}
	}
	return errors.Join(failures...)
}

// scanDeadlineCursor serializes one local sub-scan. It is process-local
// scheduling state, never cross-process authority; SQL guards remain the
// concurrency boundary. An empty tail wraps to zero so a skipped bad row is
// revisited, never stranded.
func (s *Store) scanDeadlineCursor(key string, runSelect func(after uint64) (uint64, error)) error {
	s.deadlineScanMu.Lock()
	defer s.deadlineScanMu.Unlock()
	if s.deadlineCursors == nil {
		s.deadlineCursors = make(map[string]uint64)
	}
	last, err := runSelect(s.deadlineCursors[key])
	if last == 0 {
		s.deadlineCursors[key] = 0
	} else {
		s.deadlineCursors[key] = last
	}
	return err
}

// ValidatePromotionDeadlineSchema is read-only and verifies the complete natural
// deadline receipt layout: exact column types/nullability/defaults, ASCII
// identity columns, InnoDB/utf8mb4_0900_ai_ci, the unique activity/type/version
// identity and the two non-prefixed, non-unique working indexes. Additive tables
// are allowed; a partial/incompatible table is a startup error.
func (s *Store) ValidatePromotionDeadlineSchema(ctx context.Context) error {
	zero, one := "0", "1"
	expected := map[string]managedColumnSpec{
		"activity_id":       {"bigint unsigned", "NO", nil, false},
		"task_type":         {"varchar(64)", "NO", nil, true},
		"promotion_version": {"bigint unsigned", "NO", nil, false},
		"due_at":            {"bigint", "NO", nil, false},
		"status":            {"tinyint", "NO", &one, false},
		"generation":        {"bigint unsigned", "NO", &zero, false},
		"attempt_count":     {"bigint unsigned", "NO", &zero, false},
		"lease_owner":       {"varchar(64)", "NO", strPtr(""), true},
		"lease_until":       {"bigint", "NO", &zero, false},
		"next_run_at":       {"bigint", "NO", nil, false},
		"last_error":        {"varchar(512)", "NO", strPtr(""), false},
		"created_at":        {"bigint", "NO", nil, false},
		"updated_at":        {"bigint", "NO", nil, false},
	}
	if err := s.verifyColumns(ctx, "mall_promotion_deadlines", expected); err != nil {
		return err
	}
	if err := s.verifyTableShape(ctx, "mall_promotion_deadlines"); err != nil {
		return err
	}
	indexes := map[string]managedIndexSpec{
		"PRIMARY":                  {"id", 0},
		"uk_activity_type_version": {"activity_id,task_type,promotion_version", 0},
		"idx_status_due":           {"status,due_at,next_run_at,id", 1},
		"idx_lease_generation":     {"lease_until,generation", 1},
	}
	return s.verifyIndexes(ctx, "mall_promotion_deadlines", indexes)
}

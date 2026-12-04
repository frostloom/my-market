package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallsale"
	"gorm.io/gorm"
)

// ErrManagedKindUnsupported rejects every failed-task kind except the one safe
// managed-create recovery. No generic SQL recovery is invented here.
var ErrManagedKindUnsupported = errors.New("seckill admin: unsupported failed task kind")

// ManagedPromotionView is the admin projection of one policy2 activity. It is a
// read-only SQL view: the goods current sale-mode version is shown but never used
// to rewrite the activity's enabled price.
type ManagedPromotionView struct {
	ActivityID          uint64
	GoodsID             uint64
	OrdinaryPriceCent   int64
	SeckillPriceCent    int64
	Quantity            int32
	StartAtMs           int64
	EndAtMs             int64
	EffectiveDeadlineMs int64
	StopAtMs            int64
	PromotionVersion    uint64
	SaleModeVersion     uint64
	PromotionState      int8
	AllocationID        uint64
	AllocationSource    string
}

// StateName renders the managed promotion state; unknown values are never
// reported as a healthy state.
func (v ManagedPromotionView) StateName() string {
	switch v.PromotionState {
	case mallsale.StatePreparing:
		return "preparing"
	case mallsale.StateActive:
		return "active"
	case mallsale.StateStopped:
		return "stopped"
	case mallsale.StateRecoveryBlocked:
		return "recovery_blocked"
	default:
		return "unknown"
	}
}

// FailedManagedCreate is one durably failed managed create intent. The original
// raw payload is preserved for the admin RPC; the HTTP layer only exposes its
// SHA-256 and size.
type FailedManagedCreate struct {
	TaskID          uint64
	Kind            string
	ActivityID      uint64
	Voucher         string
	Generation      uint64
	LastError       string
	OriginalPayload []byte
}

const managedCreateKind = "managed_create"

func validAdminID(id uint64) bool { return id > 0 && id <= mallsale.MaxExactID }

// validAdminText accepts 1..max trimmed, valid UTF-8 runes with no control
// characters. It is shared by operator/reason bounds.
func validAdminText(s string, max int) bool {
	if !utf8.ValidString(s) || strings.TrimSpace(s) != s {
		return false
	}
	n := utf8.RuneCountInString(s)
	if n < 1 || n > max {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// ListManagedPromotions pages every policy2 activity (all four states, not only
// the public online status) by ascending ID. goodsID==0 means no goods filter.
// The goods join is LEFT so an activity whose goods row was deleted stays visible
// for recovery; its sale_mode_version reports 0 as the lost-goods signal rather
// than hiding the row or inventing a healthy ordinary view.
func (s *Store) ListManagedPromotions(ctx context.Context, after uint64, limit int, goodsID uint64) ([]ManagedPromotionView, error) {
	if after > mallsale.MaxExactID || limit < 1 || limit > 100 || (goodsID != 0 && !validAdminID(goodsID)) {
		return nil, mallerr.E(mallerr.CodeInvalidParam, false, "活动分页参数越界")
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	rows := make([]ManagedPromotionView, 0, limit)
	q := s.db.WithContext(ctx).Table("seckill_activities AS a").
		Select("a.id AS activity_id,a.goods_id,a.ordinary_price_cent,a.seckill_price_cent,a.total_stock AS quantity,a.start_at,a.end_at,a.stop_at_ms,a.promotion_version,a.promotion_state,a.allocation_id,a.allocation_source,COALESCE(g.sale_mode_version,0) AS sale_mode_version").
		Joins("LEFT JOIN goods g ON g.id=a.goods_id").
		Where("a.policy_version=? AND a.id>?", mallsale.PolicyManaged, after)
	if goodsID != 0 {
		q = q.Where("a.goods_id=?", goodsID)
	}
	var raw []struct {
		ActivityID, GoodsID                 uint64
		OrdinaryPriceCent, SeckillPriceCent int64
		Quantity                            int32
		StartAt, EndAt                      time.Time
		StopAtMs                            int64
		PromotionVersion, SaleModeVersion   uint64
		PromotionState                      int8
		AllocationID                        uint64
		AllocationSource                    string
	}
	if err := q.Order("a.id ASC").Limit(limit).Scan(&raw).Error; err != nil {
		return nil, err
	}
	for _, r := range raw {
		rows = append(rows, ManagedPromotionView{
			ActivityID: r.ActivityID, GoodsID: r.GoodsID,
			OrdinaryPriceCent: r.OrdinaryPriceCent, SeckillPriceCent: r.SeckillPriceCent, Quantity: r.Quantity,
			StartAtMs: r.StartAt.UnixMilli(), EndAtMs: r.EndAt.UnixMilli(), StopAtMs: r.StopAtMs,
			EffectiveDeadlineMs: effectiveDeadlineMs(r.EndAt.UnixMilli(), r.StopAtMs),
			PromotionVersion:    r.PromotionVersion, SaleModeVersion: r.SaleModeVersion,
			PromotionState: r.PromotionState, AllocationID: r.AllocationID, AllocationSource: r.AllocationSource,
		})
	}
	return rows, nil
}

// GetManagedPromotion reads one policy2 activity view. A missing/legacy row
// returns (nil, nil); callers must not infer history from the goods pointer.
func (s *Store) GetManagedPromotion(ctx context.Context, id uint64) (*ManagedPromotionView, error) {
	if !validAdminID(id) {
		return nil, mallerr.E(mallerr.CodeInvalidParam, false, "活动 ID 不在精确整数范围")
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	var raw struct {
		ActivityID, GoodsID                 uint64
		OrdinaryPriceCent, SeckillPriceCent int64
		Quantity                            int32
		StartAt, EndAt                      time.Time
		StopAtMs                            int64
		PromotionVersion, SaleModeVersion   uint64
		PromotionState                      int8
		AllocationID                        uint64
		AllocationSource                    string
	}
	err := s.db.WithContext(ctx).Table("seckill_activities AS a").
		Select("a.id AS activity_id,a.goods_id,a.ordinary_price_cent,a.seckill_price_cent,a.total_stock AS quantity,a.start_at,a.end_at,a.stop_at_ms,a.promotion_version,a.promotion_state,a.allocation_id,a.allocation_source,COALESCE(g.sale_mode_version,0) AS sale_mode_version").
		Joins("LEFT JOIN goods g ON g.id=a.goods_id").
		Where("a.id=? AND a.policy_version=?", id, mallsale.PolicyManaged).
		Take(&raw).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ManagedPromotionView{
		ActivityID: raw.ActivityID, GoodsID: raw.GoodsID,
		OrdinaryPriceCent: raw.OrdinaryPriceCent, SeckillPriceCent: raw.SeckillPriceCent, Quantity: raw.Quantity,
		StartAtMs: raw.StartAt.UnixMilli(), EndAtMs: raw.EndAt.UnixMilli(), StopAtMs: raw.StopAtMs,
		EffectiveDeadlineMs: effectiveDeadlineMs(raw.EndAt.UnixMilli(), raw.StopAtMs),
		PromotionVersion:    raw.PromotionVersion, SaleModeVersion: raw.SaleModeVersion,
		PromotionState: raw.PromotionState, AllocationID: raw.AllocationID, AllocationSource: raw.AllocationSource,
	}, nil
}

// effectiveDeadlineMs is D=min(end, stop) with stop=0 meaning "no stop".
func effectiveDeadlineMs(endMs, stopMs int64) int64 {
	if stopMs > 0 && stopMs < endMs {
		return stopMs
	}
	return endMs
}

// ListFailedManagedCreates pages durably failed managed create intents
// (seckill_outbox kind=1 status=3 policy2) by ascending ID.
func (s *Store) ListFailedManagedCreates(ctx context.Context, after uint64, limit int) ([]FailedManagedCreate, error) {
	if after > mallsale.MaxExactID || limit < 1 || limit > 100 {
		return nil, mallerr.E(mallerr.CodeInvalidParam, false, "失败任务分页参数越界")
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	var raw []struct {
		ID, Generation, ActivityID uint64
		VoucherNo, LastError       string
		Payload                    []byte
	}
	err := s.db.WithContext(ctx).Raw(`SELECT id,voucher_no,payload,generation,last_error,
  CAST(JSON_UNQUOTE(JSON_EXTRACT(payload,'$.activity_id')) AS UNSIGNED) AS activity_id
FROM seckill_outbox
WHERE kind=? AND status=3 AND id>?
  AND CAST(JSON_UNQUOTE(JSON_EXTRACT(payload,'$.policy_version')) AS UNSIGNED)=?
ORDER BY id ASC LIMIT ?`, OutboxCreateOrder, after, mallsale.PolicyManaged, limit).Scan(&raw).Error
	if err != nil {
		return nil, err
	}
	rows := make([]FailedManagedCreate, 0, len(raw))
	for _, r := range raw {
		rows = append(rows, FailedManagedCreate{
			TaskID: r.ID, Kind: managedCreateKind, ActivityID: r.ActivityID,
			Voucher: r.VoucherNo, Generation: r.Generation, LastError: r.LastError,
			OriginalPayload: append([]byte(nil), r.Payload...),
		})
	}
	return rows, nil
}

// RequeueManagedCreate safely returns one failed managed create intent to
// pending. It never rewrites the raw source, never changes inventory, and never
// publishes anything itself: the existing managed worker claims the new
// generation later.
func (s *Store) RequeueManagedCreate(ctx context.Context, id, expectedGeneration uint64, operator, reason string) error {
	return s.requeueManagedCreate(ctx, managedCreateKind, id, expectedGeneration, operator, reason)
}

// RequeueManagedCreateKind is the kind-checked entrypoint used by the admin RPC.
// Only managed_create is recoverable; every other kind is explicitly unsupported.
func (s *Store) RequeueManagedCreateKind(ctx context.Context, kind string, id, expectedGeneration uint64, operator, reason string) error {
	if kind != managedCreateKind {
		return ErrManagedKindUnsupported
	}
	return s.requeueManagedCreate(ctx, kind, id, expectedGeneration, operator, reason)
}

func unsafeManagedRecovery(format string, a ...any) error {
	return mallerr.E(mallerr.CodeFulfillmentInProgress, false, format, a...)
}

func (s *Store) requeueManagedCreate(ctx context.Context, kind string, id, expectedGeneration uint64, operator, reason string) error {
	if kind != managedCreateKind {
		return ErrManagedKindUnsupported
	}
	// Generation 0 is a legal never-claimed source; only the overflow sentinel is
	// rejected (the requeue increments it).
	if !validAdminID(id) || expectedGeneration == math.MaxUint64 {
		return mallerr.E(mallerr.CodeInvalidParam, false, "任务 ID/代数越界")
	}
	if !validAdminText(operator, 128) || !validAdminText(reason, 512) {
		return mallerr.E(mallerr.CodeInvalidParam, false, "operator 须 1..128、reason 须 1..512 个有效字符")
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	// Unlocked pre-read only locates the immutable raw anchors. Nothing here is
	// authority: every decision is re-read under the canonical lock order.
	var candidate ManagedOutboxRow
	err := s.db.WithContext(ctx).Raw(`SELECT id,voucher_no,payload,status,next_run_at,generation,lease_owner,lease_until,dependency_attempts
FROM seckill_outbox WHERE id=? AND kind=?`, id, OutboxCreateOrder).Scan(&candidate).Error
	if err != nil {
		return err
	}
	if candidate.ID == 0 {
		return ErrNotFound
	}
	if candidate.Status != 3 {
		// Already pending/done or actively claimed: a stale request, not a new
		// recovery, and it must not append a second audit.
		return mallerr.E(mallerr.CodeIdempotencyConflict, false, "任务已不在失败态")
	}
	if candidate.Generation != expectedGeneration {
		return mallerr.E(mallerr.CodeIdempotencyConflict, false, "任务代数不匹配")
	}
	ev, decodeErr := decodeManagedPayload(candidate.Payload, candidate.VoucherNo)
	if decodeErr != nil {
		return unsafeManagedRecovery("原始 payload 无法安全恢复: %v", decodeErr)
	}
	if ev.PolicyVersion != mallsale.PolicyManaged {
		return unsafeManagedRecovery("仅支持 policy2 管理来源")
	}
	if _, clockErr := s.managedNowValid(); clockErr != nil {
		return clockErr
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		fresh, err := s.managedNowValid()
		if err != nil {
			return err
		}
		// Full policy2 source validation under goods→activity→allocation→ticket.
		state, err := s.validateManagedSourceLocked(ctx, tx, ev, fresh)
		if err != nil {
			if errors.Is(err, ErrManagedNotReady) || errors.Is(err, ErrManagedPayloadConflict) {
				return unsafeManagedRecovery("来源不可安全恢复: %v", err)
			}
			return err
		}
		if state != managedSourceClaimable {
			return unsafeManagedRecovery("票据已推进，建单意图不可重排")
		}
		// Outbox is locked last, after the anchor rows.
		var row struct {
			ID                         uint64
			VoucherNo                  string
			Payload                    []byte
			Status                     int8
			Generation, DependencyAtts uint64
			LeaseOwner                 string
			LeaseUntil                 int64
			LastError                  string
		}
		if err := tx.Raw(`SELECT id,voucher_no,payload,status,generation,dependency_attempts,lease_owner,lease_until,last_error
FROM seckill_outbox WHERE id=? AND kind=? FOR UPDATE`, id, OutboxCreateOrder).Scan(&row).Error; err != nil {
			return err
		}
		if row.ID == 0 {
			return ErrNotFound
		}
		if row.Status != 3 || row.Generation != expectedGeneration || row.VoucherNo != candidate.VoucherNo || string(row.Payload) != string(candidate.Payload) {
			return mallerr.E(mallerr.CodeIdempotencyConflict, false, "任务状态/代数已变化")
		}
		if row.LeaseUntil > fresh.UnixMilli() && row.LeaseOwner != "" {
			return unsafeManagedRecovery("任务存在活跃租约")
		}
		next := row.Generation + 1
		if err := appendManagedAuditTx(tx, id, row.Generation, next, operator, reason, row.LastError, fresh); err != nil {
			return err
		}
		result := tx.Exec(`UPDATE seckill_outbox SET status=1,generation=?,lease_owner='',lease_until=0,last_error='',next_run_at=?
WHERE id=? AND kind=? AND status=3 AND generation=?`, next, fresh, id, OutboxCreateOrder, row.Generation)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return mallerr.E(mallerr.CodeIdempotencyConflict, false, "任务重排竞争失败")
		}
		return nil
	})
}

// appendManagedAuditTx writes exactly one append-only recovery audit row. The
// source/message identity is the outbox ID as a decimal string.
func appendManagedAuditTx(tx *gorm.DB, id, from, to uint64, operator, reason, lastError string, now time.Time) error {
	message := []rune(lastError)
	if len(message) > 512 {
		message = message[:512]
	}
	return tx.Exec(`INSERT INTO mall_task_audits(source,message_id,from_generation,to_generation,operator,reason,error,created_at)
VALUES(?,?,?,?,?,?,?,?)`, "seckill_managed_create", fmt.Sprintf("%d", id), from, to, operator, reason, string(message), now.UnixMilli()).Error
}

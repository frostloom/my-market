package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/pkg/quota"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type PromotionConfig struct {
	SeckillPriceCent int64
	Quantity         int32
	StartAt, EndAt   time.Time
}

func (s *Store) ConfigurePromotion(ctx context.Context, goodsID, expectedGoodsVersion uint64, config PromotionConfig, operator string) (*ActivityRow, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var out *ActivityRow
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Out-of-domain IDs have no valid row to lock; reject before lookup. All
		// configuration/version/business validation for real IDs is lock-protected.
		if goodsID == 0 || goodsID > mallsale.MaxExactID {
			return mallerr.E(mallerr.CodeInvalidParam, false, "商品 ID 不在精确整数范围")
		}
		gs, err := mallsale.LockGoods(tx, []uint64{goodsID})
		if err != nil {
			return err
		}
		g := gs[0]
		now := time.Now().Truncate(time.Millisecond)
		invalid := func(msg string) error { return mallerr.E(mallerr.CodeInvalidParam, false, "%s", msg) }
		if config.Quantity < 1 || config.Quantity > 1000000 || config.SeckillPriceCent < 1 || config.SeckillPriceCent > quota.MaxCashLua {
			return invalid("活动数量/价格越界")
		}
		validTime := func(t time.Time) bool {
			return !t.IsZero() && t.UnixMilli() > 0 && t.UnixMilli() <= mallsale.MaxEpochMS
		}
		if !validTime(config.StartAt) || !validTime(config.EndAt) || config.StartAt.UnixMilli() >= config.EndAt.UnixMilli() || config.EndAt.UnixMilli() <= now.UnixMilli() {
			return invalid("活动时间窗非法或结束不在未来")
		}
		if !utf8.ValidString(operator) || strings.TrimSpace(operator) != operator || utf8.RuneCountInString(operator) < 1 || utf8.RuneCountInString(operator) > 128 {
			return invalid("operator 须为 1..128 个有效字符")
		}
		for _, r := range operator {
			if unicode.IsControl(r) {
				return invalid("operator 不允许控制字符")
			}
		}
		if g.Type != 1 && g.Type != 2 {
			return mallerr.E(mallerr.CodeGoodsTypeNotAllowed, false, "商品类型不支持促销")
		}
		if g.Type == 2 && g.Limited != 0 && g.Limited != 1 {
			return mallerr.E(mallerr.CodeInternal, false, "充值商品库存模式损坏")
		}
		if g.Type == 2 && (g.FaceValueCent < 0 || g.FaceValueCent > quota.MaxCashLua || g.BonusCent < 0 || g.BonusCent > quota.MaxCashLua || g.FaceValueCent > quota.MaxCashLua-g.BonusCent || (g.FaceValueCent == 0 && g.BonusCent == 0)) {
			return mallerr.E(mallerr.CodeGoodsTypeNotAllowed, false, "充值权益须为正且不超过现金上限")
		}
		if g.OnSale != 1 {
			return mallerr.E(mallerr.CodeGoodsOffSale, false, "商品已下架")
		}
		if g.PriceCent < 1 || g.PriceCent > quota.MaxCashLua || config.SeckillPriceCent > g.PriceCent {
			return invalid("促销价不能高于当前普通价")
		}
		if g.SaleModeVersion != expectedGoodsVersion {
			return mallerr.E(mallerr.CodeIdempotencyConflict, false, "商品销售版本不匹配")
		}
		if g.SaleModeVersion == math.MaxUint64 {
			return invalid("商品销售版本耗尽")
		}
		if err := mallsale.PopulateViews(tx, gs, now, true); err != nil {
			return err
		}
		// Current reads serialize against goods/configure. Legacy live/pending drafts
		// require explicit drain; never infer conversion or touch Redis recovery keys.
		var existing []ActivityRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("goods_id=?", goodsID).Order("id ASC").Find(&existing).Error; err != nil {
			return err
		}
		for _, a := range existing {
			if a.PolicyVersion == 2 && a.PromotionState != mallsale.StateStopped {
				return mallerr.E(mallerr.CodeIdempotencyConflict, false, "商品已有未停止管理活动")
			}
			if a.PolicyVersion != 0 && a.PolicyVersion != 2 {
				return mallerr.E(mallerr.CodeInternal, false, "未知活动策略")
			}
			if a.PolicyVersion == 0 && a.Status != 3 {
				return mallerr.E(mallerr.CodeIdempotencyConflict, false, "legacy 活动尚未显式 drain")
			}
			var live int64
			if err := tx.Table("seckill_orders").Where("activity_id=? AND status IN (1,2)", a.ID).Count(&live).Error; err != nil {
				return err
			}
			if a.PolicyVersion == 0 && live > 0 {
				return mallerr.E(mallerr.CodeIdempotencyConflict, false, "legacy 待完成凭证尚未 drain")
			}
			if a.PolicyVersion == 0 {
				var pending bool
				if err := tx.Raw("SELECT EXISTS(SELECT 1 FROM seckill_outbox WHERE status=1 AND CAST(JSON_UNQUOTE(JSON_EXTRACT(payload,'$.activity_id')) AS UNSIGNED)=?)", a.ID).Scan(&pending).Error; err != nil {
					return err
				}
				if pending {
					return mallerr.E(mallerr.CodeIdempotencyConflict, false, "legacy 耐久意图尚未 drain")
				}
				// A cutover record that exists for this legacy activity must be fully
				// normalized (phase3) before a NEW managed activity for the same goods
				// may be configured. A phase1/2 record means unresolved legacy orders
				// or an unconfirmed price; the block is per-goods (it never blocks
				// ordinary purchase or another goods' activity).
				cutover, err := s.legacyCutoverForActivity(ctx, tx, a.ID)
				if err != nil {
					return err
				}
				if cutover != nil && cutover.Phase != CutoverNormalizedReady {
					return mallerr.E(mallerr.CodeIdempotencyConflict, false, "legacy cutover 尚未归一化完成（phase=%d）", cutover.Phase)
				}
				if cutover != nil && cutover.Confirmed != 1 {
					return mallerr.E(mallerr.CodeIdempotencyConflict, false, "legacy cutover 普通价尚未确认")
				}
			}
		}
		if g.SaleMode != mallsale.Ordinary {
			return mallerr.E(mallerr.CodeIdempotencyConflict, false, "商品不在普通销售模式")
		}
		source := "unlimited"
		if g.Type == 1 || g.Limited == 1 {
			source = "finite_goods"
			res := tx.Exec("UPDATE goods SET stock=stock-? WHERE id=? AND stock>=?", config.Quantity, goodsID, config.Quantity)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return mallerr.E(mallerr.CodeOutOfStock, false, "库存不足以分配活动预算")
			}
		}
		a := ActivityRow{GoodsID: goodsID, PriceCent: config.SeckillPriceCent, TotalStock: config.Quantity, StartAt: config.StartAt.Truncate(time.Millisecond), EndAt: config.EndAt.Truncate(time.Millisecond), Status: 1, PolicyVersion: 2, PromotionVersion: 1, OrdinaryPriceCent: g.PriceCent, EffectiveDeadlineMs: config.EndAt.UnixMilli(), PromotionState: 1, AllocationSource: source}
		if err := tx.Create(&a).Error; err != nil {
			return err
		}
		allocation := AllocationRow{ActivityID: a.ID, GoodsID: goodsID, Source: source, Total: uint64(config.Quantity), Version: 1, CreatedAtMs: now.UnixMilli(), UpdatedAtMs: now.UnixMilli()}
		if err := tx.Create(&allocation).Error; err != nil {
			return err
		}
		a.AllocationID = allocation.ID
		if err := tx.Model(&ActivityRow{}).Where("id=?", a.ID).Update("allocation_id", a.AllocationID).Error; err != nil {
			return err
		}
		if err := tx.Table("goods").Where("id=?", goodsID).Updates(map[string]any{"sale_mode": 1, "sale_mode_version": g.SaleModeVersion + 1, "active_promotion_id": a.ID}).Error; err != nil {
			return err
		}
		payload := PreparePayload{SchemaVersion: 1, ActivityID: a.ID, GoodsID: goodsID, AllocationID: allocation.ID, AllocationSource: source, Quantity: config.Quantity, OrdinaryPriceCent: g.PriceCent, SeckillPriceCent: a.PriceCent, StartAtMs: a.StartAt.UnixMilli(), EndAtMs: a.EndAt.UnixMilli(), EffectiveDeadlineMs: a.EffectiveDeadlineMs, PromotionVersion: 1, ItemType: g.Type, FaceCent: g.FaceValueCent, BonusCent: g.BonusCent, Operator: operator}
		if err := enqueuePrepareTx(tx, payload, now.UnixMilli()); err != nil {
			return err
		}
		// The natural promotion end is registered in this same transaction, with
		// the original accepted end instant and acceptance time. It is never derived
		// from a later worker clock, and a manual stop never moves it.
		if err := SchedulePromotionDeadlineTx(ctx, tx, &a, now); err != nil {
			return err
		}
		out = &a
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// PreparePayload is frozen at SQL acceptance; no consumer-time goods reread.
type PreparePayload struct {
	SchemaVersion       uint32 `json:"schema_version"`
	ActivityID          uint64 `json:"activity_id"`
	GoodsID             uint64 `json:"goods_id"`
	AllocationID        uint64 `json:"allocation_id"`
	AllocationSource    string `json:"allocation_source"`
	Quantity            int32  `json:"quantity"`
	OrdinaryPriceCent   int64  `json:"ordinary_price_cent"`
	SeckillPriceCent    int64  `json:"seckill_price_cent"`
	StartAtMs           int64  `json:"start_at_ms"`
	EndAtMs             int64  `json:"end_at_ms"`
	EffectiveDeadlineMs int64  `json:"effective_deadline_ms"`
	PromotionVersion    uint64 `json:"promotion_version"`
	ItemType            int8   `json:"item_type"`
	FaceCent            int64  `json:"face_cent"`
	BonusCent           int64  `json:"bonus_cent"`
	Operator            string `json:"operator"`
}

// No public prepare/dispatch API exists until Task5b. This writes the protocol
// row directly in the seckill-owned transaction, never imports order Store.
func enqueuePrepareTx(tx *gorm.DB, p PreparePayload, now int64) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	id := fmt.Sprintf("promotion.prepare:%d:1", p.ActivityID)
	if err := tx.Exec(`INSERT INTO mall_message_outbox (event_id,topic,event_type,schema_version,aggregate_id,aggregate_version,occurred_at_ms,payload_raw,payload,deliver_at,next_run_at,status,created_at,updated_at) VALUES (?,'mall_seckill_orders_v2','promotion.prepare',1,?,1,?,?,?,0,?,1,?,?) ON DUPLICATE KEY UPDATE event_id=event_id`, id, strconv.FormatUint(p.ActivityID, 10), now, raw, string(raw), now, now, now).Error; err != nil {
		return err
	}
	var accepted struct {
		PayloadRaw                    []byte
		EventType, Topic, AggregateID string
		SchemaVersion                 uint32
		AggregateVersion              uint64
		DeliverAt                     int64
	}
	if err := tx.Table("mall_message_outbox").Select("payload_raw,event_type,topic,aggregate_id,schema_version,aggregate_version,deliver_at").Where("event_id=?", id).Take(&accepted).Error; err != nil {
		return err
	}
	if string(accepted.PayloadRaw) != string(raw) || accepted.EventType != "promotion.prepare" || accepted.Topic != "mall_seckill_orders_v2" || accepted.AggregateID != strconv.FormatUint(p.ActivityID, 10) || accepted.SchemaVersion != 1 || accepted.AggregateVersion != 1 || accepted.DeliverAt != 0 {
		return errors.New("seckill: immutable prepare intent conflict")
	}
	return nil
}

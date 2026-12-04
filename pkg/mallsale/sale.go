// Package mallsale owns shared SQL goods/mode reads; no service Store or RPCs.
package mallsale

import (
	"errors"
	"sort"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/quota"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	Ordinary      int8   = 0
	Preparing     int8   = 1
	Promotion     int8   = 2
	PolicyManaged uint32 = 2
	// PolicyNormalizedLegacy is the internal origin policy of one legacy M order
	// normalized onto the controlled quotation core. It is never a public
	// acceptance policy: seckill_activities stay policy0/status3 and the legacy
	// stock source stays legacy_independent. For this policy only,
	// mall_order_origins.allocation_id is 0 and promotion_version carries the
	// canonical mall_legacy_cutovers.id (no new origin column).
	PolicyNormalizedLegacy uint32 = 3
	StatePreparing         int8   = 1
	StateActive            int8   = 2
	StateStopped           int8   = 3
	StateRecoveryBlocked   int8   = 4
	MaxEpochMS             int64  = 253402300799999
	MaxExactID             uint64 = 9007199254740991
)

// GoodsRow is a SQL row, not a cross-service Store. View fields never persist.
type GoodsRow struct {
	ID                                                 uint64
	Type                                               int8
	CategoryID                                         uint64
	Name, Subtitle                                     string
	PriceCent, OrigPriceCent, FaceValueCent, BonusCent int64
	ImageURL                                           string `gorm:"column:image_url"`
	Detail                                             *string
	Stock                                              int
	Limited                                            int8
	RefPlanID                                          uint64
	OnSale                                             int8
	CreatedAt, UpdatedAt                               time.Time
	SaleMode                                           int8
	SaleModeVersion, ActivePromotionID                 uint64
	EffectiveMode                                      string `gorm:"-"`
	EffectivePriceCent                                 int64  `gorm:"-"`
	PromotionDeadlineMS                                int64  `gorm:"-"`
}

func (GoodsRow) TableName() string { return "goods" }

type Activity struct {
	ID, GoodsID                                      uint64
	PriceCent                                        int64 `gorm:"column:seckill_price_cent"`
	PolicyVersion                                    uint32
	PromotionVersion                                 uint64
	OrdinaryPriceCent, EffectiveDeadlineMS, StopAtMS int64
	PromotionState                                   int8
	AllocationID                                     uint64
	AllocationSource                                 string
	StartAt, EndAt                                   time.Time
	Status                                           int8
}

func (Activity) TableName() string { return "seckill_activities" }

func corrupt() error {
	return mallerr.E(mallerr.CodeInternal, false, "商品销售模式/活动指针损坏")
}

// Effective computes a SQL-only view at the supplied instant. Preparing always
// stays closed; an expired ACTIVE row exposes ordinary price without reclaiming
// its allocation. Raw pointers/version remain visible for recovery/audit.
func Effective(g *GoodsRow, a *Activity, now time.Time) error {
	g.EffectiveMode = "ordinary"
	g.EffectivePriceCent = g.PriceCent
	g.PromotionDeadlineMS = 0
	if g.SaleMode == Ordinary && g.ActivePromotionID == 0 {
		return nil
	}
	if g.SaleMode < Ordinary || g.SaleMode > Promotion || a == nil || a.ID != g.ActivePromotionID || a.GoodsID != g.ID || a.PolicyVersion != PolicyManaged || a.PromotionVersion == 0 || a.AllocationID == 0 || g.SaleModeVersion == 0 || now.IsZero() || now.UnixMilli() <= 0 || now.UnixMilli() > MaxEpochMS {
		return corrupt()
	}
	if a.OrdinaryPriceCent < 1 || a.OrdinaryPriceCent > quota.MaxCashLua || a.PriceCent < 1 || a.PriceCent > a.OrdinaryPriceCent || a.EffectiveDeadlineMS <= 0 || a.EffectiveDeadlineMS > MaxEpochMS || a.StartAt.IsZero() || !a.StartAt.Before(a.EndAt) || a.StopAtMS < 0 || a.StopAtMS > MaxEpochMS || (a.AllocationSource != "finite_goods" && a.AllocationSource != "unlimited") {
		return corrupt()
	}
	deadline := a.EndAt.UnixMilli()
	if deadline <= 0 || deadline > MaxEpochMS {
		return corrupt()
	}
	if a.StopAtMS > 0 && a.StopAtMS < deadline {
		deadline = a.StopAtMS
	}
	if a.EffectiveDeadlineMS != deadline {
		return corrupt()
	}
	g.PromotionDeadlineMS = deadline
	switch a.PromotionState {
	case StatePreparing, StateRecoveryBlocked:
		if g.SaleMode != Preparing && !(a.PromotionState == StateRecoveryBlocked && g.SaleMode == Promotion) {
			return corrupt()
		}
		g.EffectiveMode = "preparing"
	case StateActive:
		if g.SaleMode != Promotion {
			return corrupt()
		}
		if now.UnixMilli() < deadline {
			g.EffectiveMode = "promotion"
			g.EffectivePriceCent = a.PriceCent
		}
	case StateStopped:
		if g.SaleMode != Ordinary {
			return corrupt()
		}
	default:
		return corrupt()
	}
	return nil
}

// PopulateViews optionally locks managed activities AFTER all goods are locked.
func PopulateViews(db *gorm.DB, goods []GoodsRow, now time.Time, lock bool) error {
	for i := range goods {
		var a *Activity
		if goods[i].ActivePromotionID != 0 {
			row := Activity{}
			q := db
			if lock {
				q = q.Clauses(clause.Locking{Strength: "UPDATE"})
			}
			err := q.Where("id=?", goods[i].ActivePromotionID).Take(&row).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return corrupt()
			}
			if err != nil {
				return err
			}
			a = &row
		}
		if err := Effective(&goods[i], a, now); err != nil {
			return err
		}
	}
	return nil
}

// OrderGoodsProjection excludes unused rich text/timestamps from ordinary cart
// and checkout reads, while preserving every price/stock/type/mode input.
const OrderGoodsProjection = "id,type,category_id,name,subtitle,price_cent,orig_price_cent,face_value_cent,bonus_cent,image_url,stock,limited,ref_plan_id,on_sale,sale_mode,sale_mode_version,active_promotion_id"

// LockGoods acquires unique rows in ascending ID order via current reads. The
// caller owns the transaction; no downstream waits or cart/order lock precede it.
func LockGoods(tx *gorm.DB, ids []uint64) ([]GoodsRow, error) {
	return lockGoods(tx, ids, "")
}

// LockGoodsLean shares the exact locking algorithm but selects only ordinary
// commerce fields. Full goods detail reads continue to use the complete model.
func LockGoodsLean(tx *gorm.DB, ids []uint64) ([]GoodsRow, error) {
	return lockGoods(tx, ids, OrderGoodsProjection)
}

func lockGoods(tx *gorm.DB, ids []uint64, projection string) ([]GoodsRow, error) {
	sorted := append([]uint64(nil), ids...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	rows := make([]GoodsRow, 0, len(sorted))
	for i, id := range sorted {
		if i > 0 && id == sorted[i-1] {
			continue
		}
		var g GoodsRow
		// Derive each query from the unmodified transaction. Reusing a Select DB
		// across Take calls would accumulate WHERE id conditions on the same stmt.
		q := tx
		if projection != "" {
			q = q.Select(projection)
		}
		err := q.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", id).Take(&g).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, mallerr.E(mallerr.CodeGoodsNotFound, false, "商品不存在: %d", id)
		}
		if err != nil {
			return nil, err
		}
		rows = append(rows, g)
	}
	return rows, nil
}

func GuardOrdinary(g GoodsRow) error {
	if g.EffectiveMode != "ordinary" {
		return mallerr.E(mallerr.CodeSeckillNotOpen, false, "商品处于活动准备/促销模式，普通购买不可用")
	}
	return nil
}

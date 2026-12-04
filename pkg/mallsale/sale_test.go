package mallsale

import (
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"strings"
	"testing"
	"time"
)

func TestTask511LeanAndFullGoodsProjection(t *testing.T) {
	db, e := gorm.Open(mysql.New(mysql.Config{DSN: "unconnected:unconnected@tcp(127.0.0.1:1)/owned", SkipInitializeWithVersion: true}), &gorm.Config{DryRun: true, DisableAutomaticPing: true})
	if e != nil {
		t.Fatal(e)
	}
	stmt := db.Select(OrderGoodsProjection).Where("id=?", 1).Take(&GoodsRow{}).Statement.SQL.String()
	if strings.Contains(stmt, "detail") || strings.Contains(stmt, "created_at") || strings.Contains(stmt, "updated_at") {
		t.Fatalf("lean projection widened: %s", stmt)
	}
	full := db.Where("id=?", 1).Take(&GoodsRow{}).Statement.SQL.String()
	if !strings.Contains(full, "SELECT *") {
		t.Fatalf("full detail model unexpectedly narrowed: %s", full)
	}
	for _, col := range []string{"price_cent", "stock", "sale_mode", "sale_mode_version", "active_promotion_id"} {
		if !strings.Contains(stmt, col) {
			t.Errorf("missing %s: %s", col, stmt)
		}
	}
}

func TestEffectiveSQLDeadlineAndCorruption(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	for _, c := range []struct {
		name  string
		mode  int8
		state int8
		delta time.Duration
		want  string
		price int64
		bad   bool
	}{
		{"preparing", Preparing, StatePreparing, 0, "preparing", 130, false},
		{"active_before", Promotion, StateActive, -time.Millisecond, "promotion", 80, false},
		{"active_equal", Promotion, StateActive, 0, "ordinary", 130, false},
		{"active_after", Promotion, StateActive, time.Millisecond, "ordinary", 130, false},
		{"recovery_failclosed", Preparing, StateRecoveryBlocked, time.Hour, "preparing", 130, false},
		{"state_mismatch", Ordinary, StateActive, 0, "", 0, true},
		{"unknown_state", Promotion, 7, 0, "", 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := GoodsRow{ID: 1, PriceCent: 130, SaleMode: c.mode, ActivePromotionID: 2, SaleModeVersion: 1}
			a := Activity{ID: 2, GoodsID: 1, PriceCent: 80, OrdinaryPriceCent: 100, PolicyVersion: 2, PromotionVersion: 1, AllocationID: 3, AllocationSource: "finite_goods", StartAt: now.Add(-time.Hour), EndAt: now, EffectiveDeadlineMS: now.UnixMilli(), PromotionState: c.state}
			e := Effective(&g, &a, now.Add(c.delta))
			if (e != nil) != c.bad {
				t.Fatalf("error=%v", e)
			}
			if !c.bad && (g.EffectiveMode != c.want || g.EffectivePriceCent != c.price) {
				t.Fatalf("view=%+v", g)
			}
		})
	}
	g := GoodsRow{ID: 1, PriceCent: 100, SaleMode: Preparing, ActivePromotionID: 2}
	if e := Effective(&g, nil, now); e == nil {
		t.Fatal("dangling pointer accepted")
	}
	g = GoodsRow{ID: 1, PriceCent: 100}
	if e := Effective(&g, nil, now); e != nil || g.EffectiveMode != "ordinary" || g.EffectivePriceCent != 100 {
		t.Fatalf("legacy ordinary defaults=%+v %v", g, e)
	}
}

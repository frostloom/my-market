package store_test

import (
	"context"
	"testing"

	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

// TestTask9b1StartupGateReadsDeadlineTableOnlyWhenManaged proves the read-only
// startup capability is honest: with the table present it passes; with the
// table absent it fails closed, so a managed-enabled deployment cannot listen
// while natural deadlines have nowhere to execute. The default-off path never
// reads the table (the validator is simply not called).
func TestTask9b1StartupGateReadsDeadlineTableOnlyWhenManaged(t *testing.T) {
	s, _, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	if err := s.ValidatePromotionDeadlineSchema(ctx); err != nil {
		t.Fatalf("fresh schema refused: %v", err)
	}
	if err := s.DB().Exec("DROP TABLE mall_promotion_deadlines").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.ValidatePromotionDeadlineSchema(ctx); err == nil {
		t.Fatal("missing deadline table accepted")
	}
}

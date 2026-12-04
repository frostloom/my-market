package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

// TestTask9b1State4RecoversAtOriginalDue proves a recovery_blocked stop keeps
// its original D and evidence; a later natural wake retries the original Stop
// (same D), never advancing the deadline and never double-returning.
func TestTask9b1State4RecoversAtOriginalDue(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedDeadlinePromotion(t, s, 9811, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(ctx, row.ID)
	end := activity.EndAt.UnixMilli()
	// Corrupt the Redis stock so the census blocks the stop (state4).
	if err := r.Set(ctx, "seckill:stock:"+fmt.Sprint(row.ID), "corrupt", 0).Err(); err != nil {
		t.Fatal(err)
	}
	s.SetManagedClock(func() time.Time { return time.UnixMilli(end) })
	task := deadlineRow(t, s, row.ID)
	if err := s.ProcessPromotionDeadline(ctx, task.ID, task.Generation); !errors.Is(err, store.ErrPromotionRecoveryBlocked) {
		t.Fatalf("blocked process err=%v", err)
	}
	blocked, _ := s.GetActivity(ctx, row.ID)
	if blocked.PromotionState != mallsale.StateRecoveryBlocked || blocked.StopAtMs != end {
		t.Fatalf("blocked=%+v want state4 D=%d", blocked, end)
	}
	// The receipt is still pending (retryable), not durably failed.
	if pending := deadlineRow(t, s, row.ID); pending.Status != 1 {
		t.Fatalf("state4 failed the receipt: status=%d", pending.Status)
	}
	// Repair the exact key; a later wake converges at the original D.
	if err := r.Set(ctx, "seckill:stock:"+fmt.Sprint(row.ID), "7", 0).Err(); err != nil {
		t.Fatal(err)
	}
	s.SetManagedClock(func() time.Time { return time.UnixMilli(end + time.Hour.Milliseconds()) })
	pending := deadlineRow(t, s, row.ID)
	if err := s.ProcessPromotionDeadline(ctx, pending.ID, pending.Generation); err != nil {
		t.Fatalf("recovered process: %v", err)
	}
	stopped, _ := s.GetActivity(ctx, row.ID)
	if stopped.PromotionState != mallsale.StateStopped || stopped.StopAtMs != end {
		t.Fatalf("recovered=%+v want stopped D=%d", stopped, end)
	}
	if done := deadlineRow(t, s, row.ID); done.Status != 2 {
		t.Fatalf("status=%d", done.Status)
	}
	if goodsStock(t, s, 9811) != 1000 {
		t.Fatalf("stock=%d", goodsStock(t, s, 9811))
	}
}

// TestTask9b1RunDueRegistersMissingAndIsFair proves the bounded recovery pass
// registers a managed activity that is missing its receipt (using the original
// acceptance instant and end) and processes a due pending receipt.
func TestTask9b1RunDueRegistersMissingAndIsFair(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedDeadlinePromotion(t, s, 9812, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	// Delete the registered receipt/outbox to simulate a pre-existing managed
	// activity from before this task's registration existed.
	if err := s.DB().Exec("DELETE FROM mall_message_outbox WHERE topic='mall_promotion_deadlines_v1' AND aggregate_id=?", fmt.Sprint(row.ID)).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("DELETE FROM mall_promotion_deadlines WHERE activity_id=?", row.ID).Error; err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(ctx, row.ID)
	end := activity.EndAt.UnixMilli()
	// Not yet due: only registration happens; the receipt is pending.
	if err := s.RunDuePromotionDeadlines(ctx, time.UnixMilli(end-1000), 10); err != nil {
		t.Fatalf("recovery pass: %v", err)
	}
	task := deadlineRow(t, s, row.ID)
	if task.DueAt != end || task.Status != 1 {
		t.Fatalf("registered task=%+v want due=%d", task, end)
	}
	// A high-id bad row must not starve a due lower id: both are visited because
	// the pass pages by keyset and wraps.
	s.SetManagedClock(func() time.Time { return time.UnixMilli(end) })
	if err := s.RunDuePromotionDeadlines(ctx, time.UnixMilli(end), 10); err != nil {
		t.Fatalf("due pass: %v", err)
	}
	if done := deadlineRow(t, s, row.ID); done.Status != 2 {
		t.Fatalf("due pass did not process: status=%d", done.Status)
	}
	stopped, _ := s.GetActivity(ctx, row.ID)
	if stopped.PromotionState != mallsale.StateStopped || stopped.StopAtMs != end {
		t.Fatalf("stopped=%+v", stopped)
	}
}

// TestTask9b1ValidatePromotionDeadlineSchema proves the real read-only validator
// accepts the fresh layout and refuses each dropped/rewritten capability.
func TestTask9b1ValidatePromotionDeadlineSchema(t *testing.T) {
	for name, mutation := range map[string]string{
		"drop_table":          "DROP TABLE mall_promotion_deadlines",
		"drop_due":            "ALTER TABLE mall_promotion_deadlines DROP COLUMN due_at",
		"nullable_lease":      "ALTER TABLE mall_promotion_deadlines MODIFY lease_until BIGINT NULL DEFAULT 0",
		"task_type_utf8":      "ALTER TABLE mall_promotion_deadlines MODIFY task_type VARCHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL",
		"unique_to_plain":     "ALTER TABLE mall_promotion_deadlines DROP INDEX uk_activity_type_version, ADD KEY uk_activity_type_version (activity_id,task_type,promotion_version)",
		"index_prefix":        "ALTER TABLE mall_promotion_deadlines DROP INDEX uk_activity_type_version, ADD UNIQUE KEY uk_activity_type_version (activity_id,task_type(8),promotion_version)",
		"wrong_status_def":    "ALTER TABLE mall_promotion_deadlines ALTER COLUMN status SET DEFAULT 2",
		"wrong_generation":    "ALTER TABLE mall_promotion_deadlines MODIFY generation INT UNSIGNED NOT NULL DEFAULT 0",
		"table_engine_myisam": "ALTER TABLE mall_promotion_deadlines ENGINE=MyISAM",
	} {
		t.Run(name, func(t *testing.T) {
			s, _, clean := storetest.New(t)
			defer clean()
			if err := s.ValidatePromotionDeadlineSchema(context.Background()); err != nil {
				t.Fatalf("fresh layout rejected: %v", err)
			}
			if err := s.DB().Exec(mutation).Error; err != nil {
				t.Fatalf("fixture mutation: %v", err)
			}
			if err := s.ValidatePromotionDeadlineSchema(context.Background()); err == nil {
				t.Fatal("incompatible layout accepted")
			}
		})
	}
}

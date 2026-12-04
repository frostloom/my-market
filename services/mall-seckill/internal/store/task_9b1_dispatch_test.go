package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

// deadlineEnvelope builds the exact promotion.deadline envelope for a receipt.
func deadlineEnvelope(t *testing.T, s *store.Store, activityID uint64) mallmq.Envelope {
	t.Helper()
	task := deadlineRow(t, s, activityID)
	var raw []byte
	if err := s.DB().Table("mall_message_outbox").Select("payload_raw").
		Where("topic=? AND aggregate_id=?", seckill.PromotionDeadlineTopic, fmt.Sprint(activityID)).Row().Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return mallmq.Envelope{
		EventID: seckill.PromotionDeadlineEventID(task.ID, task.Generation), EventType: seckill.PromotionDeadlineEventType,
		SchemaVersion: 1, AggregateID: fmt.Sprint(activityID), AggregateVersion: task.PromotionVersion,
		OccurredAtMs: time.Now().UnixMilli(), Payload: raw,
	}
}

// TestTask9b1HandlePromotionDeadlineValidatesFourFields proves a valid envelope
// processes and an envelope whose payload differs from the SQL anchor is a
// deterministic rejection with no stock effect.
func TestTask9b1HandlePromotionDeadlineValidatesFourFields(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedDeadlinePromotion(t, s, 9821, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(ctx, row.ID)
	end := activity.EndAt.UnixMilli()
	s.SetManagedClock(func() time.Time { return time.UnixMilli(end) })
	env := deadlineEnvelope(t, s, row.ID)
	// Tamper with the payload activity id: the anchor mismatch must reject.
	tampered := env
	var p seckill.PromotionDeadlinePayload
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		t.Fatal(err)
	}
	p.ActivityID = p.ActivityID + 1
	tampered.Payload, _ = json.Marshal(p)
	tampered.AggregateID = fmt.Sprint(p.ActivityID)
	if err := s.HandlePromotionDeadline(ctx, tampered); !errors.Is(err, store.ErrPromotionDeadlineRejected) {
		t.Fatalf("tampered err=%v", err)
	}
	// The exact envelope processes and stops at the original end.
	if err := s.HandlePromotionDeadline(ctx, env); err != nil {
		t.Fatalf("exact handle: %v", err)
	}
	stopped, _ := s.GetActivity(ctx, row.ID)
	if stopped.PromotionState != 3 || stopped.StopAtMs != end {
		t.Fatalf("stopped=%+v", stopped)
	}
	if done := deadlineRow(t, s, row.ID); done.Status != 2 {
		t.Fatalf("status=%d", done.Status)
	}
}

// TestTask9b1RelayRoutesPastDueToNormalAndFutureToDelay proves the relay forwards
// a past-due intent on the NORMAL reservation topic with zero delay, and a
// future intent on the DELAY topic at its original due. Delivery acceptance
// marks the outbox row delivered, never the receipt done.
func TestTask9b1RelayRoutesPastDueToNormalAndFutureToDelay(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	future := seedDeadlinePromotion(t, s, 9822, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, future.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(ctx, future.ID)
	end := activity.EndAt.UnixMilli()
	// A future pass within the 24h window publishes on the DELAY topic.
	delay := &recordingPublisher{}
	normal := &recordingPublisher{}
	if err := s.RelayPromotionDeadlineIntents(ctx, delay, normal, time.UnixMilli(end-time.Minute.Milliseconds()), 10); err != nil {
		t.Fatalf("future relay: %v", err)
	}
	if len(delay.published) != 1 || len(normal.published) != 0 || delay.published[0].topic != seckill.PromotionDeadlineTopic {
		t.Fatalf("future routing delay=%v normal=%v", delay.published, normal.published)
	}
	// A separate past-due activity publishes on the NORMAL reservation topic.
	pastDue := seedDeadlinePromotion(t, s, 9823, 7)
	if err := s.PreparePromotion(ctx, pastDue.ID); err != nil {
		t.Fatal(err)
	}
	pastActivity, _ := s.GetActivity(ctx, pastDue.ID)
	pastEnd := pastActivity.EndAt.UnixMilli()
	if err := s.RelayPromotionDeadlineIntents(ctx, delay, normal, time.UnixMilli(pastEnd), 10); err != nil {
		t.Fatalf("past-due relay: %v", err)
	}
	if len(normal.published) != 1 || normal.published[0].topic != seckill.PromotionTopic || normal.published[0].env.AggregateID != fmt.Sprint(pastDue.ID) {
		t.Fatalf("past-due routing normal=%v", normal.published)
	}
	// The outbox row is delivered; the receipt stays pending until processed.
	var status int8
	if err := s.DB().Table("mall_message_outbox").Select("status").
		Where("topic=? AND aggregate_id=?", seckill.PromotionDeadlineTopic, fmt.Sprint(future.ID)).Scan(&status).Error; err != nil {
		t.Fatal(err)
	}
	if status != 2 {
		t.Fatalf("outbox status=%d", status)
	}
	if pending := deadlineRow(t, s, future.ID); pending.Status != 1 {
		t.Fatalf("relay completed the receipt: status=%d", pending.Status)
	}
}

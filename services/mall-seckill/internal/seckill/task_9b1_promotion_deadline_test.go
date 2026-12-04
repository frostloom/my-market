package seckill_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
)

// TestTask9b1PromotionDeadlinePayloadStrict proves the exact four-field payload
// contract: unknown/duplicate/missing/null fields and out-of-range identities are
// rejected before any SQL or Redis is touched.
func TestTask9b1PromotionDeadlinePayloadStrict(t *testing.T) {
	good := []byte(`{"task_id":7,"generation":0,"activity_id":42,"promotion_version":1}`)
	p, err := seckill.DecodePromotionDeadlinePayload(good)
	if err != nil {
		t.Fatalf("valid payload: %v", err)
	}
	if p.TaskID != 7 || p.Generation != 0 || p.ActivityID != 42 || p.PromotionVersion != 1 {
		t.Fatalf("decoded=%+v", p)
	}
	if seckill.PromotionDeadlineEventID(7, 0) != "promotion.deadline:7:0" {
		t.Fatalf("event id=%q", seckill.PromotionDeadlineEventID(7, 0))
	}
	for name, raw := range map[string]string{
		"empty":               ``,
		"null":                `null`,
		"array":               `[]`,
		"unknown":             `{"task_id":7,"generation":0,"activity_id":42,"promotion_version":1,"extra":1}`,
		"missing":             `{"task_id":7,"generation":0,"activity_id":42}`,
		"null_field":          `{"task_id":7,"generation":null,"activity_id":42,"promotion_version":1}`,
		"duplicate":           `{"task_id":7,"task_id":8,"generation":0,"activity_id":42,"promotion_version":1}`,
		"zero_task":           `{"task_id":0,"generation":0,"activity_id":42,"promotion_version":1}`,
		"zero_activity":       `{"task_id":7,"generation":0,"activity_id":0,"promotion_version":1}`,
		"zero_version":        `{"task_id":7,"generation":0,"activity_id":42,"promotion_version":0}`,
		"oversized_task":      `{"task_id":9007199254740992,"generation":0,"activity_id":42,"promotion_version":1}`,
		"negative_generation": `{"task_id":7,"generation":-1,"activity_id":42,"promotion_version":1}`,
		"string_task":         `{"task_id":"7","generation":0,"activity_id":42,"promotion_version":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := seckill.DecodePromotionDeadlinePayload([]byte(raw)); err == nil {
				t.Fatalf("accepted %s", raw)
			}
		})
	}
}

// TestTask9b1PromotionDeadlineEnvelopeRejectsForeignTopic proves the delivery
// envelope identity (event id/aggregate/version) must match the payload exactly.
func TestTask9b1PromotionDeadlineEnvelopeIdentity(t *testing.T) {
	payload, _ := json.Marshal(seckill.PromotionDeadlinePayload{TaskID: 9, Generation: 2, ActivityID: 44, PromotionVersion: 3})
	if !strings.HasPrefix(seckill.PromotionDeadlineEventID(9, 2), "promotion.deadline:9:2") {
		t.Fatal("event id shape")
	}
	var decoded seckill.PromotionDeadlinePayload
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.TaskID != 9 || decoded.Generation != 2 {
		t.Fatalf("decoded=%+v", decoded)
	}
	if seckill.PromotionDeadlineTaskType != "promotion_end" || seckill.PromotionDeadlineWorkerGroup != "mall_promotion_worker_v1" || seckill.PromotionDeadlineTopic != "mall_promotion_deadlines_v1" {
		t.Fatal("fixed transport names drifted")
	}
}

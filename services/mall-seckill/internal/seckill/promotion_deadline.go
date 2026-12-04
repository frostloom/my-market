package seckill

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/frostloom/my-market/pkg/mallmq"
)

// Fixed Task9b1 transport contract. The DELAY topic carries the natural
// promotion-deadline intent; a past-due wake is forwarded on the existing
// NORMAL reservation topic, so the original outbox row identity never changes.
const (
	PromotionDeadlineTopic       = "mall_promotion_deadlines_v1"
	PromotionDeadlineEventType   = "promotion.deadline"
	PromotionDeadlineTaskType    = "promotion_end"
	PromotionDeadlineWorkerGroup = "mall_promotion_worker_v1"
)

// PromotionDeadlinePayload is the exact four-field durable payload. No other
// field is accepted; the generation is the task generation captured when the
// outbox row was written (0 at scheduling, never rewritten).
type PromotionDeadlinePayload struct {
	TaskID           uint64 `json:"task_id"`
	Generation       uint64 `json:"generation"`
	ActivityID       uint64 `json:"activity_id"`
	PromotionVersion uint64 `json:"promotion_version"`
}

var promotionDeadlineFields = map[string]bool{
	"task_id": true, "generation": true, "activity_id": true, "promotion_version": true,
}

// PromotionDeadlineEventID is the stable durable identity of one generation.
func PromotionDeadlineEventID(taskID, generation uint64) string {
	return fmt.Sprintf("promotion.deadline:%d:%d", taskID, generation)
}

// DecodePromotionDeadlinePayload strictly decodes the exact four-field payload.
// Duplicate keys, unknown fields, nulls and out-of-range identities are rejected
// before any SQL or Redis is touched.
func DecodePromotionDeadlinePayload(raw []byte) (PromotionDeadlinePayload, error) {
	var p PromotionDeadlinePayload
	if len(raw) == 0 || string(raw) == "null" {
		return p, errors.New("promotion.deadline requires a JSON object")
	}
	duplicate, err := HasDuplicateTopLevelKeys(raw)
	if err != nil {
		return p, err
	}
	if duplicate {
		return p, errors.New("promotion.deadline has duplicate top-level keys")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return p, err
	}
	if len(fields) != 4 {
		return p, fmt.Errorf("promotion.deadline requires exactly 4 fields")
	}
	for key := range fields {
		if !promotionDeadlineFields[key] {
			return p, fmt.Errorf("promotion.deadline unknown field %s", key)
		}
	}
	for _, key := range []string{"task_id", "generation", "activity_id", "promotion_version"} {
		value, ok := fields[key]
		if !ok || string(value) == "null" {
			return p, fmt.Errorf("promotion.deadline missing/null %s", key)
		}
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, err
	}
	if p.TaskID == 0 || p.TaskID > maxExact || p.Generation > maxExact || p.ActivityID == 0 || p.ActivityID > maxExact || p.PromotionVersion == 0 || p.PromotionVersion > maxExact {
		return p, errors.New("promotion.deadline identity out of range")
	}
	return p, nil
}

// PromotionDeadlineConfig declares the independent DELAY topic/group. It is a
// separate config from the NORMAL reservation config because one publisher
// instance cannot mix topic types.
func PromotionDeadlineConfig(getenv func(string) string) (mallmq.Config, error) {
	return rocketMQConfig(getenv, PromotionDeadlineWorkerGroup, map[string]mallmq.TopicType{PromotionDeadlineTopic: mallmq.Delay})
}

// NewPromotionDeadlinePublisher opens the DELAY publisher for the owned topic.
func NewPromotionDeadlinePublisher(getenv func(string) string) (mallmq.Publisher, error) {
	c, err := PromotionDeadlineConfig(getenv)
	if err != nil {
		return nil, err
	}
	return mallmq.NewPublisher(c)
}

// NewPromotionDeadlineReceiver opens the independent single-consumer group.
func NewPromotionDeadlineReceiver(getenv func(string) string) (mallmq.Receiver, error) {
	c, err := PromotionDeadlineConfig(getenv)
	if err != nil {
		return nil, err
	}
	return mallmq.NewReceiver(c)
}

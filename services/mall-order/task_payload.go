package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
)

// Durable execution evidence is independent of the wake-up message and never
// overwritten after first capture. Billing remains the funds authority.
type executionPayload struct {
	SchemaVersion     uint32 `json:"schema_version"`
	OrderNo           string `json:"order_no"`
	TenantID          uint64 `json:"tenant_id"`
	LineNo            int32  `json:"line_no"`
	TaskType          int8   `json:"task_type"`
	GoodsID           uint64 `json:"goods_id"`
	Qty               int32  `json:"qty"`
	PriceSnapshotCent int64  `json:"price_snapshot_cent"`
	FaceValueCent     int64  `json:"face_value_cent"`
	BonusCent         int64  `json:"bonus_cent"`
	RefPlanID         uint64 `json:"ref_plan_id"`
	RefType           string `json:"ref_type"`
	RefID             string `json:"ref_id"`
}

// taskTypeFrozen exposes the frozen task type of a captured snapshot so the
// executor never trusts the mutable task row's type column after first capture.
func (p executionPayload) taskTypeFrozen() int8 { return p.TaskType }

// credit total must stay within the same cash ceiling the seckill reservation
// Lua enforces, not merely inside int64.
func creditTotalValid(face, bonus int64) bool {
	return face >= 0 && bonus >= 0 && face <= seckillMaxCent && bonus <= seckillMaxCent && face <= seckillMaxCent-bonus && face+bonus > 0
}

func snapshotExecution(o orderRow, i orderItemRow, t fulfillmentTaskRow) (executionPayload, error) {
	p := executionPayload{1, o.OrderNo, o.TenantID, i.LineNo, t.TaskType, i.GoodsID, i.Qty, i.PriceSnapshotCent, i.FaceValueCent, i.BonusCent, i.RefPlanID, "", fmt.Sprintf("%s:%d", o.OrderNo, i.LineNo)}
	if i.OrderID != o.ID || i.OrderNo != o.OrderNo || t.OrderNo != o.OrderNo || t.LineNo != i.LineNo || t.TaskType != i.Type || i.LineNo < 1 || o.TenantID == 0 || o.TenantID > math.MaxInt64 || i.GoodsID == 0 || i.Qty < 1 || i.PriceSnapshotCent <= 0 {
		return p, errors.New("mall-order: inconsistent execution snapshot")
	}
	switch t.TaskType {
	case taskTypeShip:
		p.RefType = "mall-ship"
	case taskTypeCredit:
		p.RefType = "mall"
		// face 0 + bonus > 0 is a legal (seckill) snapshot; the total must stay
		// within the cash ceiling the reservation Lua enforces.
		if i.Qty != 1 || !creditTotalValid(i.FaceValueCent, i.BonusCent) {
			return p, errors.New("mall-order: invalid credit snapshot")
		}
	case taskTypeSubscribe:
		p.RefType = "mall-sub"
		if i.Qty != 1 || i.RefPlanID == 0 || i.RefPlanID > math.MaxInt64 {
			return p, errors.New("mall-order: invalid subscription snapshot")
		}
	default:
		return p, errors.New("mall-order: unsupported execution task type")
	}
	return p, nil
}
// executionPayloadKeys is the exact schema1 field set. Presence is required even
// for zero-valued fields: a missing/null field must not silently become a
// different (accidental) snapshot.
var executionPayloadKeys = []string{
	"schema_version", "order_no", "tenant_id", "line_no", "task_type", "goods_id",
	"qty", "price_snapshot_cent", "face_value_cent", "bonus_cent", "ref_plan_id",
	"ref_type", "ref_id",
}

func validateExecution(raw []byte, want executionPayload) error {
	if len(raw) == 0 || len(raw) > 65536 {
		return errors.New("mall-order: missing/bounded execution payload required")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return fmt.Errorf("mall-order: invalid execution payload: %v", err)
	}
	if len(fields) != len(executionPayloadKeys) {
		return errors.New("mall-order: execution payload field set mismatch")
	}
	for _, key := range executionPayloadKeys {
		v, ok := fields[key]
		if !ok || len(v) == 0 || string(v) == "null" {
			return fmt.Errorf("mall-order: execution payload missing field %q", key)
		}
	}
	var p executionPayload
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return fmt.Errorf("mall-order: invalid execution payload: %w", err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errors.New("mall-order: trailing execution payload")
	}
	if p != want {
		return errors.New("mall-order: immutable execution payload conflict")
	}
	return nil
}

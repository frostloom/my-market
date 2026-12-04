package seckill_test

import (
	"encoding/json"
	"testing"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
)

// task6b2bFullPolicy2 is the complete frozen source contract: base nine fields,
// transport/event/policy metadata, ordinary/discount/allocation/version and the
// new immutable start/end window.
func task6b2bFullPolicy2() map[string]any {
	const voucher = "M20261127120000000001"
	return map[string]any{
		"voucher": voucher, "activity_id": 7, "tenant_id": 9, "goods_id": 9113,
		"price_cent": 90, "face_cent": 0, "bonus_cent": 0, "item_type": 1,
		"created_ms": 1795771200123,
		"event_id":   "seckill.reservation:" + voucher, "transport_version": 2, "policy_version": 2,
		"ordinary_price_cent": 100, "discount_deadline_ms": 1795774800123,
		"allocation_id": 3, "promotion_version": 1,
		"start_at_ms": 1795770000000, "end_at_ms": 1795774800123,
	}
}

func task6b2bFields(t *testing.T, values map[string]any) map[string]json.RawMessage {
	t.Helper()
	b, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func TestTask6b2bVersionFieldsRequireFrozenStartEnd(t *testing.T) {
	if err := seckill.ValidateVersionFields(task6b2bFields(t, task6b2bFullPolicy2())); err != nil {
		t.Fatalf("complete policy2 rejected: %v", err)
	}
	for _, missing := range []string{"start_at_ms", "end_at_ms"} {
		fields := task6b2bFullPolicy2()
		delete(fields, missing)
		if err := seckill.ValidateVersionFields(task6b2bFields(t, fields)); err == nil {
			t.Errorf("policy2 missing %s accepted", missing)
		}
		fields = task6b2bFullPolicy2()
		fields[missing] = nil
		if err := seckill.ValidateVersionFields(task6b2bFields(t, fields)); err == nil {
			t.Errorf("policy2 null %s accepted", missing)
		}
	}
}

func TestTask6b2bVersionFieldsPolicy1ForbidsWindowPresence(t *testing.T) {
	for name, value := range map[string]any{"zero": 0, "null": nil, "value": 1795774800123} {
		t.Run(name, func(t *testing.T) {
			for _, key := range []string{"start_at_ms", "end_at_ms"} {
				fields := task6b2bFullPolicy2()
				fields["policy_version"] = 1
				delete(fields, "ordinary_price_cent")
				delete(fields, "discount_deadline_ms")
				delete(fields, "allocation_id")
				delete(fields, "promotion_version")
				delete(fields, "start_at_ms")
				delete(fields, "end_at_ms")
				fields[key] = value
				if err := seckill.ValidateVersionFields(task6b2bFields(t, fields)); err == nil {
					t.Fatalf("policy1 accepted %s presence", key)
				}
			}
		})
	}
	fields := task6b2bFullPolicy2()
	fields["policy_version"] = 1
	delete(fields, "ordinary_price_cent")
	delete(fields, "discount_deadline_ms")
	delete(fields, "allocation_id")
	delete(fields, "promotion_version")
	delete(fields, "start_at_ms")
	delete(fields, "end_at_ms")
	if err := seckill.ValidateVersionFields(task6b2bFields(t, fields)); err != nil {
		t.Fatalf("legacy policy1 shape rejected: %v", err)
	}
}

func TestTask6b2bValidateVersionsWindowContract(t *testing.T) {
	base := seckill.ReservationEventV2{
		Voucher: "M20261127120000000001", ActivityID: 7, TenantID: 9, GoodsID: 9113,
		PriceCent: 90, ItemType: 1, CreatedAtMs: 1795771200123,
		EventID: "seckill.reservation:M20261127120000000001", TransportVersion: seckill.TransportRocketMQ, PolicyVersion: seckill.PolicyPromotionDeadline,
		OrdinaryPriceCent: 100, DiscountDeadlineMs: 1795774800123, AllocationID: 3, PromotionVersion: 1,
		StartAtMs: 1795770000000, EndAtMs: 1795774800123,
	}
	if err := base.ValidateVersions(); err != nil {
		t.Fatalf("complete policy2 rejected: %v", err)
	}
	for name, mutate := range map[string]func(*seckill.ReservationEventV2){
		"missing_start":        func(e *seckill.ReservationEventV2) { e.StartAtMs = 0 },
		"missing_end":          func(e *seckill.ReservationEventV2) { e.EndAtMs = 0 },
		"end_not_after_start":  func(e *seckill.ReservationEventV2) { e.StartAtMs = e.EndAtMs },
		"deadline_not_end":     func(e *seckill.ReservationEventV2) { e.DiscountDeadlineMs++ },
		"created_before_start": func(e *seckill.ReservationEventV2) { e.CreatedAtMs = e.StartAtMs - 1 },
		"created_at_end":       func(e *seckill.ReservationEventV2) { e.CreatedAtMs = e.EndAtMs },
		"end_out_of_range":     func(e *seckill.ReservationEventV2) { e.EndAtMs = 253402300800000 },
	} {
		t.Run(name, func(t *testing.T) {
			ev := base
			mutate(&ev)
			if err := ev.ValidateVersions(); err == nil {
				t.Fatal("invalid policy2 window accepted")
			}
		})
	}
	p1 := seckill.ReservationEventV2{
		Voucher: base.Voucher, ActivityID: 7, TenantID: 9, GoodsID: 9113, PriceCent: 90, ItemType: 1, CreatedAtMs: 1795771200123,
		EventID: base.EventID, TransportVersion: seckill.TransportRocketMQ, PolicyVersion: seckill.PolicyLegacyIndependent,
		StartAtMs: 1795770000000,
	}
	if err := p1.ValidateVersions(); err == nil {
		t.Fatal("policy1 accepted start window")
	}
}

func TestTask6b2bPolicy2RejectsUnknownFieldsAndDuplicates(t *testing.T) {
	fields := task6b2bFullPolicy2()
	fields["unexpected_field"] = 1
	if err := seckill.ValidatePolicy2Fields(task6b2bFields(t, fields)); err == nil {
		t.Fatal("policy2 unknown field accepted")
	}
	if err := seckill.ValidatePolicy2Fields(task6b2bFields(t, task6b2bFullPolicy2())); err != nil {
		t.Fatalf("complete policy2 fields rejected: %v", err)
	}
	const dup = `{"voucher":"M20261127120000000001","voucher":"M20261127120000000001"}`
	if found, err := seckill.HasDuplicateTopLevelKeys([]byte(dup)); err != nil || !found {
		t.Fatalf("duplicate keys undetected: found=%v err=%v", found, err)
	}
	clean, err := json.Marshal(task6b2bFullPolicy2())
	if err != nil {
		t.Fatal(err)
	}
	if found, err := seckill.HasDuplicateTopLevelKeys(clean); err != nil || found {
		t.Fatalf("clean payload flagged: found=%v err=%v", found, err)
	}
	if _, err := seckill.HasDuplicateTopLevelKeys([]byte(`[1]`)); err == nil {
		t.Fatal("non-object accepted")
	}
}

func TestTask6b2bLegacyEventEncodingUnchanged(t *testing.T) {
	ev := seckill.ReservationEventV2{Voucher: "M20261127120000000001", ActivityID: 7, TenantID: 9, GoodsID: 9113, PriceCent: 90, ItemType: 1, CreatedAtMs: 1795771200123}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"start_at_ms", "end_at_ms"} {
		if _, ok := fields[key]; ok {
			t.Fatalf("legacy encoding emitted %s", key)
		}
	}
	if err := ev.ValidateVersions(); err != nil {
		t.Fatalf("legacy event rejected: %v", err)
	}
}

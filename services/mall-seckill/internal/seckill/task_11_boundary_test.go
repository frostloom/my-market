package seckill

import (
	"encoding/json"
	"errors"
	"testing"
)

// The Go half of the seckill ↔ Trade boundary.
//
// Trade consumes `CreateOrderForSeckillReservation` and owns the order; Go
// publishes the accepted reservation and nothing else. These tests pin the
// wire shape the two languages must agree on: the payload the producer sends
// is exactly the snapshot fields Trade reads, and the Kafka "accepted" fact is
// a different message that drives no business.
//
// Each test names the production change that would make it fail.

// TestReservationEnvelopeCarriesTheContractPayload fails if the producer's
// payload drifts from the frozen contract: the reservation id, allocation id
// and the snapshot's field names are what Trade decodes.
func TestReservationEnvelopeCarriesTheContractPayload(t *testing.T) {
	ev := ReservationEventV2{
		Voucher:            "S20261206100000000001",
		ActivityID:         9101,
		TenantID:           920701,
		GoodsID:            6001,
		PriceCent:          1990,
		FaceCent:           2990,
		ItemType:           1,
		CreatedAtMs:        1795771200000,
		EventID:            "seckill.reservation:S20261206100000000001",
		TransportVersion:   TransportRocketMQ,
		PolicyVersion:      PolicyPromotionDeadline,
		OrdinaryPriceCent:  2990,
		DiscountDeadlineMs: 1795777200000,
		AllocationID:       77,
		PromotionVersion:   3,
		StartAtMs:          1795770000000,
		EndAtMs:            1795777200000,
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// These are the keys the contract's snapshot and command use, under the
	// names Trade decodes. A rename here is a wire break the parity test cannot
	// see from the Java side.
	for _, key := range []string{
		"voucher", "allocation_id", "activity_id", "goods_id", "price_cent",
		"ordinary_price_cent", "created_ms", "start_at_ms", "end_at_ms",
		"promotion_version",
	} {
		if _, ok := fields[key]; !ok {
			t.Errorf("payload lost %q; the Trade contract decodes it", key)
		}
	}
}

// TestAcceptedFactIsNotTheCommand fails if the analysis fact and the business
// command are the same message. A consumer that drove orders from the Kafka
// fact would create orders from an analytics stream that is allowed to lag,
// drop or duplicate; the command is the only driver.
func TestAcceptedFactIsNotTheCommand(t *testing.T) {
	if ReservationEventType == AcceptedFactType {
		t.Fatalf("the command type %q must differ from the analysis fact %q",
			ReservationEventType, AcceptedFactType)
	}
	if ReservationEventType != "seckill.reservation" {
		t.Fatalf("the command type changed; Trade's consumer group is bound to %q",
			ReservationEventType)
	}
}

// TestReleaseRequestIsASeparateMessage fails if a release reuses the create
// command. Trade decides what a release does from the message type, and a
// release that looked like a create would take a second unit.
func TestReleaseRequestIsASeparateMessage(t *testing.T) {
	if ReleaseRequestedType == ReservationEventType || ReleaseRequestedType == AcceptedFactType {
		t.Fatalf("the release type %q collides with another boundary message", ReleaseRequestedType)
	}
}

// TestSnapshotWindowIsFrozen fails if the window a command carries can be
// rewritten after acceptance. Trade judges a late command by this window, so a
// mutable one would let a command accepted after the campaign still create an
// order.
func TestSnapshotWindowIsFrozen(t *testing.T) {
	ev := ReservationEventV2{
		Voucher: "S20261206100000000001", ActivityID: 9101, TenantID: 920701, GoodsID: 6001,
		PriceCent: 1990, FaceCent: 2990, ItemType: 1, CreatedAtMs: 1795771200000,
		EventID: "seckill.reservation:S20261206100000000001", TransportVersion: TransportRocketMQ,
		PolicyVersion: PolicyPromotionDeadline, OrdinaryPriceCent: 2990,
		DiscountDeadlineMs: 1795777200000, AllocationID: 77, PromotionVersion: 3,
		StartAtMs: 1795770000000, EndAtMs: 1795777200000,
	}
	if err := ev.ValidateVersions(); err != nil {
		t.Fatalf("the frozen event must validate: %v", err)
	}

	// A created-at outside the frozen window is refused before anything is
	// published; there is no later step that could repair it.
	outside := ev
	outside.CreatedAtMs = 1795777300000
	if err := outside.ValidateVersions(); err == nil {
		t.Fatal("an acceptance after the frozen end must be refused")
	}

	deadlineMoved := ev
	deadlineMoved.DiscountDeadlineMs = 1795777200001
	if err := deadlineMoved.ValidateVersions(); !errors.Is(err, ErrPolicyNotReady) {
		t.Fatalf("a discount deadline that is not the frozen end must be refused, got %v", err)
	}
}

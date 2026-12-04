package seckill

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

var ErrPolicyNotReady = errors.New("seckill: promotion_deadline policy2 not ready (Task6 authority required)")

const (
	TransportKafka          uint32 = 0
	TransportRocketMQ       uint32 = 2
	PolicyLegacyIndependent uint32 = 1
	PolicyPromotionDeadline uint32 = 2
)

// policy2AllowedFields is the exact frozen source contract. Unknown top-level
// fields are rejected only for policy2; the legacy base shape keeps its
// established tolerance.
var policy2AllowedFields = map[string]bool{
	"voucher": true, "activity_id": true, "tenant_id": true, "goods_id": true,
	"price_cent": true, "face_cent": true, "bonus_cent": true, "item_type": true, "created_ms": true,
	"event_id": true, "transport_version": true, "policy_version": true,
	"ordinary_price_cent": true, "discount_deadline_ms": true, "allocation_id": true, "promotion_version": true,
	"start_at_ms": true, "end_at_ms": true,
}

func ValidLegacyVoucher(voucher string) bool {
	if len(voucher) != 21 || voucher[0] != 'M' {
		return false
	}
	for _, c := range voucher[1:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	_, err := time.Parse("20060102150405", voucher[1:15])
	return err == nil && voucher[15:] != "000000"
}

// ValidManagedVoucher accepts only the managed S format: S + 14 UTC timestamp
// digits + a 1..999999 sequence. It never accepts a legacy M voucher, and a
// random ordinary order number cannot satisfy the timestamp+sequence shape.
func ValidManagedVoucher(voucher string) bool {
	if len(voucher) != 21 || voucher[0] != 'S' {
		return false
	}
	for _, c := range voucher[1:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	if _, err := time.Parse("20060102150405", voucher[1:15]); err != nil {
		return false
	}
	seq := 0
	for _, c := range voucher[15:] {
		seq = seq*10 + int(c-'0')
	}
	return seq >= 1 && seq <= 999999
}

// ValidSeckillVoucher accepts a managed S or a legacy M reservation voucher.
func ValidSeckillVoucher(voucher string) bool {
	return ValidManagedVoucher(voucher) || ValidLegacyVoucher(voucher)
}

// ValidateVersions does not consult mutable goods or synthesize missing policy.
func (ev ReservationEventV2) ValidateVersions() error {
	if ev.EventID == "" && ev.TransportVersion == 0 && ev.PolicyVersion == 0 && ev.OrdinaryPriceCent == 0 && ev.DiscountDeadlineMs == 0 && ev.AllocationID == 0 && ev.PromotionVersion == 0 && ev.StartAtMs == 0 && ev.EndAtMs == 0 {
		return nil
	}
	if strings.TrimSpace(ev.EventID) == "" || ev.EventID != "seckill.reservation:"+ev.Voucher || ev.TransportVersion != TransportRocketMQ {
		return errors.New("invalid event identity/transport version")
	}
	switch ev.PolicyVersion {
	case PolicyLegacyIndependent:
		if ev.OrdinaryPriceCent != 0 || ev.DiscountDeadlineMs != 0 || ev.AllocationID != 0 || ev.PromotionVersion != 0 {
			return errors.New("policy1 must not fabricate promotion metadata")
		}
		// The managed window is policy2-only; presence (even zero) is a conflict.
		if ev.StartAtMs != 0 || ev.EndAtMs != 0 {
			return errors.New("policy1 must not carry the managed start/end window")
		}
	case PolicyPromotionDeadline:
		if ev.OrdinaryPriceCent < 1 || ev.OrdinaryPriceCent > 99999999999999 || ev.DiscountDeadlineMs <= 0 || ev.DiscountDeadlineMs > 253402300799999 || ev.AllocationID == 0 || ev.PromotionVersion == 0 {
			return errors.New("policy2 requires ordinary price/deadline/allocation/promotion version")
		}
		// start <= created < end; the frozen discount deadline is exactly end and a
		// later Stop never rewrites the accepted raw snapshot. A missing/invalid
		// window is a typed not-ready source (Task9's producer supplies it), never a
		// durable poison and never synthesized from mutable state.
		if ev.StartAtMs <= 0 || ev.StartAtMs > 253402300799999 || ev.EndAtMs <= ev.StartAtMs || ev.EndAtMs > 253402300799999 {
			return fmt.Errorf("%w: policy2 requires a valid start/end window", ErrPolicyNotReady)
		}
		if ev.DiscountDeadlineMs != ev.EndAtMs {
			return fmt.Errorf("%w: policy2 discount deadline must equal the frozen end", ErrPolicyNotReady)
		}
		if ev.CreatedAtMs < ev.StartAtMs || ev.CreatedAtMs >= ev.EndAtMs {
			return fmt.Errorf("%w: policy2 acceptance must lie inside the frozen window", ErrPolicyNotReady)
		}
	default:
		return errors.New("unknown policy version")
	}
	return nil
}

// Presence is checked separately from values: explicit zero/null/partial metadata
// is not a legacy event. Called before typed decode/re-encoding can erase it.
func ValidateVersionFields(fields map[string]json.RawMessage) error {
	keys := []string{"event_id", "transport_version", "policy_version", "ordinary_price_cent", "discount_deadline_ms", "allocation_id", "promotion_version"}
	present := false
	for _, k := range append(append([]string{}, keys...), "start_at_ms", "end_at_ms") {
		if _, ok := fields[k]; ok {
			present = true
		}
	}
	if !present {
		return nil
	}
	for _, k := range keys[:3] {
		raw, ok := fields[k]
		if !ok || string(raw) == "null" {
			return fmt.Errorf("missing/null %s", k)
		}
	}
	var tv, pv uint32
	if err := json.Unmarshal(fields["transport_version"], &tv); err != nil || tv != TransportRocketMQ {
		return errors.New("invalid transport_version")
	}
	if err := json.Unmarshal(fields["policy_version"], &pv); err != nil {
		return err
	}
	if pv == PolicyPromotionDeadline {
		for _, k := range append(append([]string{}, keys[3:]...), "start_at_ms", "end_at_ms") {
			raw, ok := fields[k]
			if !ok || string(raw) == "null" {
				if k == "start_at_ms" || k == "end_at_ms" {
					// The frozen window is a typed not-ready source (Task9 supplies it),
					// not a durable poison and never synthesized from mutable state.
					return fmt.Errorf("%w: policy2 missing/null %s", ErrPolicyNotReady, k)
				}
				return fmt.Errorf("missing/null %s", k)
			}
		}
	} else {
		// policy0/1 never carry the managed window, not even as explicit zero/null.
		for _, k := range []string{"start_at_ms", "end_at_ms"} {
			if _, ok := fields[k]; ok {
				return fmt.Errorf("policy%d must not carry %s", pv, k)
			}
		}
	}
	for _, k := range keys[3:] {
		if raw, ok := fields[k]; ok && string(raw) == "null" {
			return fmt.Errorf("null %s", k)
		}
	}
	return nil
}

// ValidatePolicy2Fields rejects unknown top-level fields in a complete policy2
// snapshot. Duplicate keys are detected separately by HasDuplicateTopLevelKeys.
func ValidatePolicy2Fields(fields map[string]json.RawMessage) error {
	for key := range fields {
		if !policy2AllowedFields[key] {
			return fmt.Errorf("policy2 unknown field %s", key)
		}
	}
	return nil
}

// HasDuplicateTopLevelKeys reports whether the top-level JSON object repeats a
// key. encoding/json silently keeps the last duplicate, which would let a raw
// payload smuggle a second immutable value.
func HasDuplicateTopLevelKeys(raw []byte) (bool, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return false, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return false, errors.New("top-level JSON value is not an object")
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return false, err
		}
		key, ok := tok.(string)
		if !ok {
			return false, errors.New("invalid object key")
		}
		if seen[key] {
			return true, nil
		}
		seen[key] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return false, err
		}
	}
	if _, err := dec.Token(); err != nil {
		return false, err
	}
	if err := ensureEOF(dec); err != nil {
		return false, err
	}
	return false, nil
}

func ensureEOF(dec *json.Decoder) error {
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("trailing JSON value")
		}
		return err
	}
	return nil
}

// ReservationEventV2 is one comparable immutable snapshot. Zero metadata is
// legacy Kafka, never an instruction to migrate. Policy1 diagnostics add only
// identity and versions; policy2 carries the frozen start/end window so the
// order authority can arbitrate acceptance without re-reading mutable goods.
type ReservationEventV2 struct {
	Voucher            string `json:"voucher"`
	ActivityID         uint64 `json:"activity_id"`
	TenantID           uint64 `json:"tenant_id"`
	GoodsID            uint64 `json:"goods_id"`
	PriceCent          int64  `json:"price_cent"`
	FaceCent           int64  `json:"face_cent"`
	BonusCent          int64  `json:"bonus_cent"`
	ItemType           int8   `json:"item_type"`
	CreatedAtMs        int64  `json:"created_ms"`
	EventID            string `json:"event_id,omitempty"`
	TransportVersion   uint32 `json:"transport_version,omitempty"`
	PolicyVersion      uint32 `json:"policy_version,omitempty"`
	OrdinaryPriceCent  int64  `json:"ordinary_price_cent,omitempty"`
	DiscountDeadlineMs int64  `json:"discount_deadline_ms,omitempty"`
	AllocationID       uint64 `json:"allocation_id,omitempty"`
	PromotionVersion   uint64 `json:"promotion_version,omitempty"`
	StartAtMs          int64  `json:"start_at_ms,omitempty"`
	EndAtMs            int64  `json:"end_at_ms,omitempty"`
}

// Alias keeps the existing Store/outbox/lock algorithm authoritative.
type OrderEvent = ReservationEventV2

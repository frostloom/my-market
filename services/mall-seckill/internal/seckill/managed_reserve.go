package seckill

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

//go:embed lua/buy_managed.lua
var buyManagedLua string

var buyManagedScript = redis.NewScript(buyManagedLua)

// ReserveClockUnsafe: the Redis TIME second is below the durable floor, or it
// equals the floor while the 48h sequence key is gone. Restarting the sequence
// could reuse a voucher that is still live in SQL or known to a buyer.
const ReserveClockUnsafe ReserveCode = -7

// ReserveManaged is the policy2 hot path. The prefix and created_ms come from a
// single Redis TIME sample inside the Lua script; there is no caller prefix or
// clock override. It mints an S voucher, writes the immutable full policy2 event
// to pending, maps the voucher to the activity in the per-prefix index, and
// deducts one stock unit, all atomically.
func ReserveManaged(ctx context.Context, rdb redis.Cmdable, activityID, tenantID uint64) (Reservation, ReserveCode, error) {
	if activityID == 0 || tenantID == 0 {
		return Reservation{}, 0, errors.New("seckill: managed reserve requires non-zero activity and tenant ids")
	}
	if tenantID > maxExact || activityID > maxExact {
		return Reservation{}, 0, fmt.Errorf("seckill: id exceeds exact integer range: activity=%d tenant=%d", activityID, tenantID)
	}
	if NilCmdable(rdb) {
		return Reservation{}, 0, errors.New("seckill: managed reserve requires Redis")
	}
	keys := []string{
		StockKey(activityID), BuyerKey(activityID), MetaKey(activityID),
		PendingKey(activityID), VoucherTimeFloorKey(),
	}
	vals, err := buyManagedScript.Run(ctx, rdb, keys, tenantID, activityID).Result()
	if err != nil {
		return Reservation{}, 0, err
	}
	arr, ok := vals.([]any)
	if !ok || len(arr) < 2 || len(arr) > 3 {
		return Reservation{}, 0, fmt.Errorf("seckill: unexpected managed reserve reply %T", vals)
	}
	code64, ok := arr[0].(int64)
	if !ok {
		return Reservation{}, 0, fmt.Errorf("seckill: unexpected managed reserve code %T", arr[0])
	}
	remain64, ok := arr[1].(int64)
	if !ok {
		return Reservation{}, 0, fmt.Errorf("seckill: unexpected managed reserve remain %T", arr[1])
	}
	code := ReserveCode(code64)
	if code != ReserveOK {
		if code == ReserveCorrupt || code == ReserveClockUnsafe {
			return Reservation{Remain: int(remain64)}, code, fmt.Errorf("%w: managed reserve rejected activity %d", ErrCorruptState, activityID)
		}
		return Reservation{Remain: int(remain64)}, code, nil
	}
	if len(arr) != 3 {
		return Reservation{}, 0, fmt.Errorf("%w: successful managed reserve without an event payload", ErrCorruptState)
	}
	payload, ok := arr[2].(string)
	if !ok {
		return Reservation{}, 0, fmt.Errorf("seckill: unexpected managed reserve payload %T", arr[2])
	}
	var ev OrderEvent
	if err := json.Unmarshal([]byte(payload), &ev); err != nil {
		return Reservation{}, 0, fmt.Errorf("%w: managed event snapshot: %v", ErrCorruptState, err)
	}
	if err := validateManagedReservation(ev, activityID, tenantID); err != nil {
		return Reservation{}, 0, err
	}
	return Reservation{Voucher: ev.Voucher, Event: ev, Remain: int(remain64)}, code, nil
}

// validateManagedReservation proves the Lua snapshot is a complete policy2 S
// event for this exact request. The prefix must be the UTC rendering of the
// created instant, so no host-local or caller-supplied prefix can slip through.
func validateManagedReservation(ev OrderEvent, activityID, tenantID uint64) error {
	if !ValidManagedVoucher(ev.Voucher) {
		return fmt.Errorf("%w: managed event voucher shape", ErrCorruptState)
	}
	second := ev.CreatedAtMs / 1000
	if want := "S" + time.Unix(second, 0).UTC().Format("20060102150405"); ev.Voucher[:15] != want {
		return fmt.Errorf("%w: managed voucher prefix is not the UTC created second", ErrCorruptState)
	}
	if ev.ActivityID != activityID || ev.TenantID != tenantID || ev.GoodsID == 0 ||
		ev.EventID != "seckill.reservation:"+ev.Voucher ||
		ev.TransportVersion != TransportRocketMQ || ev.PolicyVersion != PolicyPromotionDeadline ||
		ev.AllocationID == 0 || ev.PromotionVersion == 0 ||
		ev.StartAtMs <= 0 || ev.EndAtMs <= ev.StartAtMs || ev.DiscountDeadlineMs != ev.EndAtMs ||
		ev.CreatedAtMs < ev.StartAtMs || ev.CreatedAtMs >= ev.EndAtMs ||
		ev.OrdinaryPriceCent < 1 || ev.PriceCent < 1 || ev.PriceCent > ev.OrdinaryPriceCent {
		return fmt.Errorf("%w: managed event snapshot does not match the request", ErrCorruptState)
	}
	if err := ev.ValidateVersions(); err != nil {
		return fmt.Errorf("%w: managed event snapshot: %v", ErrCorruptState, err)
	}
	return nil
}

// ManagedVoucherActivity reads the per-prefix index for one S voucher. It is a
// single exact HGET (no SCAN); a missing key reports found=false and a
// wrong-typed key is corrupt.
func ManagedVoucherActivity(ctx context.Context, rdb redis.Cmdable, voucher string) (uint64, bool, error) {
	if !ValidManagedVoucher(voucher) {
		return 0, false, errors.New("seckill: managed voucher shape required")
	}
	if NilCmdable(rdb) {
		return 0, false, errors.New("seckill: managed index requires Redis")
	}
	key := VoucherIndexKey(voucher[:15])
	typ, err := rdb.Type(ctx, key).Result()
	if err != nil {
		return 0, false, err
	}
	if typ == "none" {
		return 0, false, nil
	}
	if typ != "hash" {
		return 0, false, fmt.Errorf("%w: voucher index key type %s", ErrCorruptState, typ)
	}
	raw, err := rdb.HGet(ctx, key, voucher).Result()
	if errors.Is(err, redis.Nil) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	activity, err := parseExactID(raw)
	if err != nil || activity == 0 {
		return 0, false, fmt.Errorf("%w: voucher index value", ErrCorruptState)
	}
	return activity, true, nil
}

func parseExactID(raw string) (uint64, error) {
	var id uint64
	if _, err := fmt.Sscanf(raw, "%d", &id); err != nil {
		return 0, err
	}
	if fmt.Sprintf("%d", id) != raw || id > maxExact {
		return 0, errors.New("non-canonical id")
	}
	return id, nil
}

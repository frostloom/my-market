package seckill

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// Managed (policy2) promotion lifecycle primitives. Every script validates all
// inputs and existing state before its first write, and never deletes keys,
// rebuilds stock or restores returned budget.
var (
	// ErrPromotionVersion rejects a managed snapshot owned by a different or
	// already stopped promotion version. A delayed command can never reopen it.
	ErrPromotionVersion = errors.New("seckill: promotion version is foreign or stopped")
	// ErrPromotionInvalid rejects malformed managed arguments before any write.
	ErrPromotionInvalid = errors.New("seckill: invalid managed promotion arguments")
)

const (
	PromotionPrepareEventType = "promotion.prepare"
	PromotionTopic            = "mall_seckill_orders_v2"
)

//go:embed lua/prepare.lua
var prepareLua string

//go:embed lua/activate.lua
var activateLua string

//go:embed lua/stopgate.lua
var stopgateLua string

var (
	prepareScript  = redis.NewScript(prepareLua)
	activateScript = redis.NewScript(activateLua)
	stopgateScript = redis.NewScript(stopgateLua)
)

// ManagedPrepare is the frozen prepare snapshot applied to Redis. All fields are
// copied from the durable SQL intent; nothing is re-read from goods.
type ManagedPrepare struct {
	ActivityID, GoodsID uint64
	PriceCent           int64
	FaceCent, BonusCent int64
	ItemType            int8
	StartAtMs, EndAtMs  int64
	AllocationID        uint64
	AllocationSource    string
	Total               uint64
	PromotionVersion    uint64
	OrdinaryPriceCent   int64
	EffectiveDeadlineMs int64
}

func validateManaged(p ManagedPrepare) error {
	if p.ActivityID == 0 || p.ActivityID > maxExact || p.GoodsID == 0 || p.GoodsID > maxExact || p.AllocationID == 0 || p.AllocationID > maxExact {
		return fmt.Errorf("%w: identity", ErrPromotionInvalid)
	}
	if p.PriceCent < 1 || p.PriceCent > 99999999999999 || p.FaceCent < 0 || p.FaceCent > 99999999999999 || p.BonusCent < 0 || p.BonusCent > 99999999999999 {
		return fmt.Errorf("%w: cents", ErrPromotionInvalid)
	}
	if p.OrdinaryPriceCent < 1 || p.OrdinaryPriceCent > 99999999999999 || p.PriceCent > p.OrdinaryPriceCent {
		return fmt.Errorf("%w: ordinary price", ErrPromotionInvalid)
	}
	if p.ItemType != 1 && p.ItemType != 2 {
		return fmt.Errorf("%w: item type", ErrPromotionInvalid)
	}
	if p.ItemType == 2 && (p.FaceCent > 99999999999999-p.BonusCent || (p.FaceCent == 0 && p.BonusCent == 0)) {
		return fmt.Errorf("%w: credit total", ErrPromotionInvalid)
	}
	if p.StartAtMs < 0 || p.StartAtMs > maxTimestampMs || p.EndAtMs < 0 || p.EndAtMs > maxTimestampMs || p.EndAtMs <= p.StartAtMs {
		return fmt.Errorf("%w: window", ErrPromotionInvalid)
	}
	if p.EffectiveDeadlineMs != p.EndAtMs {
		return fmt.Errorf("%w: effective deadline", ErrPromotionInvalid)
	}
	if p.Total < 1 || p.Total > 1000000 || p.PromotionVersion < 1 || p.PromotionVersion > maxExact {
		return fmt.Errorf("%w: total/version", ErrPromotionInvalid)
	}
	if p.AllocationSource != "finite_goods" && p.AllocationSource != "unlimited" {
		return fmt.Errorf("%w: allocation source", ErrPromotionInvalid)
	}
	return nil
}

// PrepareManaged creates the managed snapshot with status=preparing (not
// purchasable). An existing same-version snapshot is refreshed only when it has
// no buyer/pending state, and never resets stock. Returns created=false on an
// idempotent retry of the same promotion version.
func PrepareManaged(ctx context.Context, rdb redis.Cmdable, p ManagedPrepare) (created bool, err error) {
	if NilCmdable(rdb) {
		return false, errors.New("seckill: managed prepare requires Redis")
	}
	if err := validateManaged(p); err != nil {
		return false, err
	}
	var incarnation [16]byte
	if err := randomHex(incarnation[:]); err != nil {
		return false, err
	}
	keys := []string{StockKey(p.ActivityID), BuyerKey(p.ActivityID), MetaKey(p.ActivityID), PendingKey(p.ActivityID), ClosedKey(p.ActivityID)}
	code, err := prepareScript.Run(ctx, rdb, keys,
		strconv.FormatUint(p.ActivityID, 10), strconv.FormatUint(p.GoodsID, 10),
		strconv.FormatInt(p.PriceCent, 10), strconv.FormatInt(p.FaceCent, 10), strconv.FormatInt(p.BonusCent, 10),
		strconv.FormatInt(int64(p.ItemType), 10), strconv.FormatInt(p.StartAtMs, 10), strconv.FormatInt(p.EndAtMs, 10),
		strconv.FormatUint(p.AllocationID, 10), p.AllocationSource, strconv.FormatUint(p.Total, 10),
		strconv.FormatUint(p.PromotionVersion, 10), strconv.FormatInt(p.OrdinaryPriceCent, 10),
		strconv.FormatInt(p.EffectiveDeadlineMs, 10), hexString(incarnation[:])).Int()
	if err != nil {
		return false, err
	}
	switch code {
	case 1:
		return true, nil
	case 0:
		return false, nil
	case -2:
		return false, fmt.Errorf("%w: script rejected snapshot", ErrPromotionInvalid)
	case -3:
		return false, fmt.Errorf("%w: %w", ErrPromotionVersion, ErrClosed)
	case -4:
		return false, ErrPromotionVersion
	default:
		return false, fmt.Errorf("%w: managed prepare rejected activity %d", ErrCorruptState, p.ActivityID)
	}
}

// ActivateManaged publishes a prepared snapshot with an exact promotion-version
// CAS. It must run only after the SQL activation committed; a stopped or newer
// version can never be reopened by a delayed retry.
func ActivateManaged(ctx context.Context, rdb redis.Cmdable, activityID, version uint64) (activated bool, err error) {
	if NilCmdable(rdb) {
		return false, errors.New("seckill: managed activate requires Redis")
	}
	if activityID == 0 || activityID > maxExact || version < 1 || version > maxExact {
		return false, fmt.Errorf("%w: activate identity", ErrPromotionInvalid)
	}
	code, err := activateScript.Run(ctx, rdb, []string{MetaKey(activityID)}, strconv.FormatUint(version, 10)).Int()
	if err != nil {
		return false, err
	}
	switch code {
	case 1:
		return true, nil
	case 0:
		return false, nil
	case -4:
		return false, ErrPromotionVersion
	default:
		return false, fmt.Errorf("%w: activate rejected activity %d", ErrCorruptState, activityID)
	}
}

// StopGateResult reports how the managed gate was closed.
type StopGateResult int

const (
	// StopGateClosed means this call closed the gate.
	StopGateClosed StopGateResult = 1
	// StopGateAlreadyClosed means the gate was already closed for this stop.
	StopGateAlreadyClosed StopGateResult = 0
	// StopGateAbsent means no managed snapshot exists (preparing cancel before
	// prepare). Closing is a no-op that must not fabricate keys.
	StopGateAbsent StopGateResult = 2
)

// StopManagedGate closes the managed promotion gate under an exact version CAS.
// The caller must hold the SQL activity lock so no pending-to-ticket handoff can
// interleave with the census that follows. D is fixed by the caller as
// min(end_at, serverStop) and can never move forward on retry.
func StopManagedGate(ctx context.Context, rdb redis.Cmdable, activityID, expectedVersion, nextVersion uint64, stopAtMs int64, owner string) (StopGateResult, error) {
	if NilCmdable(rdb) {
		return 0, errors.New("seckill: managed stop requires Redis")
	}
	if activityID == 0 || activityID > maxExact || expectedVersion < 1 || expectedVersion >= maxExact || nextVersion != expectedVersion+1 || stopAtMs <= 0 || stopAtMs > maxTimestampMs || len(owner) != 32 {
		return 0, fmt.Errorf("%w: stop gate arguments", ErrPromotionInvalid)
	}
	code, err := stopgateScript.Run(ctx, rdb, []string{MetaKey(activityID)},
		strconv.FormatUint(expectedVersion, 10), strconv.FormatUint(nextVersion, 10), strconv.FormatInt(stopAtMs, 10), owner).Int()
	if err != nil {
		return 0, err
	}
	switch code {
	case 1:
		return StopGateClosed, nil
	case 0:
		return StopGateAlreadyClosed, nil
	case 2:
		return StopGateAbsent, nil
	case -4:
		return 0, ErrPromotionVersion
	default:
		return 0, fmt.Errorf("%w: stop gate rejected activity %d", ErrCorruptState, activityID)
	}
}

// ManagedMeta is the parsed managed snapshot used by the stop census.
type ManagedMeta struct {
	PolicyVersion    uint32
	PromotionVersion uint64
	Status           int8
	AllocationID     uint64
	AllocationSource string
	OrdinaryPrice    int64
	EffectiveMS      int64
	StopAtMS         int64
	GoodsID          uint64
	PriceCent        int64
	FaceCent         int64
	BonusCent        int64
	ItemType         int8
	StartAtMS        int64
	EndAtMS          int64
}

// ReadManagedMeta reads the exact managed snapshot without mutating it. Missing
// keys report present=false; wrong key type or malformed fields are corrupt.
func ReadManagedMeta(ctx context.Context, rdb redis.Cmdable, activityID uint64) (ManagedMeta, bool, error) {
	var m ManagedMeta
	if NilCmdable(rdb) {
		return m, false, errors.New("seckill: managed meta requires Redis")
	}
	typ, err := rdb.Type(ctx, MetaKey(activityID)).Result()
	if err != nil {
		return m, false, err
	}
	if typ == "none" {
		return m, false, nil
	}
	if typ != "hash" {
		return m, false, fmt.Errorf("%w: meta key type %s", ErrCorruptState, typ)
	}
	raw, err := rdb.HGetAll(ctx, MetaKey(activityID)).Result()
	if err != nil {
		return m, false, err
	}
	parse := func(key string, lo, hi int64) (int64, error) {
		v, ok := raw[key]
		if !ok {
			return 0, fmt.Errorf("%w: missing meta %s", ErrCorruptState, key)
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < lo || n > hi {
			return 0, fmt.Errorf("%w: malformed meta %s", ErrCorruptState, key)
		}
		return n, nil
	}
	policy, err := parse("policy_version", 0, 255)
	if err != nil {
		return m, false, err
	}
	m.PolicyVersion = uint32(policy)
	if m.PolicyVersion != 2 {
		return m, false, fmt.Errorf("%w: legacy meta on managed census", ErrCorruptState)
	}
	version, err := parse("promotion_version", 1, maxExact)
	if err != nil {
		return m, false, err
	}
	m.PromotionVersion = uint64(version)
	status, err := parse("status", 0, 255)
	if err != nil {
		return m, false, err
	}
	m.Status = int8(status)
	if m.Status < 1 || m.Status > 3 {
		return m, false, fmt.Errorf("%w: unknown managed status %d", ErrCorruptState, m.Status)
	}
	allocation, err := parse("allocation_id", 1, maxExact)
	if err != nil {
		return m, false, err
	}
	m.AllocationID = uint64(allocation)
	goods, err := parse("goods_id", 1, maxExact)
	if err != nil {
		return m, false, err
	}
	m.GoodsID = uint64(goods)
	if m.PriceCent, err = parse("price_cent", 1, 99999999999999); err != nil {
		return m, false, err
	}
	if m.FaceCent, err = parse("face_cent", 0, 99999999999999); err != nil {
		return m, false, err
	}
	if m.BonusCent, err = parse("bonus_cent", 0, 99999999999999); err != nil {
		return m, false, err
	}
	item, err := parse("item_type", 1, 2)
	if err != nil {
		return m, false, err
	}
	m.ItemType = int8(item)
	if m.ItemType == 2 && (m.FaceCent > 99999999999999-m.BonusCent || (m.FaceCent == 0 && m.BonusCent == 0)) {
		return m, false, fmt.Errorf("%w: credit total", ErrCorruptState)
	}
	if m.StartAtMS, err = parse("start_at_ms", 1, maxTimestampMs); err != nil {
		return m, false, err
	}
	if m.EndAtMS, err = parse("end_at_ms", 1, maxTimestampMs); err != nil {
		return m, false, err
	}
	if m.EndAtMS <= m.StartAtMS {
		return m, false, fmt.Errorf("%w: window", ErrCorruptState)
	}
	if m.OrdinaryPrice, err = parse("ordinary_price_cent", 1, 99999999999999); err != nil {
		return m, false, err
	}
	if m.EffectiveMS, err = parse("effective_deadline_ms", 1, maxTimestampMs); err != nil {
		return m, false, err
	}
	source, ok := raw["allocation_source"]
	if !ok || (source != "finite_goods" && source != "unlimited") {
		return m, false, fmt.Errorf("%w: allocation source", ErrCorruptState)
	}
	m.AllocationSource = source
	if stopRaw, ok := raw["stop_at_ms"]; ok {
		n, err := strconv.ParseInt(stopRaw, 10, 64)
		if err != nil || n < 1 || n > maxTimestampMs {
			return m, false, fmt.Errorf("%w: stop_at_ms", ErrCorruptState)
		}
		m.StopAtMS = n
	}
	if m.PriceCent > m.OrdinaryPrice {
		return m, false, fmt.Errorf("%w: price above ordinary", ErrCorruptState)
	}
	return m, true, nil
}

// NilCmdable also rejects typed-nil Redis boundaries without pinging.
func NilCmdable(v redis.Cmdable) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return rv.IsNil()
	}
	return false
}

func randomHex(b []byte) error {
	_, err := rand.Read(b)
	return err
}

func hexString(b []byte) string { return hex.EncodeToString(b) }

// deadline returns min(end, stop) for a managed snapshot.
func (m ManagedMeta) Deadline() time.Time {
	ms := m.EndAtMS
	if m.StopAtMS > 0 && m.StopAtMS < ms {
		ms = m.StopAtMS
	}
	return time.UnixMilli(ms)
}

package seckill

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/frostloom/my-market/pkg/quota"
	"github.com/redis/go-redis/v9"
)

// ReserveCode is the Lua-visible outcome of a reservation attempt. The numeric
// values are the Lua return codes and are consumed by the API error mapping.
type ReserveCode int

const (
	ReserveOK        ReserveCode = 1
	ReserveSoldOut   ReserveCode = -1
	ReserveDuplicate ReserveCode = -2
	ReserveNotReady  ReserveCode = -3
	ReserveNotOpen   ReserveCode = -4
	// ReserveExhausted: the prefix-scoped voucher sequence is used up, or the
	// next voucher already has a pending event. Fails before stock mutation.
	ReserveExhausted ReserveCode = -5
	// ReserveCorrupt: Redis holds a wrong-typed key or a malformed snapshot.
	// Nothing was mutated; the caller must surface it as an operational error.
	ReserveCorrupt ReserveCode = -6
)

var (
	// ErrCorruptState reports Redis state that cannot be interpreted safely.
	ErrCorruptState = errors.New("seckill: corrupt redis state")
	// ErrStockGone reports an operation on an ended activity whose stock key was
	// already removed. Callers must record the difference, never rebuild the key.
	ErrStockGone = errors.New("seckill: stock key missing (activity ended)")
	// ErrNotOwner reports a Release whose tenant→voucher mark does not match.
	ErrNotOwner = errors.New("seckill: reservation is not owned by this caller")
	// ErrPendingGone reports a Release whose pending event no longer exists. The
	// reservation was already settled, so the caller must not compensate again.
	ErrPendingGone = errors.New("seckill: pending reservation already settled")
	// ErrClosed reports a warmup for an activity whose Redis state was dropped.
	// The closed marker is permanent, so the activity can never be re-warmed.
	ErrClosed = errors.New("seckill: activity is closed")
	// ErrClosing reports a warmup that found the activity closing or already
	// ended. It is not an error to retry blindly: the caller must not reopen it.
	ErrClosing = errors.New("seckill: activity is closing")
)

const maxTimestampMs int64 = 253402300799999

// Meta is the warmup input snapshot written to MetaKey and read back by buy.lua.
// It is deliberately not a row type: it carries only the fields the hot path needs.
type Meta struct {
	ActivityID, GoodsID            uint64
	PriceCent, FaceCent, BonusCent int64
	ItemType                       int8
	StartAtMs, EndAtMs             int64
	Status                         int8
}

// Reservation is one successful atomic deduction plus its event snapshot.
type Reservation struct {
	Voucher string
	Event   OrderEvent
	Remain  int
}

//go:embed lua/buy.lua
var buyLua string

//go:embed lua/release.lua
var releaseLua string

//go:embed lua/restock.lua
var restockLua string

//go:embed lua/warmup.lua
var warmupLua string

//go:embed lua/closing.lua
var closingLua string

//go:embed lua/opening.lua
var openingLua string

//go:embed lua/drop.lua
var dropLua string

//go:embed lua/compensate.lua
var compensateLua string

var (
	buyScript        = redis.NewScript(buyLua)
	releaseScript    = redis.NewScript(releaseLua)
	restockScript    = redis.NewScript(restockLua)
	warmupScript     = redis.NewScript(warmupLua)
	closingScript    = redis.NewScript(closingLua)
	openingScript    = redis.NewScript(openingLua)
	dropScript       = redis.NewScript(dropLua)
	compensateScript = redis.NewScript(compensateLua)
)

// Warmup creates the activity snapshot and stock, or refreshes an idle snapshot.
// created reports whether stock was seeded; false means the activity was already
// warm and the snapshot was either refreshed (no reservations) or left untouched.
func Warmup(ctx context.Context, rdb redis.Cmdable, m Meta, remain int) (created bool, err error) {
	if m.ActivityID == 0 {
		return false, errors.New("seckill: warmup requires an activity id")
	}
	if m.ItemType != 1 && m.ItemType != 2 {
		return false, fmt.Errorf("%w: unsupported seckill item type", ErrCorruptState)
	}
	if m.PriceCent < 1 {
		return false, fmt.Errorf("%w: seckill price must be at least one cent", ErrCorruptState)
	}
	// Match the consumer/authority total ceiling before even invoking Redis.
	// Validate components first so subtraction never overflows signed arithmetic.
	if m.ItemType == 2 && (m.FaceCent < 0 || m.FaceCent > quota.MaxCashLua || m.BonusCent < 0 || m.BonusCent > quota.MaxCashLua || m.FaceCent > quota.MaxCashLua-m.BonusCent || (m.FaceCent == 0 && m.BonusCent == 0)) {
		return false, fmt.Errorf("%w: seckill credit total must be positive and within cash ceiling", ErrCorruptState)
	}
	if m.StartAtMs < 0 || m.StartAtMs > maxTimestampMs || m.EndAtMs < 0 || m.EndAtMs > maxTimestampMs || m.EndAtMs <= m.StartAtMs {
		return false, fmt.Errorf("%w: seckill window exceeds timestamp range", ErrCorruptState)
	}
	if remain < 0 {
		return false, fmt.Errorf("seckill: warmup remain %d is negative", remain)
	}
	var incarnation [16]byte
	if _, err := rand.Read(incarnation[:]); err != nil {
		return false, err
	}
	keys := []string{StockKey(m.ActivityID), BuyerKey(m.ActivityID), MetaKey(m.ActivityID), PendingKey(m.ActivityID), ClosedKey(m.ActivityID)}
	vals, err := warmupScript.Run(ctx, rdb, keys, remain, m.Status, m.StartAtMs, m.EndAtMs,
		m.GoodsID, m.PriceCent, m.FaceCent, m.BonusCent, m.ItemType, hex.EncodeToString(incarnation[:])).Result()
	if err != nil {
		return false, err
	}
	code, err := intResult(vals, "warmup")
	if err != nil {
		return false, err
	}
	switch code {
	case 1:
		return true, nil
	case 0:
		return false, nil
	case -1:
		return false, fmt.Errorf("%w: reservations exist without a stock key for activity %d", ErrCorruptState, m.ActivityID)
	case -3:
		return false, fmt.Errorf("%w: activity %d", ErrClosed, m.ActivityID)
	case -4:
		return false, fmt.Errorf("%w: activity %d", ErrClosing, m.ActivityID)
	default:
		return false, fmt.Errorf("%w: warmup rejected snapshot for activity %d", ErrCorruptState, m.ActivityID)
	}
}

// Reserve performs the whole hot path atomically: window/status gate, duplicate
// check, voucher minting and stock deduction, returning the event snapshot.
func Reserve(ctx context.Context, rdb redis.Cmdable, activityID, tenantID uint64, voucherPrefix string, now time.Time) (Reservation, ReserveCode, error) {
	// Argument validation is duplicated in Go so an invalid call never reaches
	// Redis and never depends on Lua's number coercion.
	if activityID == 0 || tenantID == 0 {
		return Reservation{}, 0, errors.New("seckill: reserve requires non-zero activity and tenant ids")
	}
	if tenantID > maxExact || activityID > maxExact {
		return Reservation{}, 0, fmt.Errorf("seckill: id exceeds exact integer range: activity=%d tenant=%d", activityID, tenantID)
	}
	if len(voucherPrefix) != voucherPrefixLen || voucherPrefix[0] != 'M' {
		return Reservation{}, 0, fmt.Errorf("seckill: invalid voucher prefix %q", voucherPrefix)
	}
	if now.IsZero() || now.UnixMilli() <= 0 || now.UnixMilli() > maxTimestampMs {
		return Reservation{}, 0, fmt.Errorf("%w: reserve timestamp outside MySQL DATETIME range", ErrCorruptState)
	}

	keys := []string{
		StockKey(activityID), BuyerKey(activityID), MetaKey(activityID),
		PendingKey(activityID), VoucherSeqKey(voucherPrefix),
	}
	vals, err := buyScript.Run(ctx, rdb, keys, tenantID, now.UnixMilli(), activityID, voucherPrefix).Result()
	if err != nil {
		return Reservation{}, 0, err
	}
	arr, ok := vals.([]any)
	if !ok || len(arr) < 2 || len(arr) > 3 {
		return Reservation{}, 0, fmt.Errorf("seckill: unexpected reserve reply %T", vals)
	}
	code64, ok := arr[0].(int64)
	if !ok {
		return Reservation{}, 0, fmt.Errorf("seckill: unexpected reserve code %T", arr[0])
	}
	remain64, ok := arr[1].(int64)
	if !ok {
		return Reservation{}, 0, fmt.Errorf("seckill: unexpected reserve remain %T", arr[1])
	}
	code := ReserveCode(code64)
	if code != ReserveOK {
		if code == ReserveCorrupt {
			return Reservation{Remain: int(remain64)}, code, fmt.Errorf("%w: reserve rejected activity %d", ErrCorruptState, activityID)
		}
		return Reservation{Remain: int(remain64)}, code, nil
	}
	if len(arr) != 3 {
		return Reservation{}, 0, fmt.Errorf("%w: successful reserve without an event payload", ErrCorruptState)
	}
	payload, ok := arr[2].(string)
	if !ok {
		return Reservation{}, 0, fmt.Errorf("seckill: unexpected reserve payload %T", arr[2])
	}
	var ev OrderEvent
	if err := json.Unmarshal([]byte(payload), &ev); err != nil {
		return Reservation{}, 0, fmt.Errorf("%w: event snapshot: %v", ErrCorruptState, err)
	}
	// The snapshot is the caller's only event source, so a mismatch between it
	// and the request means the state cannot be trusted.
	if ev.Voucher == "" || len(ev.Voucher) != voucherPrefixLen+voucherSeqDigits ||
		ev.Voucher[:voucherPrefixLen] != voucherPrefix ||
		ev.ActivityID != activityID || ev.TenantID != tenantID {
		return Reservation{}, 0, fmt.Errorf("%w: event snapshot does not match the request", ErrCorruptState)
	}
	return Reservation{Voucher: ev.Voucher, Event: ev, Remain: int(remain64)}, code, nil
}

// Release undoes a reservation whose publish definitely failed. It only accepts
// the exact tenant→voucher owner and an existing pending event, so a stale
// producer can never release another buyer's or an already-persisted voucher.
// Each refusal is a distinct checked error: ErrNotOwner, ErrPendingGone (already
// settled) and ErrStockGone (activity ended, never rebuilt). Only code 1 released.
func Release(ctx context.Context, rdb redis.Cmdable, activityID, tenantID uint64, voucher string) (released bool, err error) {
	if activityID == 0 || tenantID == 0 || voucher == "" {
		return false, errors.New("seckill: release requires activity, tenant and voucher")
	}
	keys := []string{StockKey(activityID), BuyerKey(activityID), PendingKey(activityID)}
	vals, err := releaseScript.Run(ctx, rdb, keys, tenantID, voucher).Result()
	if err != nil {
		return false, err
	}
	code, err := intResult(vals, "release")
	if err != nil {
		return false, err
	}
	switch code {
	case 1:
		return true, nil
	case 0:
		return false, ErrNotOwner
	case -1:
		return false, ErrStockGone
	case -2:
		return false, ErrPendingGone
	default:
		// -3 and anything unexpected: the stock value could not be validated, so
		// nothing was written; the caller must not retry blindly.
		return false, fmt.Errorf("%w: release rejected activity %d", ErrCorruptState, activityID)
	}
}

// Restock returns one timed-out unit. It is idempotent per voucher and keeps the
// buyer mark, because one-purchase-per-person lasts for the activity lifetime.
// A missing stock key reports ErrStockGone and is never rebuilt.
func Restock(ctx context.Context, rdb redis.Cmdable, activityID uint64, voucher string) (applied bool, err error) {
	if activityID == 0 || voucher == "" {
		return false, errors.New("seckill: restock requires activity and voucher")
	}
	keys := []string{StockKey(activityID), RestockKey(activityID)}
	vals, err := restockScript.Run(ctx, rdb, keys, voucher).Result()
	if err != nil {
		return false, err
	}
	code, err := intResult(vals, "restock")
	if err != nil {
		return false, err
	}
	switch code {
	case 1:
		return true, nil
	case 0:
		return false, nil
	case -1:
		return false, ErrStockGone
	default:
		// -2 and anything unexpected: unreadable stock, so the idempotency anchor
		// was left untouched and the unit is still recoverable after repair.
		return false, fmt.Errorf("%w: restock rejected activity %d", ErrCorruptState, activityID)
	}
}

// Compensate applies an operator-authorized compensation for a reservation that
// can never be persisted (a deterministic BuyerConflict). Unlike Restock it
// requires the exact original pending snapshot and a buyer mark that still
// points at this voucher; unlike Release it does not remove the buyer mark, so
// lifetime uniqueness is preserved. The restocked Set is the stable voucher
// marker: replay after a crash between Redis apply and SQL MarkDone returns
// applied=false instead of incrementing twice.
func Compensate(ctx context.Context, rdb redis.Cmdable, activityID, tenantID uint64, voucher string, payload []byte) (applied bool, err error) {
	if activityID == 0 || tenantID == 0 || voucher == "" || len(payload) == 0 {
		return false, errors.New("seckill: compensate requires activity, tenant, voucher and payload")
	}
	keys := []string{StockKey(activityID), BuyerKey(activityID), PendingKey(activityID), RestockKey(activityID)}
	indexKey := ""
	if ValidManagedVoucher(voucher) {
		indexKey = VoucherIndexKey(voucher[:15])
	}
	keys = append(keys, indexKey)
	vals, err := compensateScript.Run(ctx, rdb, keys, tenantID, voucher, string(payload), strconv.FormatUint(activityID, 10)).Result()
	if err != nil {
		return false, err
	}
	code, err := intResult(vals, "compensate")
	if err != nil {
		return false, err
	}
	switch code {
	case 1:
		return true, nil
	case 0:
		return false, nil
	case -1:
		return false, ErrStockGone
	case -3:
		return false, ErrPendingGone
	case -4:
		return false, ErrNotOwner
	default:
		// -2 and anything unexpected: unreadable key/stock, nothing written.
		return false, fmt.Errorf("%w: compensate rejected activity %d", ErrCorruptState, activityID)
	}
}

// MarkClosing atomically closes the reservation gate before End inspects state.
func MarkClosing(ctx context.Context, rdb redis.Cmdable, activityID uint64) error {
	return transition(ctx, rdb, closingScript, activityID, "closing")
}

// MarkOpen reopens a gate closed by an aborted End.
func MarkOpen(ctx context.Context, rdb redis.Cmdable, activityID uint64) error {
	return transition(ctx, rdb, openingScript, activityID, "opening")
}

func transition(ctx context.Context, rdb redis.Cmdable, script *redis.Script, activityID uint64, name string) error {
	if activityID == 0 {
		return fmt.Errorf("seckill: %s requires an activity id", name)
	}
	vals, err := script.Run(ctx, rdb, []string{MetaKey(activityID)}, activityID).Result()
	if err != nil {
		return err
	}
	code, err := intResult(vals, name)
	if err != nil {
		return err
	}
	if code == 3 && name == "opening" {
		// A permanently frozen legacy cutover snapshot is never reopened.
		return fmt.Errorf("%w: %s refused a frozen meta key for activity %d", ErrCorruptState, name, activityID)
	}
	if code < 0 {
		return fmt.Errorf("%w: %s found a malformed meta key for activity %d", ErrCorruptState, name, activityID)
	}
	return nil
}

// DropState deletes every live key of an ended activity. It refuses while pending
// recovery intents remain so no recovery state is lost.
func DropState(ctx context.Context, rdb redis.Cmdable, activityID uint64) (dropped bool, err error) {
	if activityID == 0 {
		return false, errors.New("seckill: drop requires an activity id")
	}
	keys := []string{StockKey(activityID), BuyerKey(activityID), MetaKey(activityID), PendingKey(activityID), RestockKey(activityID), ClosedKey(activityID)}
	vals, err := dropScript.Run(ctx, rdb, keys).Result()
	if err != nil {
		return false, err
	}
	code, err := intResult(vals, "drop")
	if err != nil {
		return false, err
	}
	switch code {
	case 1:
		return true, nil
	case 0:
		return false, nil
	default:
		return false, fmt.Errorf("%w: drop found a malformed key for activity %d", ErrCorruptState, activityID)
	}
}

// maxExact is 2^53-1: the largest integer a Lua number represents exactly.
const maxExact = 1<<53 - 1

// voucherPrefixLen is the "M"+14 timestamp digits prefix; the Lua sequence adds 6.
const (
	voucherPrefixLen = 15
	voucherSeqDigits = 6
)

// intResult converts a single integer Lua reply, rejecting anything else so a
// script/type mismatch surfaces as an error instead of a zero code.
func intResult(vals any, name string) (int64, error) {
	n, ok := vals.(int64)
	if !ok {
		return 0, fmt.Errorf("seckill: unexpected %s reply %T", name, vals)
	}
	return n, nil
}

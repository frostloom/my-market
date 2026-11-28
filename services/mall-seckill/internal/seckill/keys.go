package seckill

import "strconv"

// Redis key layout for one activity. Every key is derived from the activity id
// so tests, reconcile and seckillctl can address the same state without config.
const (
	stockPrefix   = "seckill:stock:"
	buyerPrefix   = "seckill:buyer:"
	metaPrefix    = "seckill:meta:"
	pendingPrefix = "seckill:pending:"
	restockPrefix = "seckill:restocked:"
	closedPrefix  = "seckill:closed:"
	seqPrefix     = "seckill:voucher_seq:"
)

// StockKey is the remaining-inventory string key.
func StockKey(activityID uint64) string { return stockPrefix + strconv.FormatUint(activityID, 10) }

// BuyerKey is the Hash tenant→voucher duplicate-purchase mark.
func BuyerKey(activityID uint64) string { return buyerPrefix + strconv.FormatUint(activityID, 10) }

// MetaKey is the Hash holding the immutable warmup snapshot read by buy.lua.
func MetaKey(activityID uint64) string { return metaPrefix + strconv.FormatUint(activityID, 10) }

// PendingKey is the Hash voucher→event-JSON of reservations not yet persisted.
func PendingKey(activityID uint64) string { return pendingPrefix + strconv.FormatUint(activityID, 10) }

// PendingTriesKey counts background sends separately from immutable pending JSON.
func PendingTriesKey(activityID uint64) string {
	return "seckill:pending_tries:" + strconv.FormatUint(activityID, 10)
}

// RestockKey is the Set of vouchers already restocked (exactly-once anchor).
func RestockKey(activityID uint64) string { return restockPrefix + strconv.FormatUint(activityID, 10) }

// ClosedKey is the permanent marker written when an activity's Redis state is
// dropped. It is what stops a warmup that resumes after End from recreating the
// snapshot (Warmup refuses, Reserve sees no meta). It has no TTL by design.
func ClosedKey(activityID uint64) string { return closedPrefix + strconv.FormatUint(activityID, 10) }

// VoucherSeqKey is the voucher sequence counter scoped to one 15-char prefix
// (M + 14 timestamp digits). Prefix scoping is what makes the 6-digit suffix
// collision-free for a whole second without any modulo wrap.
//
// Residual (M3): these keys carry no TTL and drop.lua does not delete them, so
// at most one key per second accumulates on the shared Redis forever. Deleting
// them earlier would have to be proven safe against in-flight vouchers for the
// same second, which is a separate design; operators see them in the keyspace.
func VoucherSeqKey(prefix string) string { return seqPrefix + prefix }

package seckill_test

import (
	"context"
	"errors"
	"math"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/frostloom/my-market/pkg/quota"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/redis/go-redis/v9"
)

// testPrefix is the 21-char voucher prefix shape produced by the API: M + 14 timestamp digits.
const testPrefix = "M20261128123456"

func newRedis(t *testing.T) (*redis.Client, func()) {
	t.Helper()
	_, rdb, cleanup := storetest.New(t)
	return rdb, cleanup
}

func metaFields(now time.Time) map[string]string {
	return map[string]string{
		"status":      "2",
		"start_at_ms": strconv.FormatInt(now.Add(-time.Minute).UnixMilli(), 10),
		"end_at_ms":   strconv.FormatInt(now.Add(time.Hour).UnixMilli(), 10),
		"goods_id":    "9113",
		"price_cent":  "6900",
		"face_cent":   "0",
		"bonus_cent":  "0",
		"item_type":   "1",
	}
}

// putMeta writes a meta hash; an empty override value deletes that field.
func putMeta(t *testing.T, rdb *redis.Client, id uint64, overrides map[string]string) {
	t.Helper()
	fields := metaFields(time.Now())
	for k, v := range overrides {
		if v == "" {
			delete(fields, k)
		} else {
			fields[k] = v
		}
	}
	args := make([]any, 0, len(fields)*2)
	for k, v := range fields {
		args = append(args, k, v)
	}
	if err := rdb.HSet(context.Background(), seckill.MetaKey(id), args...).Err(); err != nil {
		t.Fatal(err)
	}
}

func warmRedis(t *testing.T, rdb *redis.Client, id uint64, stock int) {
	t.Helper()
	putMeta(t, rdb, id, nil)
	if err := rdb.Set(context.Background(), seckill.StockKey(id), stock, 0).Err(); err != nil {
		t.Fatal(err)
	}
}

func stockOf(t *testing.T, rdb *redis.Client, id uint64) int {
	t.Helper()
	v, err := rdb.Get(context.Background(), seckill.StockKey(id)).Int()
	if err != nil {
		t.Fatalf("stock of %d: %v", id, err)
	}
	return v
}

func hashLen(t *testing.T, rdb *redis.Client, key string) int64 {
	t.Helper()
	n, err := rdb.HLen(context.Background(), key).Result()
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func mustReserve(t *testing.T, rdb *redis.Client, id, tenant uint64, now time.Time) seckill.Reservation {
	t.Helper()
	res, code, err := seckill.Reserve(context.Background(), rdb, id, tenant, testPrefix, now)
	if err != nil || code != seckill.ReserveOK {
		t.Fatalf("reserve: code=%d err=%v", code, err)
	}
	return res
}

// These codec regressions need only their own Redis, not a live SQL fixture.
func TestReserveExactNumericJSONRoundTrip(t *testing.T) {
	for _, id := range []uint64{100000000000001, 1<<53 - 1} {
		t.Run(strconv.FormatUint(id, 10), func(t *testing.T) {
			mr := miniredis.RunT(t)
			rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
			t.Cleanup(func() { _ = rdb.Close() })
			ctx := context.Background()
			const maxTimestamp int64 = 253402300799999
			now := time.UnixMilli(maxTimestamp - 1)
			m := seckill.Meta{ActivityID: id, GoodsID: id, PriceCent: quota.MaxCashLua, FaceCent: quota.MaxCashLua - 1, BonusCent: 1, ItemType: 2, Status: 2, StartAtMs: maxTimestamp - 2, EndAtMs: maxTimestamp}
			if created, err := seckill.Warmup(ctx, rdb, m, 2); !created || err != nil {
				t.Fatalf("created=%v err=%v", created, err)
			}
			if got := rdb.HGet(ctx, seckill.MetaKey(id), "goods_id").Val(); got != strconv.FormatUint(id, 10) {
				t.Fatalf("warmup lost exact goods ID: %q", got)
			}
			res, code, err := seckill.Reserve(ctx, rdb, id, id, "M99991231235959", now)
			if err != nil || code != seckill.ReserveOK || res.Event.ActivityID != id || res.Event.TenantID != id || res.Event.GoodsID != id || res.Event.CreatedAtMs != now.UnixMilli() || res.Event.PriceCent != m.PriceCent || res.Event.FaceCent != m.FaceCent || res.Event.BonusCent != m.BonusCent || stockOf(t, rdb, id) != 1 {
				t.Fatalf("code=%d err=%v reservation=%+v", code, err, res)
			}
			raw, err := rdb.HGet(ctx, seckill.PendingKey(id), res.Voucher).Result()
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := store.DecodeOrderEvent([]byte(raw))
			if err != nil || decoded != res.Event {
				t.Fatalf("consumer cannot decode exact snapshot: %s err=%v", raw, err)
			}
			if got := rdb.HGet(ctx, seckill.BuyerKey(id), strconv.FormatUint(id, 10)).Val(); got != res.Voucher {
				t.Fatal("exact buyer ownership was lost", got)
			}
		})
	}
}

func TestDeliveryTimestampAndZeroCreditRejectBeforeMutation(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	ctx := context.Background()
	buyScript, err := os.ReadFile("lua/buy.lua")
	if err != nil {
		t.Fatal(err)
	}
	warmScript, err := os.ReadFile("lua/warmup.lua")
	if err != nil {
		t.Fatal(err)
	}
	const maxTimestamp int64 = 253402300799999
	for i, tc := range []struct {
		name            string
		now, start, end int64
		item            int8
	}{
		{"zero_credit", 1000, 1, 2000, 2},
		{"zero_now", 0, 0, 1000, 1},
		{"negative_now", -1, 0, 1000, 1},
		{"overflow_now", maxTimestamp + 1, maxTimestamp - 1, maxTimestamp + 2, 1},
		{"overflow_window", maxTimestamp - 1, maxTimestamp - 2, maxTimestamp + 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uint64(9500 + i)
			prefix := testPrefix
			keys := []string{seckill.StockKey(id), seckill.BuyerKey(id), seckill.MetaKey(id), seckill.PendingKey(id), seckill.VoucherSeqKey(prefix), seckill.ClosedKey(id)}
			m := seckill.Meta{ActivityID: id, GoodsID: 9113, PriceCent: 1, ItemType: tc.item, Status: 2, StartAtMs: tc.start, EndAtMs: tc.end}
			// Zero now is a buy argument, not an invalid activity window.
			if tc.name == "zero_credit" || tc.name == "overflow_now" || tc.name == "overflow_window" {
				before := creditRedisSnapshot(t, rdb, keys)
				if created, err := seckill.Warmup(ctx, rdb, m, 3); created || err == nil {
					t.Errorf("invalid warmup created=%v err=%v", created, err)
				}
				if !reflect.DeepEqual(before, creditRedisSnapshot(t, rdb, keys)) {
					t.Fatal("Go invalid warmup changed Redis")
				}
				if code, err := rdb.Eval(ctx, string(warmScript), []string{keys[0], keys[1], keys[2], keys[3], keys[5]}, 3, 2, m.StartAtMs, m.EndAtMs, m.GoodsID, 1, 0, 0, m.ItemType).Int(); err != nil || code != -2 {
					t.Errorf("invalid Lua warmup code=%d err=%v", code, err)
				}
				if !reflect.DeepEqual(before, creditRedisSnapshot(t, rdb, keys)) {
					t.Fatal("Lua invalid warmup changed Redis")
				}
			}
			putMeta(t, rdb, id, map[string]string{"item_type": strconv.Itoa(int(tc.item)), "price_cent": "1", "start_at_ms": strconv.FormatInt(tc.start, 10), "end_at_ms": strconv.FormatInt(tc.end, 10)})
			rdb.Set(ctx, keys[0], 3, 0)
			rdb.Set(ctx, keys[4], 7, 0)
			rdb.HSet(ctx, keys[1], "other", "owned-voucher")
			rdb.HSet(ctx, keys[3], "other-voucher", "owned-snapshot")
			before := creditRedisSnapshot(t, rdb, keys)
			_, _, err = seckill.Reserve(ctx, rdb, id, 920798, prefix, time.UnixMilli(tc.now))
			if err == nil {
				t.Error("invalid timestamp or zero credit accepted")
			}
			if !reflect.DeepEqual(before, creditRedisSnapshot(t, rdb, keys)) {
				t.Fatal("Go reserve changed keys")
			}
			vals, err := rdb.Eval(ctx, string(buyScript), keys[:5], 920798, tc.now, id, prefix).Slice()
			if err != nil || len(vals) < 1 || vals[0] != int64(seckill.ReserveCorrupt) {
				t.Errorf("raw reserve=%v err=%v", vals, err)
			}
			if !reflect.DeepEqual(before, creditRedisSnapshot(t, rdb, keys)) {
				t.Fatal("Lua reserve changed keys")
			}
		})
	}
}

func TestReserveDeductsAndSnapshots(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	const id = 41
	warmRedis(t, rdb, id, 5)
	now := time.Now()

	res := mustReserve(t, rdb, id, 920001, now)
	if res.Remain != 4 || stockOf(t, rdb, id) != 4 {
		t.Fatalf("remain=%d stock=%d", res.Remain, stockOf(t, rdb, id))
	}
	if len(res.Voucher) != 21 || !strings.HasPrefix(res.Voucher, testPrefix) {
		t.Fatalf("voucher=%q", res.Voucher)
	}
	if res.Event.PriceCent != 6900 || res.Event.FaceCent != 0 || res.Event.BonusCent != 0 ||
		res.Event.ItemType != 1 || res.Event.GoodsID != 9113 || res.Event.ActivityID != id ||
		res.Event.TenantID != 920001 || res.Event.Voucher != res.Voucher {
		t.Fatalf("event=%+v", res.Event)
	}
	raw, err := rdb.HGet(context.Background(), seckill.PendingKey(id), res.Voucher).Result()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, `"tenant_id":920001`) || !strings.Contains(raw, `"activity_id":41`) {
		t.Fatalf("pending json=%s", raw)
	}
	if got, err := rdb.HGet(context.Background(), seckill.BuyerKey(id), "920001").Result(); err != nil || got != res.Voucher {
		t.Fatalf("buyer mark=%q err=%v", got, err)
	}
}

func TestReserveDuplicateBeforeSoldOut(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	const id = 42
	warmRedis(t, rdb, id, 1)
	now := time.Now()
	mustReserve(t, rdb, id, 920001, now)
	if err := rdb.Set(context.Background(), seckill.StockKey(id), 0, 0).Err(); err != nil {
		t.Fatal(err)
	}
	_, code, err := seckill.Reserve(context.Background(), rdb, id, 920001, testPrefix, now)
	if err != nil || code != seckill.ReserveDuplicate {
		t.Fatalf("duplicate: code=%d err=%v", code, err)
	}
	if stockOf(t, rdb, id) != 0 || hashLen(t, rdb, seckill.PendingKey(id)) != 1 {
		t.Fatal("duplicate reserve mutated state")
	}
}

func TestReserveRejectsBeforeStartAndAfterEnd(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	now := time.Now()
	cases := map[string]map[string]string{
		"before-start": {
			"start_at_ms": strconv.FormatInt(now.Add(time.Hour).UnixMilli(), 10),
			"end_at_ms":   strconv.FormatInt(now.Add(2*time.Hour).UnixMilli(), 10),
		},
		"after-end": {
			"start_at_ms": strconv.FormatInt(now.Add(-2*time.Hour).UnixMilli(), 10),
			"end_at_ms":   strconv.FormatInt(now.Add(-time.Minute).UnixMilli(), 10),
		},
		"closing": {"status": "3"},
	}
	id := uint64(43)
	for name, overrides := range cases {
		t.Run(name, func(t *testing.T) {
			id++
			putMeta(t, rdb, id, overrides)
			if err := rdb.Set(context.Background(), seckill.StockKey(id), 5, 0).Err(); err != nil {
				t.Fatal(err)
			}
			_, code, err := seckill.Reserve(context.Background(), rdb, id, 920001, testPrefix, now)
			if err != nil || code != seckill.ReserveNotOpen {
				t.Fatalf("code=%d err=%v", code, err)
			}
			if stockOf(t, rdb, id) != 5 || hashLen(t, rdb, seckill.BuyerKey(id)) != 0 {
				t.Fatal("rejected reserve mutated state")
			}
		})
	}
}

func TestReserveMissingMetaIsNotReady(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	const id = 44
	if err := rdb.Set(context.Background(), seckill.StockKey(id), 5, 0).Err(); err != nil {
		t.Fatal(err)
	}
	_, code, err := seckill.Reserve(context.Background(), rdb, id, 920001, testPrefix, time.Now())
	if err != nil || code != seckill.ReserveNotReady {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if stockOf(t, rdb, id) != 5 || hashLen(t, rdb, seckill.BuyerKey(id)) != 0 {
		t.Fatal("not-ready reserve mutated state")
	}
}

func TestVouchersAreDistinctWithinOneSecond(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	const id = 45
	warmRedis(t, rdb, id, 100)
	now := time.Now()
	seen := make(map[string]struct{}, 100)
	for i := 0; i < 100; i++ {
		res := mustReserve(t, rdb, id, uint64(920100+i), now)
		if _, dup := seen[res.Voucher]; dup {
			t.Fatalf("duplicate voucher %q at %d", res.Voucher, i)
		}
		seen[res.Voucher] = struct{}{}
	}
	if stockOf(t, rdb, id) != 0 {
		t.Fatalf("stock=%d", stockOf(t, rdb, id))
	}
}

// TestReserveRejectsInvalidMetaWithoutMutation pins ruling 1: every malformed
// snapshot is rejected before stock, buyer or pending change.
func TestReserveRejectsInvalidMetaWithoutMutation(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	now := time.Now()
	cases := map[string]map[string]string{
		"zero-price":          {"price_cent": "0"},
		"non-numeric-price":   {"price_cent": "69x0"},
		"missing-bonus":       {"bonus_cent": ""},
		"money-over-ceiling":  {"price_cent": "100000000000000"},
		"negative-face":       {"face_cent": "-1"},
		"bad-item-type":       {"item_type": "0"},
		"non-numeric-status":  {"status": "open"},
		"window-inverted":     {"start_at_ms": strconv.FormatInt(now.Add(time.Hour).UnixMilli(), 10), "end_at_ms": strconv.FormatInt(now.Add(time.Minute).UnixMilli(), 10)},
		"goods-id-over-exact": {"goods_id": "9007199254740992"},
	}
	id := uint64(100)
	for name, overrides := range cases {
		t.Run(name, func(t *testing.T) {
			id++
			putMeta(t, rdb, id, overrides)
			if err := rdb.Set(context.Background(), seckill.StockKey(id), 5, 0).Err(); err != nil {
				t.Fatal(err)
			}
			_, code, err := seckill.Reserve(context.Background(), rdb, id, 920001, testPrefix, now)
			if !errors.Is(err, seckill.ErrCorruptState) || code != seckill.ReserveCorrupt {
				t.Fatalf("code=%d err=%v", code, err)
			}
			if stockOf(t, rdb, id) != 5 || hashLen(t, rdb, seckill.BuyerKey(id)) != 0 || hashLen(t, rdb, seckill.PendingKey(id)) != 0 {
				t.Fatal("invalid meta mutated state")
			}
		})
	}
}

func TestReserveRejectsCorruptKeysWithoutMutation(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now()
	id := uint64(200)
	// Each case seeds one corrupt key and states the exact post-state that must
	// survive: nothing but the seeded corruption, and no buyer/pending mark.
	type corruptCase struct {
		seed   func(id uint64)
		verify func(t *testing.T, id uint64)
	}
	stockIs := func(wantType, wantValue string) func(*testing.T, uint64) {
		return func(t *testing.T, id uint64) {
			if got, err := rdb.Type(ctx, seckill.StockKey(id)).Result(); err != nil || got != wantType {
				t.Fatalf("stock type=%q err=%v", got, err)
			}
			if wantValue != "" {
				if got, err := rdb.Get(ctx, seckill.StockKey(id)).Result(); err != nil || got != wantValue {
					t.Fatalf("stock value=%q err=%v", got, err)
				}
			}
		}
	}
	noMarks := func(t *testing.T, id uint64) {
		for _, key := range []string{seckill.BuyerKey(id), seckill.PendingKey(id)} {
			if got, err := rdb.Type(ctx, key).Result(); err != nil || got != "none" {
				t.Fatalf("mark %s survived: type=%q err=%v", key, got, err)
			}
		}
	}
	cases := map[string]corruptCase{
		"meta-wrong-type": {
			seed: func(id uint64) {
				if err := rdb.Set(ctx, seckill.MetaKey(id), "x", 0).Err(); err != nil {
					t.Fatal(err)
				}
				if err := rdb.Set(ctx, seckill.StockKey(id), 5, 0).Err(); err != nil {
					t.Fatal(err)
				}
			},
			verify: stockIs("string", "5"),
		},
		"stock-non-numeric": {
			seed: func(id uint64) {
				putMeta(t, rdb, id, nil)
				if err := rdb.Set(ctx, seckill.StockKey(id), "12abc", 0).Err(); err != nil {
					t.Fatal(err)
				}
			},
			verify: stockIs("string", "12abc"),
		},
		"stock-wrong-type": {
			seed: func(id uint64) {
				putMeta(t, rdb, id, nil)
				if err := rdb.HSet(ctx, seckill.StockKey(id), "n", "5").Err(); err != nil {
					t.Fatal(err)
				}
			},
			verify: stockIs("hash", ""),
		},
		"buyer-wrong-type": {
			seed: func(id uint64) {
				warmRedis(t, rdb, id, 5)
				if err := rdb.Set(ctx, seckill.BuyerKey(id), "x", 0).Err(); err != nil {
					t.Fatal(err)
				}
			},
			verify: stockIs("string", "5"),
		},
		"pending-wrong-type": {
			seed: func(id uint64) {
				warmRedis(t, rdb, id, 5)
				if err := rdb.Set(ctx, seckill.PendingKey(id), "x", 0).Err(); err != nil {
					t.Fatal(err)
				}
			},
			verify: stockIs("string", "5"),
		},
		"seq-wrong-type": {
			seed: func(id uint64) {
				warmRedis(t, rdb, id, 5)
				if err := rdb.HSet(ctx, seckill.VoucherSeqKey(testPrefix), "n", "1").Err(); err != nil {
					t.Fatal(err)
				}
			},
			verify: stockIs("string", "5"),
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			id++
			c.seed(id)
			_, code, err := seckill.Reserve(ctx, rdb, id, 920001, testPrefix, now)
			if !errors.Is(err, seckill.ErrCorruptState) || code != seckill.ReserveCorrupt {
				t.Fatalf("code=%d err=%v", code, err)
			}
			c.verify(t, id)
			if name != "buyer-wrong-type" && name != "pending-wrong-type" {
				noMarks(t, id)
			}
		})
	}
}

func TestReserveRejectsUnsafeIdentity(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	const id = 300
	warmRedis(t, rdb, id, 5)
	now := time.Now()
	cases := map[string]struct {
		activity, tenant uint64
		prefix           string
		now              time.Time
	}{
		"zero-activity":     {0, 920001, testPrefix, now},
		"zero-tenant":       {id, 0, testPrefix, now},
		"tenant-over-exact": {id, 1 << 53, testPrefix, now},
		"prefix-not-m":      {id, 920001, "X20261128123456", now},
		"prefix-short":      {id, 920001, "M2026", now},
		"zero-time":         {id, 920001, testPrefix, time.Time{}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, code, err := seckill.Reserve(context.Background(), rdb, c.activity, c.tenant, c.prefix, c.now)
			if err == nil || code != 0 {
				t.Fatalf("code=%d err=%v", code, err)
			}
			if stockOf(t, rdb, id) != 5 || hashLen(t, rdb, seckill.BuyerKey(id)) != 0 {
				t.Fatal("unsafe identity mutated state")
			}
		})
	}
}

// TestVoucherSequenceExhaustionFailsBeforeStockMutation pins ruling 2: no modulo
// wrap, no collision overwriting pending, and the failure happens before DECR.
func TestVoucherSequenceExhaustionFailsBeforeStockMutation(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now()
	seqKey := seckill.VoucherSeqKey(testPrefix)

	t.Run("over-bound", func(t *testing.T) {
		const id = 400
		warmRedis(t, rdb, id, 5)
		if err := rdb.Set(ctx, seqKey, 999999, 0).Err(); err != nil {
			t.Fatal(err)
		}
		_, code, err := seckill.Reserve(ctx, rdb, id, 920001, testPrefix, now)
		if err != nil || code != seckill.ReserveExhausted {
			t.Fatalf("code=%d err=%v", code, err)
		}
		if stockOf(t, rdb, id) != 5 || hashLen(t, rdb, seckill.BuyerKey(id)) != 0 || hashLen(t, rdb, seckill.PendingKey(id)) != 0 {
			t.Fatal("exhaustion mutated state")
		}
	})

	t.Run("already-past-bound", func(t *testing.T) {
		const id = 401
		warmRedis(t, rdb, id, 5)
		if err := rdb.Set(ctx, seqKey, 1000000, 0).Err(); err != nil {
			t.Fatal(err)
		}
		_, code, err := seckill.Reserve(ctx, rdb, id, 920001, testPrefix, now)
		if err != nil || code != seckill.ReserveExhausted {
			t.Fatalf("code=%d err=%v", code, err)
		}
		if stockOf(t, rdb, id) != 5 {
			t.Fatal("exhaustion mutated stock")
		}
	})

	t.Run("pending-collision-gate", func(t *testing.T) {
		const id = 402
		warmRedis(t, rdb, id, 5)
		if err := rdb.Set(ctx, seqKey, 0, 0).Err(); err != nil {
			t.Fatal(err)
		}
		collision := testPrefix + "000001"
		if err := rdb.HSet(ctx, seckill.PendingKey(id), collision, "{}").Err(); err != nil {
			t.Fatal(err)
		}
		_, code, err := seckill.Reserve(ctx, rdb, id, 920001, testPrefix, now)
		if err != nil || code != seckill.ReserveExhausted {
			t.Fatalf("code=%d err=%v", code, err)
		}
		if stockOf(t, rdb, id) != 5 || hashLen(t, rdb, seckill.PendingKey(id)) != 1 {
			t.Fatal("collision gate mutated state")
		}
	})
}

func TestReleaseOnlyByOwner(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	const id = 500
	warmRedis(t, rdb, id, 5)
	res := mustReserve(t, rdb, id, 920001, time.Now())

	released, err := seckill.Release(ctx, rdb, id, 920001, "M20261128123456999999")
	if released || !errors.Is(err, seckill.ErrNotOwner) {
		t.Fatalf("wrong voucher released: %v %v", released, err)
	}
	if stockOf(t, rdb, id) != 4 || hashLen(t, rdb, seckill.BuyerKey(id)) != 1 || hashLen(t, rdb, seckill.PendingKey(id)) != 1 {
		t.Fatal("wrong voucher mutated state")
	}
	if released, err := seckill.Release(ctx, rdb, id, 920999, res.Voucher); released || !errors.Is(err, seckill.ErrNotOwner) {
		t.Fatalf("other tenant released: %v %v", released, err)
	}

	if released, err := seckill.Release(ctx, rdb, id, 920001, res.Voucher); err != nil || !released {
		t.Fatalf("owner release: %v %v", released, err)
	}
	if stockOf(t, rdb, id) != 5 {
		t.Fatalf("stock=%d", stockOf(t, rdb, id))
	}
	if hashLen(t, rdb, seckill.BuyerKey(id)) != 0 || hashLen(t, rdb, seckill.PendingKey(id)) != 0 {
		t.Fatal("owner release left marks")
	}
}

// TestReleaseRejectsStaleProducer pins ruling 5: the buyer mark alone is not
// enough; a producer whose pending event is gone must not inflate stock.
func TestReleaseRejectsStaleProducer(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	const id = 501
	warmRedis(t, rdb, id, 5)
	res := mustReserve(t, rdb, id, 920001, time.Now())
	if err := rdb.HDel(ctx, seckill.PendingKey(id), res.Voucher).Err(); err != nil {
		t.Fatal(err)
	}
	released, err := seckill.Release(ctx, rdb, id, 920001, res.Voucher)
	if released || !errors.Is(err, seckill.ErrPendingGone) {
		t.Fatalf("stale producer released: %v %v", released, err)
	}
	if stockOf(t, rdb, id) != 4 || hashLen(t, rdb, seckill.BuyerKey(id)) != 1 {
		t.Fatal("stale release mutated state")
	}
}

func TestReleaseMissingStockKeyDoesNotRebuild(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	const id = 502
	warmRedis(t, rdb, id, 5)
	res := mustReserve(t, rdb, id, 920001, time.Now())
	if err := rdb.Del(ctx, seckill.StockKey(id)).Err(); err != nil {
		t.Fatal(err)
	}
	released, err := seckill.Release(ctx, rdb, id, 920001, res.Voucher)
	if released || !errors.Is(err, seckill.ErrStockGone) {
		t.Fatalf("released=%v err=%v", released, err)
	}
	if n, err := rdb.Exists(ctx, seckill.StockKey(id)).Result(); err != nil || n != 0 {
		t.Fatalf("stock key rebuilt: n=%d err=%v", n, err)
	}
}

func TestRestockExactlyOnceAndKeepsBuyer(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	const id = 600
	warmRedis(t, rdb, id, 5)
	res := mustReserve(t, rdb, id, 920001, time.Now())

	applied, err := seckill.Restock(ctx, rdb, id, res.Voucher)
	if err != nil || !applied {
		t.Fatalf("first restock: %v %v", applied, err)
	}
	applied, err = seckill.Restock(ctx, rdb, id, res.Voucher)
	if err != nil || applied {
		t.Fatalf("duplicate restock: %v %v", applied, err)
	}
	if stockOf(t, rdb, id) != 5 {
		t.Fatalf("stock=%d", stockOf(t, rdb, id))
	}
	if got, err := rdb.HGet(ctx, seckill.BuyerKey(id), "920001").Result(); err != nil || got != res.Voucher {
		t.Fatalf("buyer mark lost: %q %v", got, err)
	}
}

func TestRestockMissingStockKeyDoesNotRebuild(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	const id = 601
	warmRedis(t, rdb, id, 5)
	res := mustReserve(t, rdb, id, 920001, time.Now())
	if err := rdb.Del(ctx, seckill.StockKey(id)).Err(); err != nil {
		t.Fatal(err)
	}
	applied, err := seckill.Restock(ctx, rdb, id, res.Voucher)
	if applied || !errors.Is(err, seckill.ErrStockGone) {
		t.Fatalf("applied=%v err=%v", applied, err)
	}
	if n, err := rdb.Exists(ctx, seckill.StockKey(id)).Result(); err != nil || n != 0 {
		t.Fatalf("stock key rebuilt: n=%d err=%v", n, err)
	}
}

// Task9 controller follow-up: a type2 combined total must agree with the
// consumer/authority ceiling BEFORE any Redis mutation, including raw Lua calls.
func TestWarmupRejectsUnsupportedItemTypeBeforeRedis(t *testing.T) {
	m := seckill.Meta{ActivityID: 7990, GoodsID: 9113, PriceCent: 1, ItemType: 3}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("unsupported type reached Redis: %v", r)
		}
	}()
	if created, err := seckill.Warmup(context.Background(), nil, m, 3); created || !errors.Is(err, seckill.ErrCorruptState) {
		t.Fatalf("created=%v err=%v", created, err)
	}
}

func TestUnsupportedItemTypeLuaNeverMutates(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now()
	id := uint64(7991)
	prefix := "M20261128123501"
	warmScript, err := os.ReadFile("lua/warmup.lua")
	if err != nil {
		t.Fatal(err)
	}
	buyScript, err := os.ReadFile("lua/buy.lua")
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{seckill.StockKey(id), seckill.BuyerKey(id), seckill.MetaKey(id), seckill.PendingKey(id), seckill.VoucherSeqKey(prefix), seckill.ClosedKey(id)}
	before := creditRedisSnapshot(t, rdb, keys)
	code, err := rdb.Eval(ctx, string(warmScript), []string{keys[0], keys[1], keys[2], keys[3], keys[5]}, 3, 2, now.Add(-time.Minute).UnixMilli(), now.Add(time.Hour).UnixMilli(), 9113, 1, 0, 0, 3).Int()
	if err != nil || code != -2 {
		t.Errorf("unsupported raw warmup code=%d err=%v", code, err)
	}
	if !reflect.DeepEqual(before, creditRedisSnapshot(t, rdb, keys)) {
		t.Error("unsupported warmup wrote keys")
	}
	putMeta(t, rdb, id, map[string]string{"item_type": "3"})
	rdb.Set(ctx, keys[0], 3, 0)
	rdb.Set(ctx, keys[4], 7, 0)
	before = creditRedisSnapshot(t, rdb, keys)
	_, codeGo, err := seckill.Reserve(ctx, rdb, id, 920797, prefix, now)
	if codeGo != seckill.ReserveCorrupt || !errors.Is(err, seckill.ErrCorruptState) {
		t.Errorf("unsupported reserve code=%d err=%v", codeGo, err)
	}
	if !reflect.DeepEqual(before, creditRedisSnapshot(t, rdb, keys)) {
		t.Error("unsupported reserve changed keys/sequence")
	}
	vals, err := rdb.Eval(ctx, string(buyScript), keys[:5], 920797, now.UnixMilli(), id, prefix).Slice()
	if err != nil || len(vals) < 1 || vals[0] != int64(seckill.ReserveCorrupt) {
		t.Errorf("unsupported direct buy=%v err=%v", vals, err)
	}
	if !reflect.DeepEqual(before, creditRedisSnapshot(t, rdb, keys)) {
		t.Error("unsupported direct buy changed keys/sequence")
	}
}

func TestWarmupCreditTotalGoRejectsBeforeRedis(t *testing.T) {
	for _, tc := range []struct {
		name        string
		face, bonus int64
	}{
		{"max_plus_one", quota.MaxCashLua, 1}, {"large_bonus", 0, quota.MaxCashLua + 1},
		{"negative_bonus", 1, -1}, {"signed_overflow", math.MaxInt64, math.MaxInt64}, {"zero_total", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := seckill.Meta{ActivityID: 7901, GoodsID: 9113, PriceCent: 1, ItemType: 2, FaceCent: tc.face, BonusCent: tc.bonus, Status: 2}
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("invalid credit reached Redis: %v", r)
				}
			}()
			if created, err := seckill.Warmup(context.Background(), nil, m, 3); created || !errors.Is(err, seckill.ErrCorruptState) {
				t.Fatalf("created=%v err=%v", created, err)
			}
		})
	}
}

func creditRedisSnapshot(t *testing.T, rdb *redis.Client, keys []string) []any {
	t.Helper()
	ctx := context.Background()
	out := make([]any, 0, len(keys))
	for _, key := range keys {
		typ, err := rdb.Type(ctx, key).Result()
		if err != nil {
			t.Fatal(err)
		}
		switch typ {
		case "none":
			out = append(out, nil)
		case "string":
			v, err := rdb.Get(ctx, key).Result()
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		case "hash":
			v, err := rdb.HGetAll(ctx, key).Result()
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		default:
			t.Fatalf("unexpected fixture type %s", typ)
		}
	}
	return out
}

func TestCreditTotalWarmupAndReserveBoundaries(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now()
	warmScript, err := os.ReadFile("lua/warmup.lua")
	if err != nil {
		t.Fatal(err)
	}
	buyScript, err := os.ReadFile("lua/buy.lua")
	if err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		name        string
		item        int8
		face, bonus int64
		valid       bool
	}{
		{"equal_max", 2, quota.MaxCashLua - 1, 1, true}, {"max_plus_one", 2, quota.MaxCashLua, 1, false},
		{"normal_5300", 2, 5000, 300, true}, {"general_zero", 1, 0, 0, true}, {"credit_zero", 2, 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uint64(7902 + i)
			prefix := "M20261128123458"
			keys := []string{seckill.StockKey(id), seckill.BuyerKey(id), seckill.MetaKey(id), seckill.PendingKey(id), seckill.VoucherSeqKey(prefix), seckill.ClosedKey(id)}
			m := seckill.Meta{ActivityID: id, GoodsID: 9113, PriceCent: 1, FaceCent: tc.face, BonusCent: tc.bonus, ItemType: tc.item, Status: 2, StartAtMs: now.Add(-time.Minute).UnixMilli(), EndAtMs: now.Add(time.Hour).UnixMilli()}
			before := creditRedisSnapshot(t, rdb, keys)
			created, werr := seckill.Warmup(ctx, rdb, m, 3)
			if created != tc.valid || (werr == nil) != tc.valid {
				t.Errorf("Go warmup created=%v err=%v", created, werr)
			}
			if !tc.valid && !reflect.DeepEqual(before, creditRedisSnapshot(t, rdb, keys)) {
				t.Error("Go invalid warmup mutated keys")
			}
			luaKeys := []string{keys[0], keys[1], keys[2], keys[3], keys[5]}
			before = creditRedisSnapshot(t, rdb, keys)
			code, e := rdb.Eval(ctx, string(warmScript), luaKeys, 3, 2, m.StartAtMs, m.EndAtMs, m.GoodsID, m.PriceCent, m.FaceCent, m.BonusCent, m.ItemType).Int()
			if e != nil || (!tc.valid && code != -2) || (tc.valid && code != 0) {
				t.Errorf("raw warmup code=%d err=%v", code, e)
			}
			if !tc.valid && !reflect.DeepEqual(before, creditRedisSnapshot(t, rdb, keys)) {
				t.Error("raw invalid warmup mutated keys")
			}
			// Inject invalid meta directly, bypassing both warmup guards. Keep unrelated
			// buyer/pending/sequence entries to prove byte-for-byte preservation.
			putMeta(t, rdb, id, map[string]string{"item_type": strconv.Itoa(int(tc.item)), "face_cent": strconv.FormatInt(tc.face, 10), "bonus_cent": strconv.FormatInt(tc.bonus, 10), "price_cent": "1"})
			if err := rdb.Set(ctx, keys[0], 3, 0).Err(); err != nil {
				t.Fatal(err)
			}
			if err := rdb.Set(ctx, keys[4], 7, 0).Err(); err != nil {
				t.Fatal(err)
			}
			if !tc.valid {
				rdb.HSet(ctx, keys[1], "920799", "existing-owner")
				rdb.HSet(ctx, keys[3], "existing-voucher", "existing-snapshot")
				before = creditRedisSnapshot(t, rdb, keys)
				_, reserveCode, e := seckill.Reserve(ctx, rdb, id, 920798, prefix, now)
				if reserveCode != seckill.ReserveCorrupt || !errors.Is(e, seckill.ErrCorruptState) {
					t.Errorf("Go reserve code=%d err=%v", reserveCode, e)
				}
				if !reflect.DeepEqual(before, creditRedisSnapshot(t, rdb, keys)) {
					t.Error("invalid reserve mutated keys or sequence")
				}
				vals, e := rdb.Eval(ctx, string(buyScript), keys[:5], 920798, now.UnixMilli(), id, prefix).Slice()
				if e != nil || len(vals) < 1 || vals[0] != int64(seckill.ReserveCorrupt) {
					t.Errorf("raw reserve=%v err=%v", vals, e)
				}
				if !reflect.DeepEqual(before, creditRedisSnapshot(t, rdb, keys)) {
					t.Error("raw invalid reserve mutated keys or sequence")
				}
			} else {
				res, code, e := seckill.Reserve(ctx, rdb, id, 920798, prefix, now)
				if e != nil || code != seckill.ReserveOK || res.Event.FaceCent != tc.face || res.Event.BonusCent != tc.bonus {
					t.Fatalf("valid reserve code=%d err=%v event=%+v", code, e, res.Event)
				}
				if e := store.ValidateOrderEvent(res.Event); e != nil {
					t.Fatal("consumer rejected valid boundary snapshot", e)
				}
			}
		})
	}
}

func TestWarmupLuaRejectsZeroPriceWithoutMutation(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now()
	id := uint64(790)
	// Exercise the script's own guard, not the Go preflight, using its exact source.
	script, err := os.ReadFile("lua/warmup.lua")
	if err != nil {
		t.Fatal(err)
	}
	code, err := rdb.Eval(ctx, string(script), []string{seckill.StockKey(id), seckill.BuyerKey(id), seckill.MetaKey(id), seckill.PendingKey(id), seckill.ClosedKey(id)}, 3, 2, now.Add(-time.Minute).UnixMilli(), now.Add(time.Hour).UnixMilli(), 9113, 0, 0, 0, 1).Int()
	if err != nil || code != -2 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if n, err := rdb.Exists(ctx, seckill.StockKey(id), seckill.MetaKey(id), seckill.BuyerKey(id), seckill.PendingKey(id)).Result(); err != nil || n != 0 {
		t.Fatalf("zero Lua warmup wrote keys n=%d err=%v", n, err)
	}
}

func TestWarmupRejectsZeroPriceBeforeRedis(t *testing.T) {
	m := seckill.Meta{ActivityID: 760, GoodsID: 9113, PriceCent: 0, ItemType: 1, Status: 2, StartAtMs: 1795860000000, EndAtMs: 1795863600000}
	// A nil Redis boundary proves Go validation happens before any script/send.
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("zero warmup reached Redis: %v", r)
		}
	}()
	if created, err := seckill.Warmup(context.Background(), nil, m, 3); created || err == nil {
		t.Fatalf("created=%v err=%v", created, err)
	}
}

func TestZeroPriceWarmupAndInjectedMetaNeverMutate(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now()
	for i, mode := range []string{"fresh", "idle", "reserved"} {
		t.Run(mode, func(t *testing.T) {
			id := uint64(770 + i)
			if mode != "fresh" {
				warmRedis(t, rdb, id, 3)
			}
			if mode == "reserved" {
				mustReserve(t, rdb, id, 920601, now)
			}
			before, err := rdb.HGetAll(ctx, seckill.MetaKey(id)).Result()
			if err != nil && !errors.Is(err, redis.Nil) {
				t.Fatal(err)
			}
			m := seckill.Meta{ActivityID: id, GoodsID: 9113, PriceCent: 0, ItemType: 1, Status: 2, StartAtMs: now.Add(-time.Minute).UnixMilli(), EndAtMs: now.Add(time.Hour).UnixMilli()}
			created, err := seckill.Warmup(ctx, rdb, m, 3)
			if created || err == nil {
				t.Errorf("zero warmup created=%v err=%v", created, err)
			}
			after, err := rdb.HGetAll(ctx, seckill.MetaKey(id)).Result()
			if err != nil && !errors.Is(err, redis.Nil) {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(after, before) {
				t.Error("zero warmup altered immutable meta")
			}
			wantStock := 3
			wantMarks := int64(0)
			if mode == "fresh" {
				if n, err := rdb.Exists(ctx, seckill.StockKey(id), seckill.MetaKey(id), seckill.BuyerKey(id), seckill.PendingKey(id)).Result(); err != nil || n != 0 {
					t.Errorf("fresh zero warmup wrote keys: n=%d err=%v", n, err)
				}
			} else {
				if mode == "reserved" {
					wantStock = 2
					wantMarks = 1
				}
				if stockOf(t, rdb, id) != wantStock || hashLen(t, rdb, seckill.BuyerKey(id)) != wantMarks || hashLen(t, rdb, seckill.PendingKey(id)) != wantMarks {
					t.Error("zero warmup changed inventory/marks")
				}
			}
		})
	}
	for i, withStock := range []bool{false, true} {
		t.Run("injected-zero-stock-"+strconv.FormatBool(withStock), func(t *testing.T) {
			id := uint64(780 + i)
			putMeta(t, rdb, id, map[string]string{"price_cent": "0"})
			if withStock {
				if err := rdb.Set(ctx, seckill.StockKey(id), 3, 0).Err(); err != nil {
					t.Fatal(err)
				}
			}
			before, err := rdb.HGetAll(ctx, seckill.MetaKey(id)).Result()
			if err != nil {
				t.Fatal(err)
			}
			prefix := "M20261128123457"
			_, code, err := seckill.Reserve(ctx, rdb, id, 920602, prefix, now)
			if code != seckill.ReserveCorrupt || !errors.Is(err, seckill.ErrCorruptState) {
				t.Errorf("code=%d err=%v", code, err)
			}
			after, err := rdb.HGetAll(ctx, seckill.MetaKey(id)).Result()
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) || hashLen(t, rdb, seckill.BuyerKey(id)) != 0 || hashLen(t, rdb, seckill.PendingKey(id)) != 0 {
				t.Error("zero reserve changed snapshot/marks")
			}
			if withStock {
				if stockOf(t, rdb, id) != 3 {
					t.Error("zero reserve deducted stock")
				}
			} else if n, err := rdb.Exists(ctx, seckill.StockKey(id)).Result(); err != nil || n != 0 {
				t.Errorf("zero reserve seeded stock n=%d err=%v", n, err)
			}
			if n, err := rdb.Exists(ctx, seckill.VoucherSeqKey(prefix)).Result(); err != nil || n != 0 {
				t.Fatalf("sequence mutated: presence=%d err=%v", n, err)
			}
		})
	}
}

func TestWarmupRefreshesOnlyWhenIdleAndNeverDeletes(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now()
	m := seckill.Meta{ActivityID: 700, GoodsID: 9113, PriceCent: 6900, ItemType: 1,
		StartAtMs: now.Add(-time.Minute).UnixMilli(), EndAtMs: now.Add(time.Hour).UnixMilli(), Status: 2}

	created, err := seckill.Warmup(ctx, rdb, m, 5)
	if err != nil || !created {
		t.Fatalf("first warmup: created=%v err=%v", created, err)
	}
	if stockOf(t, rdb, 700) != 5 {
		t.Fatal("stock not seeded")
	}
	if err := rdb.Decr(ctx, seckill.StockKey(700)).Err(); err != nil {
		t.Fatal(err)
	}

	// Idle warmup refreshes meta but never resets the consumed stock.
	m.PriceCent = 7100
	created, err = seckill.Warmup(ctx, rdb, m, 5)
	if err != nil || created {
		t.Fatalf("idle warmup: created=%v err=%v", created, err)
	}
	if stockOf(t, rdb, 700) != 4 {
		t.Fatalf("stock reset: %d", stockOf(t, rdb, 700))
	}
	if price, _ := rdb.HGet(ctx, seckill.MetaKey(700), "price_cent").Result(); price != "7100" {
		t.Fatalf("idle meta not refreshed: %q", price)
	}

	// With an in-flight buyer the snapshot must not change at all.
	if err := rdb.HSet(ctx, seckill.BuyerKey(700), "920001", "v1").Err(); err != nil {
		t.Fatal(err)
	}
	m.PriceCent = 7200
	created, err = seckill.Warmup(ctx, rdb, m, 5)
	if err != nil || created {
		t.Fatalf("busy warmup: created=%v err=%v", created, err)
	}
	if price, _ := rdb.HGet(ctx, seckill.MetaKey(700), "price_cent").Result(); price != "7100" {
		t.Fatalf("busy warmup changed meta: %q", price)
	}
	if stockOf(t, rdb, 700) != 4 {
		t.Fatal("busy warmup changed stock")
	}
}

func TestMarkClosingBlocksReserveAndMarkOpenRestores(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	const id = 701
	warmRedis(t, rdb, id, 5)
	if err := seckill.MarkClosing(ctx, rdb, id); err != nil {
		t.Fatal(err)
	}
	if _, code, err := seckill.Reserve(ctx, rdb, id, 920001, testPrefix, time.Now()); err != nil || code != seckill.ReserveNotOpen {
		t.Fatalf("closing did not gate reserve: code=%d err=%v", code, err)
	}
	if err := seckill.MarkOpen(ctx, rdb, id); err != nil {
		t.Fatal(err)
	}
	mustReserve(t, rdb, id, 920001, time.Now())

	// A missing meta must not be created by either transition.
	if err := seckill.MarkClosing(ctx, rdb, 799); err != nil {
		t.Fatal(err)
	}
	if err := seckill.MarkOpen(ctx, rdb, 799); err != nil {
		t.Fatal(err)
	}
	if n, err := rdb.Exists(ctx, seckill.MetaKey(799)).Result(); err != nil || n != 0 {
		t.Fatalf("transition created meta: n=%d err=%v", n, err)
	}
}

func TestDropStateRefusesWithPendingAndDeletesAllKeys(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	const id = 702
	warmRedis(t, rdb, id, 5)
	mustReserve(t, rdb, id, 920001, time.Now())
	if err := rdb.SAdd(ctx, seckill.RestockKey(id), "v1").Err(); err != nil {
		t.Fatal(err)
	}

	dropped, err := seckill.DropState(ctx, rdb, id)
	if err != nil || dropped {
		t.Fatalf("drop with pending: dropped=%v err=%v", dropped, err)
	}
	if n, _ := rdb.Exists(ctx, seckill.StockKey(id)).Result(); n != 1 {
		t.Fatal("refused drop removed stock")
	}

	if err := rdb.Del(ctx, seckill.PendingKey(id)).Err(); err != nil {
		t.Fatal(err)
	}
	dropped, err = seckill.DropState(ctx, rdb, id)
	if err != nil || !dropped {
		t.Fatalf("drop: dropped=%v err=%v", dropped, err)
	}
	for _, key := range []string{seckill.StockKey(id), seckill.BuyerKey(id), seckill.MetaKey(id), seckill.PendingKey(id), seckill.RestockKey(id)} {
		if n, err := rdb.Exists(ctx, key).Result(); err != nil || n != 0 {
			t.Fatalf("key %s survived drop: n=%d err=%v", key, n, err)
		}
	}
	if n, err := rdb.Exists(ctx, seckill.ClosedKey(id)).Result(); err != nil || n != 1 {
		t.Fatalf("closed marker missing after drop: n=%d err=%v", n, err)
	}
}

// TestWarmupNeverRevivesClosingOrClosedState pins review Critical 1: a warmup
// that resumes after End gated the activity, or after End dropped its state,
// must not reopen the gate nor recreate the snapshot.
func TestWarmupNeverRevivesClosingOrClosedState(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now()
	meta := func(id uint64) seckill.Meta {
		return seckill.Meta{ActivityID: id, GoodsID: 9113, PriceCent: 6900, ItemType: 1,
			StartAtMs: now.Add(-time.Minute).UnixMilli(), EndAtMs: now.Add(time.Hour).UnixMilli(), Status: 2}
	}

	t.Run("closing", func(t *testing.T) {
		const id = 710
		warmRedis(t, rdb, id, 5)
		if err := seckill.MarkClosing(ctx, rdb, id); err != nil {
			t.Fatal(err)
		}
		if _, err := seckill.Warmup(ctx, rdb, meta(id), 5); !errors.Is(err, seckill.ErrClosing) {
			t.Fatalf("warmup over closing err=%v", err)
		}
		if status, err := rdb.HGet(ctx, seckill.MetaKey(id), "status").Result(); err != nil || status != "3" {
			t.Fatalf("warmup reopened closing meta: %q %v", status, err)
		}
		if _, code, _ := seckill.Reserve(ctx, rdb, id, 920001, testPrefix, now); code == seckill.ReserveOK {
			t.Fatal("warmup made a closing activity reservable")
		}
	})

	t.Run("closed", func(t *testing.T) {
		const id = 711
		warmRedis(t, rdb, id, 5)
		mustReserve(t, rdb, id, 920001, now)
		if err := rdb.Del(ctx, seckill.PendingKey(id)).Err(); err != nil {
			t.Fatal(err)
		}
		if dropped, err := seckill.DropState(ctx, rdb, id); err != nil || !dropped {
			t.Fatalf("drop: %v %v", dropped, err)
		}
		if _, err := seckill.Warmup(ctx, rdb, meta(id), 5); !errors.Is(err, seckill.ErrClosed) {
			t.Fatalf("warmup over closed err=%v", err)
		}
		for _, key := range []string{seckill.StockKey(id), seckill.MetaKey(id), seckill.BuyerKey(id)} {
			if n, err := rdb.Exists(ctx, key).Result(); err != nil || n != 0 {
				t.Fatalf("closed warmup recreated %s: n=%d err=%v", key, n, err)
			}
		}
		if n, err := rdb.Exists(ctx, seckill.ClosedKey(id)).Result(); err != nil || n != 1 {
			t.Fatalf("closed marker lost: n=%d err=%v", n, err)
		}
	})
}

// TestWarmupRefreshesStatusOnlyWhenStillOpen pins the second half of Critical 1:
// the refresh path must never rewrite a status it did not itself verify as 2.
func TestWarmupRefreshesStatusOnlyWhenStillOpen(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now()
	const id = 712
	warmRedis(t, rdb, id, 5)
	if err := rdb.HSet(ctx, seckill.MetaKey(id), "status", "3").Err(); err != nil {
		t.Fatal(err)
	}
	m := seckill.Meta{ActivityID: id, GoodsID: 9113, PriceCent: 6900, ItemType: 1,
		StartAtMs: now.Add(-time.Minute).UnixMilli(), EndAtMs: now.Add(time.Hour).UnixMilli(), Status: 2}
	if _, err := seckill.Warmup(ctx, rdb, m, 5); !errors.Is(err, seckill.ErrClosing) {
		t.Fatalf("warmup over ended meta err=%v", err)
	}
	if status, _ := rdb.HGet(ctx, seckill.MetaKey(id), "status").Result(); status != "3" {
		t.Fatalf("status rewritten to %q", status)
	}
	if stockOf(t, rdb, id) != 5 {
		t.Fatal("rejected warmup changed stock")
	}
}

// TestReleaseRejectsCorruptStockBeforeWrites pins review Important 2: a corrupt
// stock value must not cost the buyer mark, pending event or restock anchor.
func TestReleaseRejectsCorruptStockBeforeWrites(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	const id = 720
	warmRedis(t, rdb, id, 5)
	res := mustReserve(t, rdb, id, 920001, time.Now())
	if err := rdb.Set(ctx, seckill.StockKey(id), "12abc", 0).Err(); err != nil {
		t.Fatal(err)
	}

	released, err := seckill.Release(ctx, rdb, id, 920001, res.Voucher)
	if released || !errors.Is(err, seckill.ErrCorruptState) {
		t.Fatalf("corrupt release: %v %v", released, err)
	}
	if got, err := rdb.HGet(ctx, seckill.BuyerKey(id), "920001").Result(); err != nil || got != res.Voucher {
		t.Fatalf("corrupt release lost buyer mark: %q %v", got, err)
	}
	if n, err := rdb.HExists(ctx, seckill.PendingKey(id), res.Voucher).Result(); err != nil || !n {
		t.Fatalf("corrupt release lost pending event: %v %v", n, err)
	}
	if got, err := rdb.Get(ctx, seckill.StockKey(id)).Result(); err != nil || got != "12abc" {
		t.Fatalf("corrupt release changed stock: %q %v", got, err)
	}
}

// TestRestockRejectsCorruptStockBeforeAnchor pins the restock half of Important 2:
// a corrupt value must not poison the idempotency anchor.
func TestRestockRejectsCorruptStockBeforeAnchor(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	const id = 721
	warmRedis(t, rdb, id, 5)
	res := mustReserve(t, rdb, id, 920001, time.Now())
	if err := rdb.Set(ctx, seckill.StockKey(id), "99999999999999999999", 0).Err(); err != nil {
		t.Fatal(err)
	}

	applied, err := seckill.Restock(ctx, rdb, id, res.Voucher)
	if applied || !errors.Is(err, seckill.ErrCorruptState) {
		t.Fatalf("corrupt restock: %v %v", applied, err)
	}
	if n, err := rdb.SIsMember(ctx, seckill.RestockKey(id), res.Voucher).Result(); err != nil || n {
		t.Fatalf("corrupt restock poisoned the anchor: %v %v", n, err)
	}
	if got, err := rdb.Get(ctx, seckill.StockKey(id)).Result(); err != nil || got != "99999999999999999999" {
		t.Fatalf("corrupt restock changed stock: %q %v", got, err)
	}
	if got, err := rdb.HGet(ctx, seckill.BuyerKey(id), "920001").Result(); err != nil || got != res.Voucher {
		t.Fatalf("corrupt restock lost buyer mark: %q %v", got, err)
	}
}

// Compensate is the operator-authorized BuyerConflict undo. It must require the
// exact original pending snapshot, keep the lifetime buyer mark, be idempotent
// via the stable voucher marker, and refuse without writing anything when the
// snapshot/owner/stock do not match.
func TestCompensateRequiresExactSnapshotAndKeepsBuyer(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	const id = 43
	warmRedis(t, rdb, id, 4)
	res := mustReserve(t, rdb, id, 920043, time.Now())
	// The pending Hash holds cjson output, not Go json.Marshal output: the exact
	// stored string is the only payload the compare-delete may accept.
	raw, err := rdb.HGet(ctx, seckill.PendingKey(id), res.Voucher).Result()
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte(raw)
	before := stockOf(t, rdb, id)

	wrong := append([]byte(nil), payload...)
	wrong[2] = '9'
	if applied, err := seckill.Compensate(ctx, rdb, id, 920043, res.Voucher, wrong); applied || !errors.Is(err, seckill.ErrPendingGone) {
		t.Fatalf("wrong snapshot applied=%v err=%v", applied, err)
	}
	if applied, err := seckill.Compensate(ctx, rdb, id, 920044, res.Voucher, payload); applied || !errors.Is(err, seckill.ErrNotOwner) {
		t.Fatalf("wrong tenant applied=%v err=%v", applied, err)
	}
	if got := stockOf(t, rdb, id); got != before {
		t.Fatalf("refusals changed stock: %d -> %d", before, got)
	}
	if !rdb.HExists(ctx, seckill.BuyerKey(id), "920043").Val() || !rdb.HExists(ctx, seckill.PendingKey(id), res.Voucher).Val() {
		t.Fatal("refusals mutated buyer/pending")
	}

	applied, err := seckill.Compensate(ctx, rdb, id, 920043, res.Voucher, payload)
	if err != nil || !applied {
		t.Fatalf("compensate applied=%v err=%v", applied, err)
	}
	if got := stockOf(t, rdb, id); got != before+1 {
		t.Fatalf("stock=%d want %d", got, before+1)
	}
	// Lifetime uniqueness: the buyer mark survives the compensation.
	if !rdb.HExists(ctx, seckill.BuyerKey(id), "920043").Val() {
		t.Fatal("buyer mark cleared")
	}
	if rdb.HExists(ctx, seckill.PendingKey(id), res.Voucher).Val() {
		t.Fatal("pending not deleted")
	}
	// Replay after a crash between Redis apply and SQL MarkDone is a no-op.
	applied, err = seckill.Compensate(ctx, rdb, id, 920043, res.Voucher, payload)
	if err != nil || applied {
		t.Fatalf("replay applied=%v err=%v", applied, err)
	}
	if got := stockOf(t, rdb, id); got != before+1 {
		t.Fatalf("replay double-counted stock: %d", got)
	}
}

func TestCompensateMissingStockKeyNeverRebuilds(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	const id = 44
	warmRedis(t, rdb, id, 1)
	res := mustReserve(t, rdb, id, 920044, time.Now())
	payload, err := rdb.HGet(ctx, seckill.PendingKey(id), res.Voucher).Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if err := rdb.Del(ctx, seckill.StockKey(id)).Err(); err != nil {
		t.Fatal(err)
	}
	if applied, err := seckill.Compensate(ctx, rdb, id, 920044, res.Voucher, payload); applied || !errors.Is(err, seckill.ErrStockGone) {
		t.Fatalf("applied=%v err=%v", applied, err)
	}
	if n, err := rdb.Exists(ctx, seckill.StockKey(id)).Result(); err != nil || n != 0 {
		t.Fatalf("stock key rebuilt: n=%d err=%v", n, err)
	}
}

func TestCompensateRejectsCorruptStockBeforeWrites(t *testing.T) {
	rdb, cleanup := newRedis(t)
	defer cleanup()
	ctx := context.Background()
	const id = 45
	warmRedis(t, rdb, id, 1)
	res := mustReserve(t, rdb, id, 920045, time.Now())
	payload, err := rdb.HGet(ctx, seckill.PendingKey(id), res.Voucher).Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if err := rdb.Set(ctx, seckill.StockKey(id), "not-a-number", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if applied, err := seckill.Compensate(ctx, rdb, id, 920045, res.Voucher, payload); applied || !errors.Is(err, seckill.ErrCorruptState) {
		t.Fatalf("applied=%v err=%v", applied, err)
	}
	if !rdb.HExists(ctx, seckill.BuyerKey(id), "920045").Val() || !rdb.HExists(ctx, seckill.PendingKey(id), res.Voucher).Val() {
		t.Fatal("corrupt stock mutated buyer/pending")
	}
	if n, err := rdb.SCard(ctx, seckill.RestockKey(id)).Result(); err != nil || n != 0 {
		t.Fatalf("corrupt stock poisoned marker: n=%d err=%v", n, err)
	}
}

package seckill_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/redis/go-redis/v9"
)

func newManagedClockRedis(t *testing.T, now time.Time) (*redis.Client, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	mr.SetTime(now)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb, mr
}

// activateManagedFixture prepares and activates a managed activity on a private
// Redis with the supplied clock.
func activateManagedFixture(t *testing.T, rdb *redis.Client, activity uint64, now time.Time, total int) seckill.ManagedPrepare {
	t.Helper()
	p := seckill.ManagedPrepare{
		ActivityID: activity, GoodsID: 9113, PriceCent: 90, FaceCent: 0, BonusCent: 0, ItemType: 1,
		StartAtMs: now.Add(-time.Minute).UnixMilli(), EndAtMs: now.Add(time.Hour).UnixMilli(),
		AllocationID: activity + 1000, AllocationSource: "finite_goods", Total: uint64(total),
		PromotionVersion: 1, OrdinaryPriceCent: 100, EffectiveDeadlineMs: now.Add(time.Hour).UnixMilli(),
	}
	if _, err := seckill.PrepareManaged(context.Background(), rdb, p); err != nil {
		t.Fatal(err)
	}
	if activated, err := seckill.ActivateManaged(context.Background(), rdb, activity, 1); err != nil || !activated {
		t.Fatalf("activate=%v err=%v", activated, err)
	}
	return p
}

func TestTask9aManagedReserveMintsUTCVoucherAndIndex(t *testing.T) {
	now := time.Date(2027, 3, 1, 23, 59, 59, 0, time.UTC)
	rdb, mr := newManagedClockRedis(t, now)
	ctx := context.Background()
	p := activateManagedFixture(t, rdb, 7801, now, 3)
	res, code, err := seckill.ReserveManaged(ctx, rdb, 7801, 920001)
	if err != nil || code != seckill.ReserveOK {
		t.Fatalf("reserve code=%d err=%v", code, err)
	}
	wantPrefix := "S" + now.UTC().Format("20060102150405")
	if res.Voucher != wantPrefix+"000001" {
		t.Fatalf("voucher=%q want prefix %q", res.Voucher, wantPrefix)
	}
	if res.Remain != 2 || res.Event.CreatedAtMs != now.UnixMilli() {
		t.Fatalf("remain=%d created=%d", res.Remain, res.Event.CreatedAtMs)
	}
	if !seckill.ValidManagedVoucher(res.Voucher) {
		t.Fatal("minted voucher is not a valid managed S shape")
	}
	if res.Event.EventID != "seckill.reservation:"+res.Voucher || res.Event.TransportVersion != seckill.TransportRocketMQ || res.Event.PolicyVersion != seckill.PolicyPromotionDeadline {
		t.Fatalf("event identity=%+v", res.Event)
	}
	if res.Event.AllocationID != p.AllocationID || res.Event.PromotionVersion != 1 || res.Event.DiscountDeadlineMs != p.EndAtMs || res.Event.OrdinaryPriceCent != p.OrdinaryPriceCent {
		t.Fatalf("frozen policy2 fields=%+v", res.Event)
	}
	// Index maps the voucher to the activity via one exact HGET.
	activity, found, err := seckill.ManagedVoucherActivity(ctx, rdb, res.Voucher)
	if err != nil || !found || activity != 7801 {
		t.Fatalf("index activity=%d found=%v err=%v", activity, found, err)
	}
	// Pending raw is the exact immutable event and decodes losslessly.
	raw, err := rdb.HGet(ctx, seckill.PendingKey(7801), res.Voucher).Result()
	if err != nil {
		t.Fatal(err)
	}
	var decoded seckill.OrderEvent
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil || decoded != res.Event {
		t.Fatalf("pending raw=%s err=%v", raw, err)
	}
	if _, err := store.DecodeOrderEvent([]byte(raw)); err != nil {
		t.Fatalf("strict decode: %v", err)
	}
	if got := rdb.Get(ctx, seckill.StockKey(7801)).Val(); got != "2" {
		t.Fatalf("stock=%q", got)
	}
	if got := rdb.HGet(ctx, seckill.BuyerKey(7801), "920001").Val(); got != res.Voucher {
		t.Fatalf("buyer mark=%q", got)
	}
	// The per-prefix sequence carries a 48h TTL.
	ttl := mr.TTL(seckill.VoucherSeqKey(wantPrefix))
	if ttl <= 0 || ttl > 48*time.Hour || ttl < 47*time.Hour {
		t.Fatalf("sequence ttl=%v", ttl)
	}
	// The non-expiring floor remembers the last used second.
	if got := rdb.Get(ctx, seckill.VoucherTimeFloorKey()).Val(); got != strconv.FormatInt(now.Unix(), 10) {
		t.Fatalf("floor=%q", got)
	}
}

func TestTask9aManagedReserveDuplicateAndSoldOutPrecedeMutation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	rdb, _ := newManagedClockRedis(t, now)
	ctx := context.Background()
	activateManagedFixture(t, rdb, 7802, now, 1)
	first, code, err := seckill.ReserveManaged(ctx, rdb, 7802, 920002)
	if err != nil || code != seckill.ReserveOK {
		t.Fatalf("first code=%d err=%v", code, err)
	}
	before := snapshotKeys(t, rdb, 7802, first.Voucher)
	_, code, err = seckill.ReserveManaged(ctx, rdb, 7802, 920002)
	if err != nil || code != seckill.ReserveDuplicate {
		t.Fatalf("duplicate code=%d err=%v", code, err)
	}
	if got := snapshotKeys(t, rdb, 7802, first.Voucher); got != before {
		t.Fatalf("duplicate mutated state:\n%s\n%s", before, got)
	}
	// A different buyer sees sold out (stock exhausted), still without mutation.
	_, code, err = seckill.ReserveManaged(ctx, rdb, 7802, 920003)
	if err != nil || code != seckill.ReserveSoldOut {
		t.Fatalf("soldout code=%d err=%v", code, err)
	}
	if got := snapshotKeys(t, rdb, 7802, first.Voucher); got != before {
		t.Fatal("sold out mutated state")
	}
}

func TestTask9aManagedReserveRejectsCorruptAndExhaustedWithoutMutation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	rdb, _ := newManagedClockRedis(t, now)
	ctx := context.Background()
	activateManagedFixture(t, rdb, 7803, now, 5)
	prefix := "S" + now.UTC().Format("20060102150405")

	// Wrong-typed index key is corrupt before any stock/buyer/pending write.
	if err := rdb.Set(ctx, seckill.VoucherIndexKey(prefix), "x", 0).Err(); err != nil {
		t.Fatal(err)
	}
	before := snapshotKeys(t, rdb, 7803, "")
	_, code, err := seckill.ReserveManaged(ctx, rdb, 7803, 920010)
	if !errors.Is(err, seckill.ErrCorruptState) || code != seckill.ReserveCorrupt {
		t.Fatalf("corrupt index code=%d err=%v", code, err)
	}
	if got := snapshotKeys(t, rdb, 7803, ""); got != before {
		t.Fatal("corrupt index mutated state")
	}
	if err := rdb.Del(ctx, seckill.VoucherIndexKey(prefix)).Err(); err != nil {
		t.Fatal(err)
	}
	// Wrong-typed floor key is corrupt.
	if err := rdb.HSet(ctx, seckill.VoucherTimeFloorKey(), "x", "1").Err(); err != nil {
		t.Fatal(err)
	}
	before = snapshotKeys(t, rdb, 7803, "")
	if _, code, err := seckill.ReserveManaged(ctx, rdb, 7803, 920010); !errors.Is(err, seckill.ErrCorruptState) || code != seckill.ReserveCorrupt {
		t.Fatalf("corrupt floor code=%d err=%v", code, err)
	}
	if got := snapshotKeys(t, rdb, 7803, ""); got != before {
		t.Fatal("corrupt floor mutated state")
	}
	if err := rdb.Del(ctx, seckill.VoucherTimeFloorKey()).Err(); err != nil {
		t.Fatal(err)
	}
	// Exhaustion at the sequence ceiling fails before any mutation.
	if err := rdb.Set(ctx, seckill.VoucherSeqKey(prefix), 999999, 0).Err(); err != nil {
		t.Fatal(err)
	}
	before = snapshotKeys(t, rdb, 7803, "")
	if _, code, err := seckill.ReserveManaged(ctx, rdb, 7803, 920010); err != nil || code != seckill.ReserveExhausted {
		t.Fatalf("exhausted code=%d err=%v", code, err)
	}
	if got := snapshotKeys(t, rdb, 7803, ""); got != before {
		t.Fatal("exhaustion mutated state")
	}
}

func TestTask9aManagedReserveFloorRejectsRollbackAndExpiredSequence(t *testing.T) {
	base := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	rdb, mr := newManagedClockRedis(t, base)
	ctx := context.Background()
	activateManagedFixture(t, rdb, 7804, base, 5)
	res, code, err := seckill.ReserveManaged(ctx, rdb, 7804, 920020)
	if err != nil || code != seckill.ReserveOK {
		t.Fatalf("reserve code=%d err=%v", code, err)
	}
	prefix := "S" + base.Format("20060102150405")
	// Clock rollback to an earlier second is refused without mutation.
	before := snapshotKeys(t, rdb, 7804, res.Voucher)
	mr.SetTime(base.Add(-time.Second))
	if _, code, err := seckill.ReserveManaged(ctx, rdb, 7804, 920021); !errors.Is(err, seckill.ErrCorruptState) || code != seckill.ReserveClockUnsafe {
		t.Fatalf("rollback code=%d err=%v", code, err)
	}
	if got := snapshotKeys(t, rdb, 7804, res.Voucher); got != before {
		t.Fatal("clock rollback mutated state")
	}
	// Simulate the 48h sequence expiring while the floor still names this second:
	// restarting at 1 could reuse a live voucher.
	if err := rdb.Del(ctx, seckill.VoucherSeqKey(prefix)).Err(); err != nil {
		t.Fatal(err)
	}
	mr.SetTime(base)
	before = snapshotKeys(t, rdb, 7804, res.Voucher)
	if _, code, err := seckill.ReserveManaged(ctx, rdb, 7804, 920022); !errors.Is(err, seckill.ErrCorruptState) || code != seckill.ReserveClockUnsafe {
		t.Fatalf("expired seq code=%d err=%v", code, err)
	}
	if got := snapshotKeys(t, rdb, 7804, res.Voucher); got != before {
		t.Fatal("expired sequence reuse mutated state")
	}
	// A later second starts normally at 1.
	mr.SetTime(base.Add(time.Second))
	res2, code, err := seckill.ReserveManaged(ctx, rdb, 7804, 920023)
	if err != nil || code != seckill.ReserveOK || !strings.HasSuffix(res2.Voucher, "000001") {
		t.Fatalf("next second code=%d voucher=%q err=%v", code, res2.Voucher, err)
	}
}

func TestTask9aManagedReserveWindowAndGate(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	rdb, mr := newManagedClockRedis(t, now)
	ctx := context.Background()
	p := activateManagedFixture(t, rdb, 7805, now, 5)
	// A stopped gate refuses before any mutation.
	stopAt := now.Add(time.Minute).UnixMilli()
	if gate, err := seckill.StopManagedGate(ctx, rdb, 7805, 1, 2, stopAt, "0123456789abcdef0123456789abcdef"); err != nil || gate != seckill.StopGateClosed {
		t.Fatalf("stop gate=%v err=%v", gate, err)
	}
	before := snapshotKeys(t, rdb, 7805, "")
	if _, code, err := seckill.ReserveManaged(ctx, rdb, 7805, 920030); err != nil || code != seckill.ReserveNotOpen {
		t.Fatalf("stopped code=%d err=%v", code, err)
	}
	if got := snapshotKeys(t, rdb, 7805, ""); got != before {
		t.Fatal("stopped gate mutated state")
	}
	// Before start is also not open.
	activateManagedFixture(t, rdb, 7806, now.Add(2*time.Hour), 5)
	mr.SetTime(now)
	if _, code, err := seckill.ReserveManaged(ctx, rdb, 7806, 920031); err != nil || code != seckill.ReserveNotOpen {
		t.Fatalf("pre-start code=%d err=%v", code, err)
	}
	// Preparing (status 1) never admits.
	p2 := seckill.ManagedPrepare{
		ActivityID: 7807, GoodsID: 9113, PriceCent: 90, ItemType: 1,
		StartAtMs: now.Add(-time.Minute).UnixMilli(), EndAtMs: now.Add(time.Hour).UnixMilli(),
		AllocationID: 8807, AllocationSource: "finite_goods", Total: 5,
		PromotionVersion: 1, OrdinaryPriceCent: 100, EffectiveDeadlineMs: now.Add(time.Hour).UnixMilli(),
	}
	if _, err := seckill.PrepareManaged(ctx, rdb, p2); err != nil {
		t.Fatal(err)
	}
	if _, code, err := seckill.ReserveManaged(ctx, rdb, 7807, 920032); err != nil || code != seckill.ReserveNotOpen {
		t.Fatalf("preparing code=%d err=%v", code, err)
	}
	_ = p
}

func TestTask9aManagedVoucherValidationAndIndexType(t *testing.T) {
	for _, v := range []string{"S20261231235959000001", "S20240229000000000001"} {
		if !seckill.ValidManagedVoucher(v) {
			t.Fatalf("%q should be valid", v)
		}
	}
	for _, v := range []string{"M20261128000000000001", "S20261128000000000000", "S2026112800000000000", "S20261328000000000001", "S2026112800000000000"} {
		if seckill.ValidManagedVoucher(v) {
			t.Fatalf("%q should be invalid", v)
		}
	}
	if seckill.ValidManagedVoucher("S202611280000001000000") {
		t.Fatal("over-long voucher accepted")
	}
	if !seckill.ValidSeckillVoucher("M20261128000000000001") || !seckill.ValidSeckillVoucher("S20261128000000000001") {
		t.Fatal("combined validator rejected a valid shape")
	}
	rdb, _ := newManagedClockRedis(t, time.Now().UTC())
	ctx := context.Background()
	if _, found, err := seckill.ManagedVoucherActivity(ctx, rdb, "S20261128000000000001"); err != nil || found {
		t.Fatalf("missing index found=%v err=%v", found, err)
	}
	if err := rdb.Set(ctx, seckill.VoucherIndexKey("S20261128000000"), "x", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := seckill.ManagedVoucherActivity(ctx, rdb, "S20261128000000000001"); !errors.Is(err, seckill.ErrCorruptState) {
		t.Fatalf("wrong index type err=%v", err)
	}
}

// snapshotKeys serializes the activity keys relevant to a zero-mutation check.
func snapshotKeys(t *testing.T, rdb *redis.Client, activity uint64, voucher string) string {
	t.Helper()
	ctx := context.Background()
	var b strings.Builder
	for _, key := range []string{seckill.StockKey(activity), seckill.BuyerKey(activity), seckill.PendingKey(activity), seckill.VoucherTimeFloorKey()} {
		b.WriteString(snapshotKey(t, rdb, key))
	}
	// The derived seq/index keys are always part of the state even when no voucher
	// was minted; the prefix comes from the same Redis TIME the Lua uses.
	prefix := voucher
	if prefix == "" {
		now, err := rdb.Time(ctx).Result()
		if err != nil {
			t.Fatal(err)
		}
		prefix = "S" + now.UTC().Format("20060102150405")
	} else {
		prefix = prefix[:15]
	}
	for _, key := range []string{seckill.VoucherSeqKey(prefix), seckill.VoucherIndexKey(prefix)} {
		b.WriteString(snapshotKey(t, rdb, key))
	}
	return b.String()
}

func snapshotKey(t *testing.T, rdb *redis.Client, key string) string {
	t.Helper()
	ctx := context.Background()
	var b strings.Builder
	typ, err := rdb.Type(ctx, key).Result()
	if err != nil {
		t.Fatal(err)
	}
	b.WriteString(key + "=" + typ + ";")
	switch typ {
	case "string":
		b.WriteString(rdb.Get(ctx, key).Val())
	case "hash":
		values, err := rdb.HGetAll(ctx, key).Result()
		if err != nil {
			t.Fatal(err)
		}
		keys := make([]string, 0, len(values))
		for k := range values {
			keys = append(keys, k)
		}
		for _, k := range sortedStrings(keys) {
			b.WriteString(k + "=" + values[k] + ",")
		}
	}
	b.WriteString("\n")
	return b.String()
}

func sortedStrings(in []string) []string {
	out := append([]string(nil), in...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// TestTask9aRealRedisManagedReserveProbe exercises the real Lua runtime on the
// owner-verified private endpoint. Keys are unique to this run; only those exact
// keys are removed (never SCAN/FLUSH).
func TestTask9aRealRedisManagedReserveProbe(t *testing.T) {
	addr := os.Getenv("R4_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("R4_TEST_REDIS_ADDR not set (opt-in real Redis probe)")
	}
	host, portText, err := net.SplitHostPort(addr)
	if err != nil || (host != "127.0.0.1" && host != "::1" && host != "localhost") {
		t.Fatalf("R4_TEST_REDIS_ADDR must be a loopback host:port")
	}
	if port, err := strconv.Atoi(portText); err != nil || port < 20000 || port > 65535 {
		t.Fatalf("R4_TEST_REDIS_ADDR must use a high private port (>=20000)")
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr, DialTimeout: 2 * time.Second})
	defer rdb.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	marker, err := rdb.Get(ctx, "r4:verification:owner").Result()
	if err != nil || marker == "" {
		t.Fatalf("private Redis ownership marker missing: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	// Save the pre-existing floor so the probe can restore it exactly instead of
	// leaving the global last-second fence wedged for later reservations.
	floorKey := seckill.VoucherTimeFloorKey()
	floorBefore, floorErr := rdb.Get(ctx, floorKey).Result()
	floorExisted := floorErr == nil
	if floorErr != nil && !errors.Is(floorErr, redis.Nil) {
		t.Fatal(floorErr)
	}
	activity := uint64(900000000000 + time.Now().UnixNano()%1000000000)
	p := seckill.ManagedPrepare{
		ActivityID: activity, GoodsID: 9113, PriceCent: 90, ItemType: 1,
		StartAtMs: now.Add(-time.Minute).UnixMilli(), EndAtMs: now.Add(time.Hour).UnixMilli(),
		AllocationID: activity + 1, AllocationSource: "finite_goods", Total: 2,
		PromotionVersion: 1, OrdinaryPriceCent: 100, EffectiveDeadlineMs: now.Add(time.Hour).UnixMilli(),
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		keys := []string{seckill.StockKey(activity), seckill.BuyerKey(activity), seckill.MetaKey(activity), seckill.PendingKey(activity)}
		rdb.Del(cleanupCtx, keys...)
	})
	if _, err := seckill.PrepareManaged(ctx, rdb, p); err != nil {
		t.Fatal(err)
	}
	if activated, err := seckill.ActivateManaged(ctx, rdb, activity, 1); err != nil || !activated {
		t.Fatalf("real activate=%v err=%v", activated, err)
	}
	res, code, err := seckill.ReserveManaged(ctx, rdb, activity, 920099)
	if err != nil || code != seckill.ReserveOK {
		t.Fatalf("real managed reserve code=%d err=%v", code, err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rdb.Del(cleanupCtx, seckill.VoucherSeqKey(res.Voucher[:15]), seckill.VoucherIndexKey(res.Voucher[:15]))
		// Restore the floor exactly: remove it if it did not exist, otherwise put
		// the prior value back so this probe cannot wedge later same-second minting.
		if floorExisted {
			rdb.Set(cleanupCtx, floorKey, floorBefore, 0)
		} else {
			rdb.Del(cleanupCtx, floorKey)
		}
	})
	if !seckill.ValidManagedVoucher(res.Voucher) || res.Remain != 1 {
		t.Fatalf("real voucher=%q remain=%d", res.Voucher, res.Remain)
	}
	if mapped, found, err := seckill.ManagedVoucherActivity(ctx, rdb, res.Voucher); err != nil || !found || mapped != activity {
		t.Fatalf("real index mapped=%d found=%v err=%v", mapped, found, err)
	}
	if ttl := rdb.TTL(ctx, seckill.VoucherSeqKey(res.Voucher[:15])).Val(); ttl <= 47*time.Hour || ttl > 48*time.Hour {
		t.Fatalf("real sequence ttl=%v", ttl)
	}
	t.Log("REAL_MANAGED_RESERVE_DONE utc_prefix_verified=true ttl_verified=true index_verified=true")
}

// TestTask9aFix1MintingCalendarAndExactEdges table-drives real ReserveManaged
// minting across leap-day, month-end and cross-day UTC boundaries, asserting the
// prefix and created_ms are the exact UTC rendering of the Redis TIME sample.
func TestTask9aFix1MintingCalendarAndExactEdges(t *testing.T) {
	cases := []struct {
		name string
		now  time.Time
	}{
		{"leap_day_2024_02_29", time.Date(2024, 2, 29, 12, 0, 0, 0, time.UTC)},
		{"leap_month_end_23_59_59", time.Date(2024, 2, 29, 23, 59, 59, 0, time.UTC)},
		{"leap_march_01_00_00_00", time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)},
		{"nonleap_feb_28_23_59_59", time.Date(2025, 2, 28, 23, 59, 59, 0, time.UTC)},
		{"nonleap_mar_01_00_00_00", time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)},
		{"year_end_23_59_59", time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)},
		{"new_year_00_00_00", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			activity := uint64(7900 + i)
			rdb, _ := newManagedClockRedis(t, tc.now)
			activateManagedFixture(t, rdb, activity, tc.now, 3)
			res, code, err := seckill.ReserveManaged(context.Background(), rdb, activity, 920500+uint64(i))
			if err != nil || code != seckill.ReserveOK {
				t.Fatalf("code=%d err=%v", code, err)
			}
			wantPrefix := "S" + tc.now.UTC().Format("20060102150405")
			if res.Voucher[:15] != wantPrefix || res.Voucher[15:] != "000001" {
				t.Fatalf("voucher=%q want %q", res.Voucher, wantPrefix)
			}
			if res.Event.CreatedAtMs != tc.now.UnixMilli() {
				t.Fatalf("created_ms=%d want %d", res.Event.CreatedAtMs, tc.now.UnixMilli())
			}
			if _, err := store.DecodeOrderEvent([]byte(mustEventJSON(t, res.Event))); err != nil {
				t.Fatalf("store decode round-trip: %v", err)
			}
		})
	}
}

// TestTask9aFix1MintingExactNumericCeilings proves maxExact IDs and max-cent
// amounts round-trip through the manual decimal JSON into the strict decoder.
func TestTask9aFix1MintingExactNumericCeilings(t *testing.T) {
	now := time.Date(2027, 5, 6, 7, 8, 9, 0, time.UTC)
	rdb, _ := newManagedClockRedis(t, now)
	ctx := context.Background()
	const maxExact = uint64(1<<53 - 1)
	const maxCent = int64(99999999999999)
	activity := uint64(7950)
	p := seckill.ManagedPrepare{
		ActivityID: activity, GoodsID: maxExact, PriceCent: maxCent, FaceCent: maxCent - 1, BonusCent: 1, ItemType: 2,
		StartAtMs: now.Add(-time.Minute).UnixMilli(), EndAtMs: now.Add(time.Hour).UnixMilli(),
		AllocationID: maxExact, AllocationSource: "unlimited", Total: 2,
		PromotionVersion: 1, OrdinaryPriceCent: maxCent, EffectiveDeadlineMs: now.Add(time.Hour).UnixMilli(),
	}
	if _, err := seckill.PrepareManaged(ctx, rdb, p); err != nil {
		t.Fatal(err)
	}
	if activated, err := seckill.ActivateManaged(ctx, rdb, activity, 1); err != nil || !activated {
		t.Fatalf("activate=%v err=%v", activated, err)
	}
	res, code, err := seckill.ReserveManaged(ctx, rdb, activity, maxExact)
	if err != nil || code != seckill.ReserveOK {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if res.Event.GoodsID != maxExact || res.Event.TenantID != maxExact || res.Event.AllocationID != maxExact ||
		res.Event.PriceCent != maxCent || res.Event.OrdinaryPriceCent != maxCent || res.Event.FaceCent != maxCent-1 || res.Event.BonusCent != 1 {
		t.Fatalf("event lost exact fields: %+v", res.Event)
	}
	raw := mustEventJSON(t, res.Event)
	if !strings.Contains(raw, `"goods_id":9007199254740991`) || !strings.Contains(raw, `"price_cent":99999999999999`) {
		t.Fatalf("raw not exact decimal: %s", raw)
	}
	decoded, err := store.DecodeOrderEvent([]byte(raw))
	if err != nil || decoded != res.Event {
		t.Fatalf("store decode=%+v err=%v", decoded, err)
	}
}

// TestTask9aFix1WrongTypedSeqZeroMutation proves a hash-typed seq key for the
// current prefix is corrupt before any stock/buyer/pending/index mutation.
func TestTask9aFix1WrongTypedSeqZeroMutation(t *testing.T) {
	now := time.Date(2027, 6, 7, 8, 9, 10, 0, time.UTC)
	rdb, _ := newManagedClockRedis(t, now)
	ctx := context.Background()
	activateManagedFixture(t, rdb, 7960, now, 3)
	prefix := "S" + now.UTC().Format("20060102150405")
	if err := rdb.HSet(ctx, seckill.VoucherSeqKey(prefix), "x", "1").Err(); err != nil {
		t.Fatal(err)
	}
	before := snapshotKeys(t, rdb, 7960, "")
	if _, code, err := seckill.ReserveManaged(ctx, rdb, 7960, 920600); !errors.Is(err, seckill.ErrCorruptState) || code != seckill.ReserveCorrupt {
		t.Fatalf("wrong seq type code=%d err=%v", code, err)
	}
	if got := snapshotKeys(t, rdb, 7960, ""); got != before {
		t.Fatalf("wrong seq type mutated state:\n%s\n%s", before, got)
	}
}

func mustEventJSON(t *testing.T, ev seckill.OrderEvent) string {
	t.Helper()
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

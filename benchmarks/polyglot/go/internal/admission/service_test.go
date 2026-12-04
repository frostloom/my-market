package admission_test

// RED first: the Go adapter's admission service must implement the shared
// reserve.lua contract exactly — one OK per unit of stock, duplicates and
// replays distinguished, and the tenant's own reservation returned on replay.

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	benchv1 "github.com/frostloom/my-market/benchmarks/polyglot/gen"
	"github.com/frostloom/my-market/benchmarks/polyglot/go/internal/admission"
)

// newFixture seeds an active activity with the given stock and returns the
// service plus the raw Redis client so assertions can read the keys directly.
func newFixture(t *testing.T, activityID uint64, stock int) (*admission.Service, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	ctx := context.Background()
	// The Lua gate reads status/start_at_ms/end_at_ms from the meta hash; only
	// status 2 inside the window admits.
	metaKey := fmt.Sprintf("bench:meta:%d", activityID)
	stockKey := fmt.Sprintf("bench:stock:%d", activityID)
	if err := rdb.HSet(ctx, metaKey, "status", 2, "start_at_ms", 0, "end_at_ms", 1<<62).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.Set(ctx, stockKey, stock, 0).Err(); err != nil {
		t.Fatal(err)
	}

	script, err := os.ReadFile("../../../lua/reserve.lua")
	if err != nil {
		t.Fatalf("read shared lua: %v", err)
	}
	svc, err := admission.New(admission.Config{Redis: rdb, Lua: string(script), Prefix: "bench:"})
	if err != nil {
		t.Fatalf("admission.New: %v", err)
	}
	return svc, rdb
}

func TestReserveGrantsOneUnitAndReportsRemain(t *testing.T) {
	svc, rdb := newFixture(t, 1, 2)
	reply, err := svc.Reserve(context.Background(), &benchv1.ReserveRequest{
		RequestId: "req-1", ActivityId: 1, TenantId: 1001,
	})
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	if reply.GetCode() != benchv1.ReserveCode_RESERVE_OK {
		t.Fatalf("code = %v, want OK", reply.GetCode())
	}
	if reply.GetVoucher() == "" {
		t.Fatal("OK reply has no voucher")
	}
	if reply.GetRemain() != 1 {
		t.Fatalf("remain = %d, want 1", reply.GetRemain())
	}
	if got := rdb.Get(context.Background(), "bench:stock:1").Val(); got != "1" {
		t.Fatalf("redis stock = %q, want 1", got)
	}
}

// TestReserveRejectsDuplicateBuyer proves a second reservation by the same
// tenant returns DUPLICATE rather than minting another voucher or consuming
// stock.
func TestReserveRejectsDuplicateBuyer(t *testing.T) {
	svc, rdb := newFixture(t, 2, 5)
	first, err := svc.Reserve(context.Background(), &benchv1.ReserveRequest{
		RequestId: "req-a", ActivityId: 2, TenantId: 2001,
	})
	if err != nil || first.GetCode() != benchv1.ReserveCode_RESERVE_OK {
		t.Fatalf("first: %v %v", first, err)
	}
	second, err := svc.Reserve(context.Background(), &benchv1.ReserveRequest{
		RequestId: "req-b", ActivityId: 2, TenantId: 2001,
	})
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if second.GetCode() != benchv1.ReserveCode_RESERVE_DUPLICATE {
		t.Fatalf("second code = %v, want DUPLICATE", second.GetCode())
	}
	if second.GetVoucher() != "" {
		t.Fatalf("duplicate reply minted voucher %q", second.GetVoucher())
	}
	if got := rdb.Get(context.Background(), "bench:stock:2").Val(); got != "4" {
		t.Fatalf("duplicate consumed stock: %q", got)
	}
}

// TestReserveReplayReturnsOriginalVoucher proves the same request_id returns the
// original voucher with replayed=true and does not consume stock twice.
func TestReserveReplayReturnsOriginalVoucher(t *testing.T) {
	svc, rdb := newFixture(t, 3, 5)
	first, err := svc.Reserve(context.Background(), &benchv1.ReserveRequest{
		RequestId: "req-same", ActivityId: 3, TenantId: 3001,
	})
	if err != nil || first.GetCode() != benchv1.ReserveCode_RESERVE_OK {
		t.Fatalf("first: %v %v", first, err)
	}
	replay, err := svc.Reserve(context.Background(), &benchv1.ReserveRequest{
		RequestId: "req-same", ActivityId: 3, TenantId: 3001,
	})
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if replay.GetCode() != benchv1.ReserveCode_RESERVE_OK {
		t.Fatalf("replay code = %v, want OK", replay.GetCode())
	}
	if replay.GetVoucher() != first.GetVoucher() {
		t.Fatalf("replay voucher = %q, want %q", replay.GetVoucher(), first.GetVoucher())
	}
	if !replay.GetReplayed() {
		t.Fatal("replay not flagged")
	}
	if got := rdb.Get(context.Background(), "bench:stock:3").Val(); got != "4" {
		t.Fatalf("replay consumed stock: %q", got)
	}
}

func TestReserveSoldOutAndNotOpen(t *testing.T) {
	t.Run("sold_out", func(t *testing.T) {
		svc, _ := newFixture(t, 4, 0)
		reply, err := svc.Reserve(context.Background(), &benchv1.ReserveRequest{
			RequestId: "r", ActivityId: 4, TenantId: 4001,
		})
		if err != nil {
			t.Fatal(err)
		}
		if reply.GetCode() != benchv1.ReserveCode_RESERVE_SOLD_OUT {
			t.Fatalf("code = %v, want SOLD_OUT", reply.GetCode())
		}
	})
	t.Run("not_open", func(t *testing.T) {
		svc, rdb := newFixture(t, 5, 1)
		ctx := context.Background()
		// status 1 = preparing: the gate must refuse before touching stock.
		if err := rdb.HSet(ctx, "bench:meta:5", "status", 1).Err(); err != nil {
			t.Fatal(err)
		}
		reply, err := svc.Reserve(ctx, &benchv1.ReserveRequest{
			RequestId: "r", ActivityId: 5, TenantId: 5001,
		})
		if err != nil {
			t.Fatal(err)
		}
		if reply.GetCode() != benchv1.ReserveCode_RESERVE_NOT_OPEN {
			t.Fatalf("code = %v, want NOT_OPEN", reply.GetCode())
		}
		if got := rdb.Get(ctx, "bench:stock:5").Val(); got != "1" {
			t.Fatalf("refused reserve consumed stock: %q", got)
		}
	})
}

// TestReserveConcurrentNeverOversells is the correctness precondition for the
// lua_admission scenario: with N buyers and one unit of stock, exactly one wins.
func TestReserveConcurrentNeverOversells(t *testing.T) {
	const buyers = 64
	svc, rdb := newFixture(t, 6, 1)

	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[benchv1.ReserveCode]int{}
	for i := 0; i < buyers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			reply, err := svc.Reserve(context.Background(), &benchv1.ReserveRequest{
				RequestId:  fmt.Sprintf("req-%d", i),
				ActivityId: 6,
				TenantId:   uint64(6000 + i),
			})
			if err != nil {
				t.Errorf("reserve %d: %v", i, err)
				return
			}
			mu.Lock()
			codes[reply.GetCode()]++
			mu.Unlock()
		}(i)
	}
	wg.Wait()

	if codes[benchv1.ReserveCode_RESERVE_OK] != 1 {
		t.Fatalf("OK count = %d, want exactly 1; all codes %v", codes[benchv1.ReserveCode_RESERVE_OK], codes)
	}
	if codes[benchv1.ReserveCode_RESERVE_SOLD_OUT] != buyers-1 {
		t.Fatalf("SOLD_OUT count = %d, want %d; all codes %v", codes[benchv1.ReserveCode_RESERVE_SOLD_OUT], buyers-1, codes)
	}
	if got := rdb.Get(context.Background(), "bench:stock:6").Val(); got != "0" {
		t.Fatalf("stock = %q, want 0", got)
	}
}

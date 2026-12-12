package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/frostloom/my-market/gen/go/commerce"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

func timeoutTicket(t *testing.T, s *store.Store, activity uint64, seq int) store.SeckillOrderRow {
	t.Helper()
	row := store.SeckillOrderRow{VoucherNo: fmt.Sprintf("M20261127120000%06d", seq), ActivityID: activity, TenantID: 920700 + uint64(seq), Status: store.SeckillPendingPayment, CreatedAt: time.Now().Add(-16 * time.Minute)}
	if err := s.DB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}
func state(status, reason string) *storetest.FakeOrderState {
	return &storetest.FakeOrderState{StateFn: func(context.Context, *mallv1.GetSeckillOrderStateReq) (*mallv1.SeckillOrderStateReply, error) {
		return &mallv1.SeckillOrderStateReply{Exists: true, Kind: 3, Status: status, ClosedReason: reason}, nil
	}}
}
func assertTimeout(t *testing.T, s *store.Store, row store.SeckillOrderRow, status int8, sold int32, intents int64) {
	t.Helper()
	got, err := s.GetTicket(context.Background(), row.VoucherNo)
	if err != nil || got.Status != status {
		t.Fatalf("ticket=%+v err=%v", got, err)
	}
	var count int64
	if err := s.DB().Table("seckill_outbox").Where("kind=2").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	var counter int32
	if err := s.DB().Table("seckill_activities").Select("sold_stock").Where("id=?", row.ActivityID).Scan(&counter).Error; err != nil {
		t.Fatal(err)
	}
	if count != intents || counter != sold {
		t.Fatalf("intents=%d sold=%d", count, counter)
	}
}
func TestTimeoutSweepAndSyncAtomicOnce(t *testing.T) {
	for _, syncFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(syncFirst), func(t *testing.T) {
			s, _, _ := storetest.New(t)
			row := timeoutTicket(t, s, storetest.SeedActivity(t, s, 1, 1), 1)
			ctx := context.Background()
			orders := state("closed", "timeout")
			sweep := func() (int, error) { return s.CloseTimedOutSeckill(ctx, orders, time.Now(), 100) }
			sync := func() (int, error) { return s.SyncTicketStates(ctx, orders, time.Now(), 100) }
			first, second := sweep, sync
			if syncFirst {
				first, second = sync, sweep
			}
			if n, err := first(); err != nil || n != 1 {
				t.Fatalf("first=%d %v", n, err)
			}
			for _, run := range []func() (int, error){second, first} {
				if n, err := run(); err != nil || n != 0 {
					t.Fatalf("repeat=%d %v", n, err)
				}
			}
			assertTimeout(t, s, row, store.SeckillTimeout, 0, 1)
			if n, err := s.CountPendingOutbox(ctx, row.ActivityID); err != nil || n != 1 {
				t.Fatalf("numeric activity JSON count=%d %v", n, err)
			}
		})
	}
}
func TestTimeoutSweepDefersAuthorityMissingNotExpiredAndPaid(t *testing.T) {
	for _, kind := range []string{"missing", "young", "paid", "wrongkind", "rpc"} {
		t.Run(kind, func(t *testing.T) {
			s, _, _ := storetest.New(t)
			row := timeoutTicket(t, s, storetest.SeedActivity(t, s, 1, 1), 1)
			orders := state("created", "")
			expires := 0
			orders.ExpireFn = func(ctx context.Context, _ *mallv1.ExpireSeckillOrderReq) (*mallv1.ExpireSeckillOrderReply, error) {
				expires++
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("RPC unbounded")
				}
				return &mallv1.ExpireSeckillOrderReply{Status: "created"}, nil
			}
			if kind == "paid" {
				orders = state("paid", "")
				orders.ExpireFn = func(context.Context, *mallv1.ExpireSeckillOrderReq) (*mallv1.ExpireSeckillOrderReply, error) {
					return &mallv1.ExpireSeckillOrderReply{Status: "paid"}, nil
				}
			}
			if kind == "missing" || kind == "wrongkind" || kind == "rpc" {
				orders.StateFn = func(ctx context.Context, _ *mallv1.GetSeckillOrderStateReq) (*mallv1.SeckillOrderStateReply, error) {
					if _, ok := ctx.Deadline(); !ok {
						t.Fatal("RPC unbounded")
					}
					if kind == "rpc" {
						return nil, errors.New("authority down")
					}
					return &mallv1.SeckillOrderStateReply{Exists: kind != "missing", Kind: 1}, nil
				}
			}
			n, err := s.CloseTimedOutSeckill(context.Background(), orders, time.Now(), 100)
			if n != 0 || ((kind == "wrongkind" || kind == "rpc") != (err != nil)) {
				t.Fatalf("n=%d err=%v", n, err)
			}
			assertTimeout(t, s, row, store.SeckillPendingPayment, 1, 0)
			if kind == "missing" && expires != 0 {
				t.Fatal("missing remote expired")
			}
			if kind == "paid" {
				if n, err := s.SyncTicketStates(context.Background(), orders, time.Now(), 100); err != nil || n != 1 {
					t.Fatal(n, err)
				}
				assertTimeout(t, s, row, store.SeckillPaid, 1, 0)
			}
		})
	}
}
func TestSyncMapsAllTerminalStatesAndNeverRegressesPaid(t *testing.T) {
	for _, tc := range []struct {
		status, reason string
		want           int8
	}{{"paid", "", 3}, {"fulfilled", "", 4}, {"closed", "timeout", 5}, {"closed", "user", 6}, {"refunded", "", 6}} {
		t.Run(tc.status+tc.reason, func(t *testing.T) {
			s, _, _ := storetest.New(t)
			row := timeoutTicket(t, s, storetest.SeedActivity(t, s, 1, 1), 1)
			if n, err := s.SyncTicketStates(context.Background(), state(tc.status, tc.reason), time.Now(), 100); err != nil || n != 1 {
				t.Fatal(n, err)
			}
			sold, intents := int32(1), int64(0)
			if tc.want == 5 {
				sold, intents = 0, 1
			}
			assertTimeout(t, s, row, tc.want, sold, intents)
			if n, err := s.SyncTicketStates(context.Background(), state("created", ""), time.Now(), 100); err != nil || n != 0 {
				t.Fatal(n, err)
			}
			assertTimeout(t, s, row, tc.want, sold, intents)
		})
	}
}
func TestSyncFulfilledRefundBecomesCancelledWithoutRestock(t *testing.T) {
	s, _, _ := storetest.New(t)
	row := timeoutTicket(t, s, storetest.SeedActivity(t, s, 1, 1), 1)
	if err := s.DB().Model(&store.SeckillOrderRow{}).Where("id=?", row.ID).Update("status", store.SeckillFulfilled).Error; err != nil {
		t.Fatal(err)
	}
	expires := 0
	orders := state("refunded", "")
	orders.ExpireFn = func(context.Context, *mallv1.ExpireSeckillOrderReq) (*mallv1.ExpireSeckillOrderReply, error) {
		expires++
		return nil, errors.New("refund must not call expiry")
	}
	if n, err := s.SyncTicketStates(context.Background(), orders, time.Now(), 100); err != nil || n != 1 {
		t.Fatal("fulfilled refund not synchronized", n, err)
	}
	assertTimeout(t, s, row, store.SeckillCancelled, 1, 0)
	if expires != 0 {
		t.Fatal("refund incorrectly attempted stock expiry")
	}
	if n, err := s.SyncTicketStates(context.Background(), state("created", ""), time.Now(), 100); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	assertTimeout(t, s, row, store.SeckillCancelled, 1, 0)
}

func TestSyncUnchangedFulfilledScanReachesLaterRefund(t *testing.T) {
	s, _, _ := storetest.New(t)
	id := storetest.SeedActivity(t, s, 101, 101)
	var last store.SeckillOrderRow
	for i := 1; i <= 101; i++ {
		last = timeoutTicket(t, s, id, i)
	}
	if err := s.DB().Model(&store.SeckillOrderRow{}).Where("activity_id=?", id).Update("status", store.SeckillFulfilled).Error; err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	orders := &storetest.FakeOrderState{StateFn: func(_ context.Context, req *mallv1.GetSeckillOrderStateReq) (*mallv1.SeckillOrderStateReply, error) {
		seen[req.OrderNo]++
		status := "fulfilled"
		if req.OrderNo == last.VoucherNo {
			status = "refunded"
		}
		return &mallv1.SeckillOrderStateReply{Exists: true, Kind: 3, Status: status}, nil
	}}
	if n, err := s.SyncTicketStates(context.Background(), orders, time.Now(), 100); err != nil || n != 0 {
		t.Fatal("unchanged fulfilled batch", n, err)
	}
	if len(seen) != 100 {
		t.Fatal("fulfilled tickets absent from bounded scan", len(seen))
	}
	if n, err := s.SyncTicketStates(context.Background(), orders, time.Now(), 100); err != nil || n != 1 {
		t.Fatal("later refund starved", n, err)
	}
	assertTimeout(t, s, last, store.SeckillCancelled, 101, 0)
	if seen[last.VoucherNo] != 1 {
		t.Fatal("later refund not queried exactly once")
	}
}

func TestSyncFulfilledCannotRegressOrAuthorizeTimeout(t *testing.T) {
	for _, authority := range []string{"created", "paid", "closed"} {
		t.Run(authority, func(t *testing.T) {
			s, _, _ := storetest.New(t)
			row := timeoutTicket(t, s, storetest.SeedActivity(t, s, 1, 1), 1)
			if err := s.DB().Model(&store.SeckillOrderRow{}).Where("id=?", row.ID).Update("status", store.SeckillFulfilled).Error; err != nil {
				t.Fatal(err)
			}
			orders := state(authority, "timeout")
			expires := 0
			orders.ExpireFn = func(context.Context, *mallv1.ExpireSeckillOrderReq) (*mallv1.ExpireSeckillOrderReply, error) {
				expires++
				return &mallv1.ExpireSeckillOrderReply{Expired: true, Status: "closed", ClosedReason: "timeout"}, nil
			}
			n, err := s.SyncTicketStates(context.Background(), orders, time.Now(), 100)
			if n != 0 || (err != nil) != (authority == "closed") || expires != 0 {
				t.Fatal("fulfilled state regressed or expired", n, err, expires)
			}
			assertTimeout(t, s, row, store.SeckillFulfilled, 1, 0)
		})
	}
}

func TestTimeoutSweepSQLFailureRollsBack(t *testing.T) {
	for _, failure := range []string{"counter", "outbox", "sync-counter", "sync-outbox"} {
		t.Run(failure, func(t *testing.T) {
			s, _, _ := storetest.New(t)
			row := timeoutTicket(t, s, storetest.SeedActivity(t, s, 1, 1), 1)
			table := "seckill_outbox"
			if failure == "counter" || failure == "sync-counter" {
				table = "seckill_activities"
			}
			if err := s.DB().Exec("CREATE TRIGGER task7_fail BEFORE UPDATE ON " + table + " FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='task7 injected'").Error; err != nil {
				t.Fatal(err)
			}
			if failure == "outbox" || failure == "sync-outbox" {
				if err := s.DB().Exec("DROP TRIGGER task7_fail").Error; err != nil {
					t.Fatal(err)
				}
				if err := s.DB().Exec("CREATE TRIGGER task7_fail BEFORE INSERT ON seckill_outbox FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='task7 injected'").Error; err != nil {
					t.Fatal(err)
				}
			}
			run := func() (int, error) {
				if failure == "sync-counter" || failure == "sync-outbox" {
					return s.SyncTicketStates(context.Background(), state("closed", "timeout"), time.Now(), 100)
				}
				return s.CloseTimedOutSeckill(context.Background(), state("created", ""), time.Now(), 100)
			}
			if n, err := run(); err == nil || n != 0 {
				t.Fatal(n, err)
			}
			assertTimeout(t, s, row, store.SeckillPendingPayment, 1, 0)
		})
	}
}
func TestTicketScansProgressBeyond100Unchanged(t *testing.T) {
	for _, syncScan := range []bool{false, true} {
		t.Run(fmt.Sprint(syncScan), func(t *testing.T) {
			s, _, _ := storetest.New(t)
			id := storetest.SeedActivity(t, s, 101, 101)
			var last store.SeckillOrderRow
			for i := 1; i <= 101; i++ {
				last = timeoutTicket(t, s, id, i)
			}
			orders := state("created", "")
			orders.StateFn = func(_ context.Context, req *mallv1.GetSeckillOrderStateReq) (*mallv1.SeckillOrderStateReply, error) {
				status := "created"
				if syncScan && req.OrderNo == last.VoucherNo {
					status = "paid"
				}
				return &mallv1.SeckillOrderStateReply{Exists: true, Kind: 3, Status: status}, nil
			}
			orders.ExpireFn = func(_ context.Context, req *mallv1.ExpireSeckillOrderReq) (*mallv1.ExpireSeckillOrderReply, error) {
				return &mallv1.ExpireSeckillOrderReply{Expired: req.OrderNo == last.VoucherNo, Status: "closed", ClosedReason: "timeout"}, nil
			}
			run := func() (int, error) {
				if syncScan {
					return s.SyncTicketStates(context.Background(), orders, time.Now(), 100)
				}
				return s.CloseTimedOutSeckill(context.Background(), orders, time.Now(), 100)
			}
			if n, err := run(); err != nil || n != 0 {
				t.Fatal(n, err)
			}
			if n, err := run(); err != nil || n != 1 {
				t.Fatal("starved", n, err)
			}
		})
	}
}
func TestSyncTimeoutCannotBypassAuthorityDeadline(t *testing.T) {
	s, _, _ := storetest.New(t)
	row := timeoutTicket(t, s, storetest.SeedActivity(t, s, 1, 1), 1)
	orders := state("closed", "timeout")
	orders.ExpireFn = func(context.Context, *mallv1.ExpireSeckillOrderReq) (*mallv1.ExpireSeckillOrderReply, error) {
		return &mallv1.ExpireSeckillOrderReply{Status: "closed", ClosedReason: "timeout"}, nil
	}
	if n, err := s.SyncTicketStates(context.Background(), orders, time.Now(), 100); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	assertTimeout(t, s, row, store.SeckillPendingPayment, 1, 0)
}

func TestTicketScansRejectTypedNilAndCancel(t *testing.T) {
	s, _, _ := storetest.New(t)
	var orders *storetest.FakeOrderState
	if _, err := s.SyncTicketStates(context.Background(), orders, time.Now(), 100); err == nil {
		t.Fatal("typed nil")
	}
	if _, err := s.CloseTimedOutSeckill(context.Background(), orders, time.Now(), 100); err == nil {
		t.Fatal("typed nil")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.CloseTimedOutSeckill(ctx, state("created", ""), time.Now(), 100); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// TestLegacyLoopsReportManagedTicketNotReady proves the legacy sync/timeout
// loops identify a policy2 activity ticket as managed work (typed not-ready, no
// authority call, no state change) while leaving it for the managed loops.
func TestLegacyLoopsReportManagedTicketNotReady(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)
	f := storetest.SeedManagedIntent(t, s, rdb, 9422, 1, 1, 10, 5, 931101, "S20261204120000000002", now)
	// Persist the managed ticket (policy2 activity) so the legacy scan sees it.
	if err := s.DB().Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status,created_at) VALUES (?,?,?,?,?)",
		f.Event.Voucher, f.Activity.ID, f.Event.TenantID, store.SeckillPendingPayment, time.Now().Add(-16*time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	var calls int
	orders := &storetest.FakeOrderState{
		StateFn: func(context.Context, *mallv1.GetSeckillOrderStateReq) (*mallv1.SeckillOrderStateReply, error) {
			calls++
			return &mallv1.SeckillOrderStateReply{Exists: true, Kind: 3, Status: "closed", ClosedReason: "timeout"}, nil
		},
		ExpireFn: func(context.Context, *mallv1.ExpireSeckillOrderReq) (*mallv1.ExpireSeckillOrderReply, error) {
			calls++
			return &mallv1.ExpireSeckillOrderReply{Expired: true, Status: "closed", ClosedReason: "timeout"}, nil
		},
	}
	if n, err := s.SyncTicketStates(ctx, orders, time.Now(), 100); !errors.Is(err, seckill.ErrPolicyNotReady) || n != 0 {
		t.Fatalf("legacy sync over managed ticket = (%d,%v), want typed not-ready", n, err)
	}
	if n, err := s.CloseTimedOutSeckill(ctx, orders, time.Now(), 100); !errors.Is(err, seckill.ErrPolicyNotReady) || n != 0 {
		t.Fatalf("legacy timeout over managed ticket = (%d,%v), want typed not-ready", n, err)
	}
	if calls != 0 {
		t.Fatalf("legacy loops called the authority %d times for a managed ticket", calls)
	}
	got, err := s.GetTicket(ctx, f.Event.Voucher)
	if err != nil || got.Status != store.SeckillPendingPayment {
		t.Fatalf("managed ticket mutated by legacy loops: %+v err=%v", got, err)
	}
}

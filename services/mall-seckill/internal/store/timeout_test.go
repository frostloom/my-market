package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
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

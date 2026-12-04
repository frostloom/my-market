package store_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"google.golang.org/grpc"
	"gorm.io/gorm"
)

// fix3ManagedFixture seeds one managed intent + accepted ticket and returns it.
// A fresh store/schema per case ensures the managed scan cursor actually visits the
// candidate (not an empty tail from a prior case).
func fix3ManagedFixture(t *testing.T, goodsID uint64, tenant uint64, seq int) (storetest.ManagedFixture, *store.Store) {
	t.Helper()
	s, rdb, clean := storetest.New(t)
	t.Cleanup(clean)
	f := storetest.SeedManagedIntent(t, s, rdb, goodsID, 1, 0, 1000, 4, tenant, storetest.ManagedVoucher(seq), time.Now().Add(-2*time.Minute))
	f.AcceptManagedTicket(t, s)
	return f, s
}

// fix3SetLegacyIntent rewrites the voucher's create intent to a full legacy
// (policy0) event with ALL managed metadata cleared, preserving the base nine
// fields and the ticket identity.
func fix3SetLegacyIntent(t *testing.T, s *store.Store, f storetest.ManagedFixture) {
	t.Helper()
	legacy := f.Event
	legacy.PolicyVersion = 0
	legacy.EventID = ""
	legacy.TransportVersion = 0
	legacy.OrdinaryPriceCent = 0
	legacy.DiscountDeadlineMs = 0
	legacy.AllocationID = 0
	legacy.PromotionVersion = 0
	legacy.StartAtMs = 0
	legacy.EndAtMs = 0
	if err := s.DB().Exec("UPDATE seckill_outbox SET payload=? WHERE voucher_no=? AND kind=1", string(mustJSON(t, legacy)), f.Event.Voucher).Error; err != nil {
		t.Fatal(err)
	}
}

// fix3Snapshot captures every invariant the brief says must not change. Ticket
// state is read independently from seckill_orders (NOT from the outbox status);
// outbox status stays a separate field and the lease expiry is included too.
type fix3Snapshot struct {
	status    int8
	raw       string
	lease     string
	leaseTill int64
	gen       uint64
	ticket    store.SeckillOrderRow
	alloc     store.AllocationRow
	sold      int32
	stock     int
	returns   int64
}

// fix3CaptureTicket reads the complete persisted ticket by voucher. Unlike the
// outbox intent (which may legitimately be absent in the missing-intent case),
// every fixture here seeds exactly one ticket, so a missing row is a real failure.
func fix3CaptureTicket(t *testing.T, s *store.Store, voucher string) store.SeckillOrderRow {
	t.Helper()
	var row store.SeckillOrderRow
	err := s.DB().Raw("SELECT id,voucher_no,activity_id,tenant_id,status,created_at,updated_at FROM seckill_orders WHERE voucher_no=?", voucher).
		Row().Scan(&row.ID, &row.VoucherNo, &row.ActivityID, &row.TenantID, &row.Status, &row.CreatedAt, &row.UpdatedAt)
	if err != nil {
		t.Fatalf("read ticket %s: %v", voucher, err)
	}
	return row
}

func fix3Capture(t *testing.T, s *store.Store, f storetest.ManagedFixture) fix3Snapshot {
	t.Helper()
	var status int8
	var raw, lease string
	var leaseTill int64
	var gen uint64
	err := s.DB().Raw("SELECT status,payload,lease_owner,lease_until,generation FROM seckill_outbox WHERE voucher_no=? AND kind=1", f.Event.Voucher).Row().Scan(&status, &raw, &lease, &leaseTill, &gen)
	if err != nil && !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal(err)
	}
	return fix3Snapshot{
		status: status, raw: raw, lease: lease, leaseTill: leaseTill, gen: gen,
		ticket:  fix3CaptureTicket(t, s, f.Event.Voucher),
		alloc:   task6b2bAllocation(t, s, f.Activity.ID),
		sold:    task6b2bSoldStock(t, s, f.Activity.ID),
		stock:   task6b2bGoodsStock(t, s, f.Event.GoodsID),
		returns: task6b2bUnitReturns(t, s, f.Allocation.ID),
	}
}

// TestTask6b2bFix3ManagedLoopsMissingAndLegacyIntentOnOff drives the ACTUAL managed
// Sync/Timeout loops against a managed activity whose ticket has a missing or legacy
// (policy0) intent, with the switch ON and OFF (4 cases). The classifier must error
// (missing→NotReady, legacy→PayloadConflict) with zero authority calls and zero
// mutation when ON; when OFF the loops are a no-op (count 0, zero authority/writes).
func TestTask6b2bFix3ManagedLoopsMissingAndLegacyIntentOnOff(t *testing.T) {
	for _, intent := range []string{"missing", "legacy"} {
		for _, on := range []bool{true, false} {
			name := intent + "/on=" + boolStr(on)
			t.Run(name, func(t *testing.T) {
				f, s := fix3ManagedFixture(t, 9801, 9001, 201)
				if intent == "missing" {
					if err := s.DB().Exec("DELETE FROM seckill_outbox WHERE voucher_no=? AND kind=1", f.Event.Voucher).Error; err != nil {
						t.Fatal(err)
					}
				} else {
					fix3SetLegacyIntent(t, s, f)
				}
				s.SetManagedTasksEnabled(on)
				auth := &countingAuthority{}
				// Run BOTH managed loops, comparing the complete persisted ticket and
				// every other invariant before and after EACH call (not only at the end).
				before := fix3Capture(t, s, f)
				syncN, syncErr := s.SyncManagedTicketStates(context.Background(), auth, time.Now(), 100)
				afterSync := fix3Capture(t, s, f)
				if afterSync != before {
					t.Fatalf("%s: sync mutated state: before=%+v after=%+v", name, before, afterSync)
				}
				timeoutN, timeoutErr := s.CloseManagedTimedOutSeckill(context.Background(), auth, time.Now(), 100)
				afterTimeout := fix3Capture(t, s, f)
				if afterTimeout != afterSync {
					t.Fatalf("%s: timeout mutated state: before=%+v after=%+v", name, afterSync, afterTimeout)
				}
				if auth.stateCalls != 0 || auth.expireCalls != 0 {
					t.Fatalf("%s: managed loops called authority: %d/%d", name, auth.stateCalls, auth.expireCalls)
				}
				if !on {
					// Off: explicit no-op, count 0, no error.
					if syncN != 0 || timeoutN != 0 || syncErr != nil || timeoutErr != nil {
						t.Fatalf("%s: off not no-op: sync=%d/%v timeout=%d/%v", name, syncN, syncErr, timeoutN, timeoutErr)
					}
				} else {
					// On: classifier must surface the typed error for the bad intent.
					wantErr := store.ErrManagedNotReady
					if intent == "legacy" {
						wantErr = store.ErrManagedPayloadConflict
					}
					if syncErr == nil || !errors.Is(syncErr, wantErr) {
						t.Fatalf("%s: sync err=%v want %v", name, syncErr, wantErr)
					}
					if timeoutErr == nil || !errors.Is(timeoutErr, wantErr) {
						t.Fatalf("%s: timeout err=%v want %v", name, timeoutErr, wantErr)
					}
					if syncN != 0 || timeoutN != 0 {
						t.Fatalf("%s: bad-intent loop counted transitions: sync=%d timeout=%d", name, syncN, timeoutN)
					}
				}
				// The ticket must still be the exact accepted row, independently of
				// the outbox status that the snapshot also tracks.
				if got := afterTimeout.ticket; got.VoucherNo != f.Event.Voucher || got.ActivityID != f.Activity.ID ||
					got.TenantID != f.Event.TenantID || got.Status != store.SeckillPendingPayment {
					t.Fatalf("%s: persisted ticket changed: %+v", name, got)
				}
			})
		}
	}
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// TestTask6b2bFix3FulfilledUserCloseStatusOnly proves fulfilled→closed(user) via the
// actual managed sync sets Cancelled with the allocation struct unchanged (version,
// sold=1, reserved=0); a duplicate/stale paid observation does not revive or return.
func TestTask6b2bFix3FulfilledUserCloseStatusOnly(t *testing.T) {
	f, s := fix3ManagedFixture(t, 9802, 9002, 202)
	s.SetManagedTasksEnabled(true)
	task6b2bSyncUntil(t, s, task6b2bState("fulfilled", ""), f.Event.Voucher, store.SeckillFulfilled)
	fulfilled := task6b2bAllocation(t, s, f.Activity.ID)
	if fulfilled.Sold != 1 || fulfilled.Reserved != 0 {
		t.Fatalf("fulfilled settlement=%+v", fulfilled)
	}
	// closed(user) → cancelled, allocation unchanged.
	task6b2bSyncUntil(t, s, task6b2bState("closed", "user"), f.Event.Voucher, store.SeckillCancelled)
	if got := task6b2bTicketStatus(t, s, f.Event.Voucher); got != store.SeckillCancelled {
		t.Fatalf("fulfilled→user-close ticket=%d want cancelled", got)
	}
	if after := task6b2bAllocation(t, s, f.Activity.ID); after != fulfilled {
		t.Fatalf("fulfilled→cancelled moved allocation: %+v vs %+v", after, fulfilled)
	}
	// A stale paid observation must not revive; no counter/stock/return change.
	stockBefore := task6b2bGoodsStock(t, s, f.Event.GoodsID)
	task6b2bSyncUntil(t, s, task6b2bState("paid", ""), f.Event.Voucher, store.SeckillCancelled)
	if got := task6b2bTicketStatus(t, s, f.Event.Voucher); got != store.SeckillCancelled {
		t.Fatalf("stale paid revived cancelled: %d", got)
	}
	if again := task6b2bAllocation(t, s, f.Activity.ID); again != fulfilled {
		t.Fatal("stale paid moved allocation")
	}
	if task6b2bGoodsStock(t, s, f.Event.GoodsID) != stockBefore {
		t.Fatal("stale paid changed goods stock")
	}
	if task6b2bUnitReturns(t, s, f.Activity.ID) != 0 {
		t.Fatal("stale paid wrote a return")
	}
}

// TestTask6b2bFix3CanceledContextAborts proves a caller-canceled context aborts both
// managed loops before any authority call or SQL write (valid managed schema/flag).
func TestTask6b2bFix3CanceledContextAborts(t *testing.T) {
	f, s := fix3ManagedFixture(t, 9803, 9003, 203)
	s.SetManagedTasksEnabled(true)
	before := fix3Capture(t, s, f)
	auth := &countingAuthority{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	syncN, syncErr := s.SyncManagedTicketStates(ctx, auth, time.Now(), 100)
	timeoutN, timeoutErr := s.CloseManagedTimedOutSeckill(ctx, auth, time.Now(), 100)
	if !errors.Is(syncErr, context.Canceled) || !errors.Is(timeoutErr, context.Canceled) {
		t.Fatalf("canceled ctx not surfaced: sync=%v timeout=%v", syncErr, timeoutErr)
	}
	if syncN != 0 || timeoutN != 0 || auth.stateCalls != 0 || auth.expireCalls != 0 {
		t.Fatalf("canceled ctx did work: sync=%d timeout=%d auth=%d/%d", syncN, timeoutN, auth.stateCalls, auth.expireCalls)
	}
	if after := fix3Capture(t, s, f); after != before {
		t.Fatalf("canceled ctx mutated state: %+v vs %+v", after, before)
	}
}

// fix3DropTo10 removes the 14-layout down to a 10-table pre-007 layout: the four
// ordinary message-task tables are dropped, leaving seckill_outbox intact (the old
// outbox dependency the brief says not to pretend away).
func fix3DropTo10(t *testing.T, s *store.Store) {
	t.Helper()
	task6b2bDropToPre007(t, s)
	for _, table := range []string{"mall_message_outbox", "mall_deadline_tasks", "mall_failed_messages", "mall_task_audits"} {
		if err := s.DB().Exec("DROP TABLE `" + table + "`").Error; err != nil {
			t.Fatalf("drop %s: %v", table, err)
		}
	}
}

// TestTask6b2bFix3PhysicalOldActiveSyncAndTimeout proves on physical pre-007 10- and
// 14-table layouts the legacy loops ACTUALLY process distinct tickets: Sync selects
// an active pending ticket (stub paid → local Paid) before Timeout closes a second
// aged ticket (→ Timeout), with positive authority calls and status transitions and
// no 1054. Two distinct tickets/activities avoid the empty-batch-after-timeout tail.
func TestTask6b2bFix3PhysicalOldActiveSyncAndTimeout(t *testing.T) {
	for _, tables := range []int{14, 10} {
		t.Run("tables="+intStr(tables), func(t *testing.T) {
			s, _, clean := storetest.New(t)
			defer clean()
			if tables == 14 {
				task6b2bDropToPre007(t, s)
			} else {
				fix3DropTo10(t, s)
			}
			ctx := context.Background()
			// Two distinct legacy activities/tickets: one active (paid sync), one aged.
			activeID := fix3SeedLegacyActivity(t, s, 9851, 2)
			agedID := fix3SeedLegacyActivity(t, s, 9852, 1)
			activeTicket := store.SeckillOrderRow{VoucherNo: "M20261130120000000501", ActivityID: activeID, TenantID: 9101, Status: store.SeckillPendingPayment, CreatedAt: time.Now()}
			agedTicket := store.SeckillOrderRow{VoucherNo: "M20261130120000000502", ActivityID: agedID, TenantID: 9102, Status: store.SeckillPendingPayment, CreatedAt: time.Now().Add(-30 * time.Minute)}
			if err := s.DB().Create(&activeTicket).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB().Create(&agedTicket).Error; err != nil {
				t.Fatal(err)
			}
			// Stub authority: the active voucher reports paid; the aged voucher reports
			// closed(timeout). Neither path may 1054 on the old schema.
			auth := &fix3Auth{active: activeTicket.VoucherNo, aged: agedTicket.VoucherNo}
			// Sync processes the active ticket → Paid.
			syncN, err := s.SyncTicketStates(ctx, auth, time.Now(), 100)
			if err != nil {
				t.Fatalf("tables=%d old-schema sync: %v", tables, err)
			}
			if syncN < 1 {
				t.Fatalf("tables=%d sync transitions=%d want >=1", tables, syncN)
			}
			if got := task6b2bTicketStatus(t, s, activeTicket.VoucherNo); got != store.SeckillPaid {
				t.Fatalf("tables=%d active ticket=%d want paid", tables, got)
			}
			// Timeout processes the aged ticket → Timeout (distinct activity).
			timeoutN, err := s.CloseTimedOutSeckill(ctx, auth, time.Now(), 100)
			if err != nil {
				t.Fatalf("tables=%d old-schema timeout: %v", tables, err)
			}
			if timeoutN < 1 {
				t.Fatalf("tables=%d timeout transitions=%d want >=1", tables, timeoutN)
			}
			if got := task6b2bTicketStatus(t, s, agedTicket.VoucherNo); got != store.SeckillTimeout {
				t.Fatalf("tables=%d aged ticket=%d want timeout", tables, got)
			}
			if auth.stateCalls == 0 {
				t.Fatal("no authority calls made on old schema")
			}
		})
	}
}

func intStr(n int) string {
	if n == 10 {
		return "10"
	}
	return "14"
}

func fix3SeedLegacyActivity(t *testing.T, s *store.Store, goodsID uint64, sold int32) uint64 {
	t.Helper()
	if err := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,stock) VALUES (?,1,0,'old',100,1000)", goodsID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("INSERT INTO seckill_activities (goods_id,seckill_price_cent,total_stock,sold_stock,start_at,end_at,status) VALUES (?,100,10,?,?,?,2)", goodsID, sold, time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	var id uint64
	if err := s.DB().Raw("SELECT id FROM seckill_activities WHERE goods_id=?", goodsID).Scan(&id).Error; err != nil {
		t.Fatal(err)
	}
	return id
}

// fix3PaidAndTimeoutAuthority reports paid for activeVoucher and closed(timeout) for
// agedVoucher; all other vouchers are absent. It counts authority calls.
type fix3Auth struct {
	active, aged string
	stateCalls   int
	expireCalls  int
	agedCalls    int
}

func (a *fix3Auth) CreateSeckillOrder(context.Context, *mallv1.CreateSeckillOrderReq, ...grpc.CallOption) (*mallv1.OrderReply, error) {
	return nil, nil
}
func (a *fix3Auth) GetSeckillOrderState(_ context.Context, r *mallv1.GetSeckillOrderStateReq, _ ...grpc.CallOption) (*mallv1.SeckillOrderStateReply, error) {
	a.stateCalls++
	switch r.GetOrderNo() {
	case a.active:
		return &mallv1.SeckillOrderStateReply{Exists: true, Kind: 3, Status: "paid"}, nil
	case a.aged:
		a.agedCalls++
		if a.agedCalls == 1 {
			// First observation (Sync) sees it still created so Sync does not pre-close
			// it; the timeout loop's later observation sees closed(timeout).
			return &mallv1.SeckillOrderStateReply{Exists: true, Kind: 3, Status: "created"}, nil
		}
		return &mallv1.SeckillOrderStateReply{Exists: true, Kind: 3, Status: "closed", ClosedReason: "timeout"}, nil
	default:
		return &mallv1.SeckillOrderStateReply{Exists: false}, nil
	}
}
func (a *fix3Auth) ExpireSeckillOrder(_ context.Context, r *mallv1.ExpireSeckillOrderReq, _ ...grpc.CallOption) (*mallv1.ExpireSeckillOrderReply, error) {
	a.expireCalls++
	if r.GetOrderNo() == a.aged {
		return &mallv1.ExpireSeckillOrderReply{Expired: true, Status: "closed", ClosedReason: "timeout"}, nil
	}
	return &mallv1.ExpireSeckillOrderReply{Expired: false, Status: "created"}, nil
}

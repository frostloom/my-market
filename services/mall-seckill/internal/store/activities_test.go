package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

func TestListActivitiesOnlyOnline(t *testing.T) {
	t.Parallel()
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	early := storetest.SeedActivity(t, s, 10, 2)
	late := storetest.SeedActivity(t, s, 20, 3)
	for _, status := range []int8{1, 3} {
		id := storetest.SeedActivity(t, s, 30, 0)
		if err := s.SetActivityStatus(ctx, id, status); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Truncate(time.Millisecond)
	if err := s.DB().Exec("UPDATE seckill_activities SET start_at=? WHERE id=?", now.Add(time.Minute), late).Error; err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListActivities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID != early || rows[1].ID != late {
		t.Fatalf("online ordering: %+v", rows)
	}
	if rows[0].PriceCent != 100 || rows[0].GoodsID != 9113 || rows[0].TotalStock != 10 || rows[0].SoldStock != 2 || rows[0].Status != 2 {
		t.Fatalf("field mapping: %+v", rows[0])
	}
}

func TestGetActivityMissingReturnsNil(t *testing.T) {
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	row, err := s.GetActivity(context.Background(), 999999)
	if err != nil || row != nil {
		t.Fatalf("missing: %+v, %v", row, err)
	}
}

func TestSetActivityOnlineAndStatus(t *testing.T) {
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	id := storetest.SeedActivity(t, s, 15, 1)
	if err := s.SetActivityStatus(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.SetActivityOnline(ctx, id, "seckill:test:stock"); err != nil {
		t.Fatal(err)
	}
	row, err := s.GetActivity(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != 2 || row.RedisKey != "seckill:test:stock" {
		t.Fatalf("online: %+v", row)
	}
	if err := s.SetActivityStatus(ctx, id, 3); err != nil {
		t.Fatal(err)
	}
	row, err = s.GetActivity(ctx, id)
	if err != nil || row.Status != 3 {
		t.Fatalf("ended: %+v %v", row, err)
	}
	// Contract change (Task3 fix1): an ended row must never be moved back online.
	if err := s.SetActivityOnline(ctx, id, "seckill:test:stock"); !errors.Is(err, store.ErrEndBlocked) {
		t.Fatalf("online over ended err=%v", err)
	}
	row, err = s.GetActivity(ctx, id)
	if err != nil || row.Status != 3 || row.RedisKey != "seckill:test:stock" {
		t.Fatalf("ended row mutated: %+v %v", row, err)
	}
	if err := s.SetActivityOnline(ctx, 999999, "missing"); err == nil {
		t.Fatal("missing activity update succeeded")
	}
	if err := s.SetActivityStatus(ctx, 999999, 3); err == nil {
		t.Fatal("missing status update succeeded")
	}
}

func TestCountLiveTicketsCountsPendingAndPaid(t *testing.T) {
	t.Parallel()
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	id := storetest.SeedActivity(t, s, 20, 0)
	for status := int8(1); status <= 6; status++ {
		voucher := fmt.Sprintf("S20261127000000%06d", status)
		if err := s.DB().Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status) VALUES (?,?,?,?)", voucher, id, 920000+int(status), status).Error; err != nil {
			t.Fatal(err)
		}
		row, err := s.GetTicket(ctx, voucher)
		if err != nil || row == nil || row.Status != status || row.ActivityID != id || row.TenantID != uint64(920000+int(status)) || row.CreatedAt.IsZero() || row.UpdatedAt.IsZero() {
			t.Fatalf("ticket: %+v %v", row, err)
		}
	}
	n, err := s.CountLiveTickets(ctx, id)
	if err != nil || n != 4 {
		t.Fatalf("live count=%d err=%v", n, err)
	}
	n, err = s.CountLiveTickets(ctx, id+1)
	if err != nil || n != 0 {
		t.Fatalf("other count=%d err=%v", n, err)
	}
	row, err := s.GetTicket(ctx, "missing")
	if err != nil || row != nil {
		t.Fatalf("missing ticket: %+v %v", row, err)
	}
	if store.SeckillQueued != 1 || store.SeckillPendingPayment != 2 || store.SeckillPaid != 3 || store.SeckillFulfilled != 4 || store.SeckillTimeout != 5 || store.SeckillCancelled != 6 {
		t.Fatal("ticket status contract changed")
	}
}

func TestStoreErrorsAreReturned(t *testing.T) {
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.ListActivities(ctx); err == nil {
		t.Fatal("list ignored cancellation")
	}
	if _, err := s.GetActivity(ctx, 1); err == nil {
		t.Fatal("get ignored cancellation")
	}
	if err := s.SetActivityOnline(ctx, 1, "key"); err == nil {
		t.Fatal("online ignored cancellation")
	}
	if err := s.SetActivityStatus(ctx, 1, 3); err == nil {
		t.Fatal("status ignored cancellation")
	}
	if _, err := s.GetTicket(ctx, "x"); err == nil {
		t.Fatal("ticket ignored cancellation")
	}
	if _, err := s.CountLiveTickets(ctx, 1); err == nil {
		t.Fatal("count ignored cancellation")
	}
}

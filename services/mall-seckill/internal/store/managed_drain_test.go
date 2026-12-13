package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

func TestManagedDrainCountsOnlyManagedWork(t *testing.T) {
	s, rdb, clean := storetest.New(t)
	t.Cleanup(clean)
	now := time.Now().Truncate(time.Millisecond)
	f := storetest.SeedManagedIntent(t, s, rdb, 9913, 1, 0, 10, 1, 7813, storetest.ManagedVoucher(913), now)

	if err := s.DB().Exec(`INSERT INTO seckill_outbox (voucher_no,kind,payload,status,next_run_at)
VALUES (?,?,?,?,?)`, storetest.ManagedVoucher(914), store.OutboxCreateOrder, `{"policy_version":2}`, 3, now).Error; err != nil {
		t.Fatal(err)
	}
	for _, extra := range []struct {
		voucher string
		policy  string
		status  int8
	}{
		{voucher: storetest.ManagedVoucher(915), policy: `{"policy_version":1}`, status: 1},
		{voucher: storetest.ManagedVoucher(916), policy: `{"policy_version":2}`, status: 2},
	} {
		if err := s.DB().Exec(`INSERT INTO seckill_outbox (voucher_no,kind,payload,status,next_run_at)
VALUES (?,?,?,?,?)`, extra.voucher, store.OutboxCreateOrder, extra.policy, extra.status, now).Error; err != nil {
			t.Fatal(err)
		}
	}

	for _, ticket := range []struct {
		voucher string
		tenant  uint64
		status  int8
	}{
		{voucher: "S20261213120000000001", tenant: 7813, status: store.SeckillQueued},
		{voucher: "S20261213120000000002", tenant: 7814, status: store.SeckillPendingPayment},
		{voucher: "S20261213120000000003", tenant: 7815, status: store.SeckillPaid},
		{voucher: "M20261213120000000004", tenant: 7816, status: store.SeckillPendingPayment},
	} {
		if err := s.DB().Exec(`INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status,created_at,updated_at)
VALUES (?,?,?,?,?,?)`, ticket.voucher, f.Activity.ID, ticket.tenant, ticket.status, now, now).Error; err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.ManagedDrainCounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.UnfinishedOutbox != 2 || got.PendingTickets != 2 {
		t.Fatalf("counts=%+v want outbox=2 tickets=2", got)
	}
}

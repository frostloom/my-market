package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/services/mall-seckill/internal/app"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/redis/go-redis/v9"
)

type buyerSource struct {
	row        *store.SeckillOrderRow
	calls      int
	onRead     func(int) (*store.SeckillOrderRow, error)
	intentDone bool
}

func (s *buyerSource) GetTicket(context.Context, string) (*store.SeckillOrderRow, error) {
	return s.row, nil
}
func (s *buyerSource) GetTicketByBuyer(_ context.Context, a, t uint64) (*store.SeckillOrderRow, error) {
	s.calls++
	if s.onRead != nil {
		return s.onRead(s.calls)
	}
	if s.row != nil && s.row.ActivityID == a && s.row.TenantID == t {
		return s.row, nil
	}
	return nil, nil
}
func (s *buyerSource) CreateIntentDone(context.Context, string) (bool, error) {
	return s.intentDone, nil
}
func TestBuyerReservationRecoversUncertainPublishAndReleasedReservation(t *testing.T) {
	for _, definite := range []bool{false, true} {
		rdb := redisFixture(t)
		warm(t, rdb, activity, 3)
		err := error(errors.New("append outcome unknown"))
		if definite {
			err = &seckill.DefinitelyNotSentError{Cause: err}
		}
		src := &buyerSource{}
		p := &fakeProducer{err: err}
		svc := app.NewService(nil, src, src, rdb, p, nil, func() time.Time { return testNow })
		v, e := svc.Buy(context.Background(), activity, tenant)
		if v != "" {
			t.Fatal("uncertain publish cannot claim ACK", v)
		}
		checkCode(t, e, mallerr.CodeUpstreamUnavailable)
		result, e := svc.GetBuyerReservation(context.Background(), activity, tenant)
		if definite {
			checkCode(t, e, mallerr.CodeVoucherNotFound)
			continue
		}
		if e != nil || result.GetStatus() != "queued" || result.GetVoucher() == "" || result.GetOrderNo() != "" {
			t.Fatal(result, e)
		}
		pending, e := rdb.HGet(context.Background(), seckill.PendingKey(activity), result.GetVoucher()).Result()
		if e != nil || pending == "" {
			t.Fatal(e)
		}
		_, e = svc.GetBuyerReservation(context.Background(), activity, tenant+1)
		checkCode(t, e, mallerr.CodeVoucherNotFound)
	}
}
func TestBuyerReservationPersistedStatusAndHandoff(t *testing.T) {
	for _, done := range []bool{false, true} {
		src := &buyerSource{row: &store.SeckillOrderRow{VoucherNo: voucher, ActivityID: activity, TenantID: tenant, Status: store.SeckillPendingPayment}, intentDone: done}
		svc := app.NewService(nil, src, src, nil, nil, nil, nil)
		reply, e := svc.GetBuyerReservation(context.Background(), activity, tenant)
		if e != nil {
			t.Fatal(e)
		}
		expected := "queued"
		order := ""
		if done {
			expected = "pending_payment"
			order = voucher
		}
		if reply.GetStatus() != expected || reply.GetOrderNo() != order {
			t.Fatal(reply)
		}
		src.row.Status = store.SeckillTimeout
		reply, e = svc.GetBuyerReservation(context.Background(), activity, tenant)
		if e != nil || reply.GetStatus() != "timeout" {
			t.Fatal(reply, e)
		}
	}
	for _, mark := range []bool{false, true} {
		rdb := redisFixture(t)
		if mark {
			if e := rdb.HSet(context.Background(), seckill.BuyerKey(activity), tenant, voucher).Err(); e != nil {
				t.Fatal(e)
			}
		}
		row := &store.SeckillOrderRow{VoucherNo: voucher, ActivityID: activity, TenantID: tenant, Status: store.SeckillPaid}
		src := &buyerSource{onRead: func(n int) (*store.SeckillOrderRow, error) {
			if n == 1 {
				return nil, nil
			}
			return row, nil
		}}
		svc := app.NewService(nil, src, src, rdb, nil, nil, nil)
		reply, e := svc.GetBuyerReservation(context.Background(), activity, tenant)
		if e != nil || reply.GetVoucher() != voucher || src.calls != 2 {
			t.Fatal(reply, e, src.calls)
		}
	}
}
func TestBuyerReservationMissingPendingAndCorruptionStayObservable(t *testing.T) {
	rdb := redisFixture(t)
	src := &buyerSource{}
	svc := app.NewService(nil, src, src, rdb, nil, nil, nil)
	ctx := context.Background()
	if e := rdb.HSet(ctx, seckill.BuyerKey(activity), tenant, voucher).Err(); e != nil {
		t.Fatal(e)
	}
	_, e := svc.GetBuyerReservation(ctx, activity, tenant)
	checkCode(t, e, mallerr.CodeUpstreamUnavailable)
	if e = rdb.HSet(ctx, seckill.PendingKey(activity), voucher, `{"voucher":"wrong","activity_id":41,"tenant_id":920001,"goods_id":1,"price_cent":1,"face_cent":0,"bonus_cent":0,"item_type":1,"created_ms":1}`).Err(); e != nil {
		t.Fatal(e)
	}
	_, e = svc.GetBuyerReservation(ctx, activity, tenant)
	checkCode(t, e, mallerr.CodeInternal)
	if e = rdb.Del(ctx, seckill.BuyerKey(activity), seckill.PendingKey(activity)).Err(); e != nil {
		t.Fatal(e)
	}
	_, e = svc.GetBuyerReservation(ctx, 0, tenant)
	checkCode(t, e, mallerr.CodeInvalidParam)
	_ = rdb.Close()
	_, e = svc.GetBuyerReservation(ctx, activity, tenant)
	checkCode(t, e, mallerr.CodeUpstreamUnavailable)
}

func TestBuyerReservationRealDurableLookup(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	id := storetest.SeedWarmActivity(t, s, rdb, 2)
	p := &fakeProducer{err: errors.New("uncertain append")}
	svc := app.NewService(s, s, s, rdb, p, nil, time.Now)
	_, err := svc.Buy(context.Background(), id, tenant)
	checkCode(t, err, mallerr.CodeUpstreamUnavailable)
	queued, err := svc.GetBuyerReservation(context.Background(), id, tenant)
	if err != nil || queued.GetStatus() != "queued" {
		t.Fatal(queued, err)
	}
	raw, err := rdb.HGet(context.Background(), seckill.PendingKey(id), queued.GetVoucher()).Result()
	if err != nil {
		t.Fatal(err)
	}
	ev, err := store.DecodeOrderEvent([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.PersistOrder(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	if err = rdb.HDel(context.Background(), seckill.PendingKey(id), ev.Voucher).Err(); err != nil {
		t.Fatal(err)
	}
	queued, err = svc.GetBuyerReservation(context.Background(), id, tenant)
	if err != nil || queued.GetStatus() != "queued" || queued.GetOrderNo() != "" {
		t.Fatal(queued, err)
	}
	row, err := s.GetTicketByBuyer(context.Background(), id, tenant)
	if err != nil || row == nil || row.VoucherNo != ev.Voucher {
		t.Fatal(row, err)
	}
	if wrong, err := s.GetTicketByBuyer(context.Background(), id, tenant+1); err != nil || wrong != nil {
		t.Fatal(wrong, err)
	}
	if err = s.DB().Exec("UPDATE seckill_outbox SET status=2 WHERE voucher_no=? AND kind=1", ev.Voucher).Error; err != nil {
		t.Fatal(err)
	}
	payable, err := svc.GetBuyerReservation(context.Background(), id, tenant)
	if err != nil || payable.GetStatus() != "pending_payment" || payable.GetOrderNo() != ev.Voucher {
		t.Fatal(payable, err)
	}
	_, err = svc.GetBuyerReservation(context.Background(), id, tenant+1)
	checkCode(t, err, mallerr.CodeVoucherNotFound)
}

var _ redis.Cmdable = (*redis.Client)(nil)

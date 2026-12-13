package consumer_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/consumer"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/redis/go-redis/v9"
)

type releaseRequestRecorder struct {
	calls   int
	voucher string
	reason  string
	at      time.Time
	err     error
	before  func()
}

func (r *releaseRequestRecorder) PublishReleaseRequested(_ context.Context, voucher, reason string, at time.Time) error {
	r.calls++
	r.voucher = voucher
	r.reason = reason
	r.at = at
	if r.before != nil {
		r.before()
	}
	return r.err
}

func managedCompensationFixture(t *testing.T, goodsID uint64, tenant uint64, voucher string) (*store.Store, *redis.Client, uint64, store.CompensationIntent) {
	t.Helper()
	st, rdb, clean := storetest.New(t)
	t.Cleanup(clean)
	now := time.Now().Truncate(time.Millisecond)
	f := storetest.SeedManagedIntent(t, st, rdb, goodsID, 1, 0, 4, 1, tenant, voucher, now)
	raw, err := json.Marshal(f.Event)
	if err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(context.Background(), seckill.PendingKey(f.Activity.ID), voucher, string(raw)).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(context.Background(), seckill.BuyerKey(f.Activity.ID), tenant, voucher).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.Set(context.Background(), seckill.StockKey(f.Activity.ID), 3, 0).Err(); err != nil {
		t.Fatal(err)
	}
	intent := store.CompensationIntent{
		ActivityID: f.Activity.ID, TenantID: tenant, Voucher: voucher, PendingEvent: string(raw),
	}
	payload, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Exec("INSERT INTO seckill_outbox (voucher_no,kind,payload,status) VALUES (?,?,?,1)",
		voucher, store.OutboxCompensate, string(payload)).Error; err != nil {
		t.Fatal(err)
	}
	return st, rdb, f.Activity.ID, intent
}

func TestManagedCompensationPublishesReleaseBeforeLocalReturn(t *testing.T) {
	const voucher = "S20261213120000000001"
	st, rdb, activityID, _ := managedCompensationFixture(t, 9914, 7814, voucher)
	recorder := &releaseRequestRecorder{before: func() {
		if got := rdb.Get(context.Background(), seckill.StockKey(activityID)).Val(); got != "3" {
			t.Fatalf("release published after local stock returned: %s", got)
		}
	}}
	h := consumer.NewHandler(st, rdb, logger(io.Discard))
	h.SetReleaseRequestPublisher(recorder)

	if err := h.ProcessCompensate(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if recorder.calls != 1 || recorder.voucher != voucher || recorder.reason != seckill.ReleaseReasonActiveCampaign || recorder.at.IsZero() {
		t.Fatalf("release=%+v", recorder)
	}
	if got := rdb.Get(context.Background(), seckill.StockKey(activityID)).Val(); got != "4" {
		t.Fatalf("stock=%s", got)
	}
	var status int8
	if err := st.DB().Table("seckill_outbox").Where("voucher_no=? AND kind=?", voucher, store.OutboxCompensate).Pluck("status", &status).Error; err != nil || status != 2 {
		t.Fatalf("status=%d err=%v", status, err)
	}
}

func TestManagedCompensationPublishFailureKeepsLocalUnitPending(t *testing.T) {
	const voucher = "S20261213120000000002"
	st, rdb, activityID, _ := managedCompensationFixture(t, 9915, 7815, voucher)
	recorder := &releaseRequestRecorder{err: errors.New("broker unavailable")}
	h := consumer.NewHandler(st, rdb, logger(io.Discard))
	h.SetReleaseRequestPublisher(recorder)

	if err := h.ProcessCompensate(context.Background(), time.Now()); err == nil {
		t.Fatal("publish failure was hidden")
	}
	if recorder.calls != 1 {
		t.Fatalf("calls=%d", recorder.calls)
	}
	if got := rdb.Get(context.Background(), seckill.StockKey(activityID)).Val(); got != "3" {
		t.Fatalf("local stock returned despite release failure: %s", got)
	}
	if !rdb.HExists(context.Background(), seckill.PendingKey(activityID), voucher).Val() {
		t.Fatal("pending disappeared despite release failure")
	}
	var row struct {
		Status     int8
		RetryCount int
	}
	if err := st.DB().Table("seckill_outbox").Where("voucher_no=? AND kind=?", voucher, store.OutboxCompensate).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Status != 1 || row.RetryCount != 1 {
		t.Fatalf("row=%+v", row)
	}
}

func TestManagedCompensationWithoutReleasePublisherStaysPending(t *testing.T) {
	const voucher = "S20261213120000000003"
	st, rdb, activityID, _ := managedCompensationFixture(t, 9916, 7816, voucher)
	h := consumer.NewHandler(st, rdb, logger(io.Discard))

	if err := h.ProcessCompensate(context.Background(), time.Now()); err == nil {
		t.Fatal("managed compensation without a release publisher was accepted")
	}
	if got := rdb.Get(context.Background(), seckill.StockKey(activityID)).Val(); got != "3" {
		t.Fatalf("local stock returned without Trade release: %s", got)
	}
	if !rdb.HExists(context.Background(), seckill.PendingKey(activityID), voucher).Val() {
		t.Fatal("pending disappeared without Trade release")
	}
	var status int8
	if err := st.DB().Table("seckill_outbox").Where("voucher_no=? AND kind=?", voucher, store.OutboxCompensate).Pluck("status", &status).Error; err != nil || status != 1 {
		t.Fatalf("status=%d err=%v", status, err)
	}
}

package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/quota"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/app"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
)

type task3SelectedRocketProducer struct{ fakeProducer }

func (*task3SelectedRocketProducer) TransportVersion() uint32 { return 2 }
func TestTask3RocketAPIRejectsBeforeReserve(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	// A warm cache makes a post-reserve transport rejection observable.
	if _, err := seckill.Warmup(context.Background(), rdb, seckill.Meta{ActivityID: activity, GoodsID: 9113, PriceCent: 100, ItemType: 1, Status: 2, StartAtMs: testNow.Add(-time.Minute).UnixMilli(), EndAtMs: testNow.Add(time.Hour).UnixMilli()}, 2); err != nil {
		t.Fatal(err)
	}
	p := &task3SelectedRocketProducer{}
	svc := app.NewService(nil, nil, nil, rdb, p, nil, func() time.Time { return testNow })
	if _, err := svc.Buy(context.Background(), activity, tenant); err == nil {
		t.Fatal("Task3 rocketmq ingress accepted")
	}
	if p.calls != 0 || rdb.Get(context.Background(), seckill.StockKey(activity)).Val() != "2" || rdb.HLen(context.Background(), seckill.PendingKey(activity)).Val() != 0 {
		t.Fatal("gate ran after Reserve", p.calls)
	}
}

var testNow = time.Date(2026, 11, 28, 12, 34, 56, 0, time.UTC)

const tenant = uint64(920001)
const activity = uint64(41)
const voucher = "M20261128123456000001"

type fakeProducer struct {
	err    error
	before func()
	key    string
	body   []byte
	calls  int
}

func (p *fakeProducer) Publish(_ context.Context, key string, body []byte) error {
	p.calls++
	p.key = key
	p.body = append([]byte(nil), body...)
	if p.before != nil {
		p.before()
	}
	return p.err
}

type countingSource struct {
	inner                *store.Store
	rows                 []store.ActivityRow
	ticket               *store.SeckillOrderRow
	err                  error
	intentDone           bool
	intentErr            error
	lists, gets, tickets int
}

func (s *countingSource) ListActivities(ctx context.Context) ([]store.ActivityRow, error) {
	s.lists++
	if s.inner != nil {
		return s.inner.ListActivities(ctx)
	}
	return s.rows, s.err
}
func (s *countingSource) GetActivity(ctx context.Context, id uint64) (*store.ActivityRow, error) {
	s.gets++
	if s.inner != nil {
		return s.inner.GetActivity(ctx, id)
	}
	return nil, s.err
}
func (s *countingSource) GetTicket(ctx context.Context, v string) (*store.SeckillOrderRow, error) {
	s.tickets++
	if s.inner != nil {
		return s.inner.GetTicket(ctx, v)
	}
	return s.ticket, s.err
}
func (s *countingSource) GetTicketByBuyer(ctx context.Context, activityID, tenantID uint64) (*store.SeckillOrderRow, error) {
	s.tickets++
	if s.inner != nil {
		return s.inner.GetTicketByBuyer(ctx, activityID, tenantID)
	}
	if s.ticket != nil && (s.ticket.ActivityID != activityID || s.ticket.TenantID != tenantID) {
		return nil, s.err
	}
	return s.ticket, s.err
}
func (s *countingSource) CreateIntentDone(ctx context.Context, voucher string) (bool, error) {
	if s.intentErr != nil {
		return false, s.intentErr
	}
	if s.inner != nil {
		return s.inner.CreateIntentDone(ctx, voucher)
	}
	return s.intentDone, nil
}

type fakeGoods struct {
	err      error
	nilReply bool
	wrongID  bool
}

func (g *fakeGoods) GetGoods(_ context.Context, in *mallv1.GetGoodsReq, _ ...grpc.CallOption) (*mallv1.GoodsItem, error) {
	if g.err != nil || g.nilReply {
		return nil, g.err
	}
	id := in.Id
	if g.wrongID {
		id++
	}
	return &mallv1.GoodsItem{Id: id, Type: 1, Name: "required goods", PriceCent: 9900, Stock: 100}, nil
}
func checkCode(t *testing.T, err error, want mallerr.Code) {
	t.Helper()
	var me *mallerr.Error
	if !errors.As(err, &me) || me.Code != want {
		t.Fatalf("error=%v want %s", err, want)
	}
	if mallerr.HTTPStatus(err) >= 500 && !me.Retryable {
		t.Fatal("backend error must be retryable")
	}
}
func redisFixture(t *testing.T) *redis.Client {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), DB: 1})
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}
func warm(t *testing.T, rdb *redis.Client, id uint64, remain int) {
	t.Helper()
	_, err := seckill.Warmup(context.Background(), rdb, seckill.Meta{ActivityID: id, GoodsID: 9113, PriceCent: 6900, FaceCent: 8000, BonusCent: 1100, ItemType: 2, Status: 2, StartAtMs: testNow.Add(-time.Minute).UnixMilli(), EndAtMs: testNow.Add(time.Hour).UnixMilli()}, remain)
	if err != nil {
		t.Fatal(err)
	}
}
func service(src *countingSource, rdb redis.Cmdable, p seckill.Producer, g app.GoodsSource) *app.Service {
	return app.NewService(src, src, src, rdb, p, g, func() time.Time { return testNow })
}
func checkReservation(t *testing.T, rdb *redis.Client, id uint64, remain int, kept bool) {
	t.Helper()
	n, err := rdb.Get(context.Background(), seckill.StockKey(id)).Int()
	if err != nil || n != remain {
		t.Fatalf("stock=%d err=%v", n, err)
	}
	b, err := rdb.HExists(context.Background(), seckill.BuyerKey(id), strconv.FormatUint(tenant, 10)).Result()
	if err != nil || b != kept {
		t.Fatalf("buyer=%v err=%v", b, err)
	}
	pending, err := rdb.HLen(context.Background(), seckill.PendingKey(id)).Result()
	if err != nil || (pending == 1) != kept {
		t.Fatalf("pending=%d err=%v", pending, err)
	}
}

func TestBuyKeepsReservationWhenOutcomeUnknown(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"unknown", errors.New("kafka: unknown outcome")},
		{"append then dial error", &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}},
		{"errno", syscall.ECONNREFUSED}, {"deadline", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rdb := redisFixture(t)
			warm(t, rdb, activity, 10)
			p := &fakeProducer{err: tc.err}
			src := &countingSource{}
			v, err := service(src, rdb, p, nil).Buy(context.Background(), activity, tenant)
			checkCode(t, err, mallerr.CodeUpstreamUnavailable)
			if v != "" || len(p.body) == 0 {
				t.Fatal("failed publish or append simulation missing")
			}
			checkReservation(t, rdb, activity, 9, true)
			if src.lists+src.gets+src.tickets != 0 {
				t.Fatal("Buy touched DB")
			}
		})
	}
}
func TestBuyReleasesWhenDefinitelyNotSent(t *testing.T) {
	rdb := redisFixture(t)
	warm(t, rdb, activity, 10)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &fakeProducer{before: cancel, err: &seckill.DefinitelyNotSentError{Cause: errors.New("pre-send rejection")}}
	_, err := service(&countingSource{}, rdb, p, nil).Buy(ctx, activity, tenant)
	checkCode(t, err, mallerr.CodeUpstreamUnavailable)
	checkReservation(t, rdb, activity, 10, false)
}
func TestBuyReleaseRefusalsKeepReservation(t *testing.T) {
	for _, kind := range []string{"not owner", "pending gone", "stock gone"} {
		t.Run(kind, func(t *testing.T) {
			rdb := redisFixture(t)
			warm(t, rdb, activity, 10)
			p := &fakeProducer{err: &seckill.DefinitelyNotSentError{Cause: errors.New("no send")}, before: func() {
				ctx := context.Background()
				switch kind {
				case "not owner":
					if err := rdb.HSet(ctx, seckill.BuyerKey(activity), strconv.FormatUint(tenant, 10), "new-owner-voucher").Err(); err != nil {
						t.Fatal(err)
					}
				case "pending gone":
					if err := rdb.Del(ctx, seckill.PendingKey(activity)).Err(); err != nil {
						t.Fatal(err)
					}
				case "stock gone":
					if err := rdb.Del(ctx, seckill.StockKey(activity)).Err(); err != nil {
						t.Fatal(err)
					}
				}
			}}
			_, err := service(&countingSource{}, rdb, p, nil).Buy(context.Background(), activity, tenant)
			checkCode(t, err, mallerr.CodeUpstreamUnavailable)
			wantReleaseErr := map[string]error{"not owner": seckill.ErrNotOwner, "pending gone": seckill.ErrPendingGone, "stock gone": seckill.ErrStockGone}[kind]
			if !errors.Is(err, wantReleaseErr) {
				t.Fatalf("release refusal lost: %v", err)
			}
			if kind == "stock gone" {
				if rdb.Exists(context.Background(), seckill.StockKey(activity)).Val() != 0 {
					t.Fatal("recreated ended stock")
				}
			} else if n := rdb.Get(context.Background(), seckill.StockKey(activity)).Val(); n != "9" {
				t.Fatalf("stock=%s", n)
			}
		})
	}
}
func TestBuyZeroPriceNeverPublishesOrMutates(t *testing.T) {
	for _, mode := range []string{"uninitialized", "injected-zero", "corrupted-warm"} {
		t.Run(mode, func(t *testing.T) {
			rdb := redisFixture(t)
			ctx := context.Background()
			src := &countingSource{}
			p := &fakeProducer{}
			if mode != "uninitialized" {
				if mode == "corrupted-warm" {
					warm(t, rdb, activity, 3)
				} else {
					if err := rdb.HSet(ctx, seckill.MetaKey(activity), "status", 2, "goods_id", 9113, "item_type", 1, "face_cent", 0, "bonus_cent", 0, "start_at_ms", testNow.Add(-time.Minute).UnixMilli(), "end_at_ms", testNow.Add(time.Hour).UnixMilli()).Err(); err != nil {
						t.Fatal(err)
					}
					if err := rdb.Set(ctx, seckill.StockKey(activity), 3, 0).Err(); err != nil {
						t.Fatal(err)
					}
				}
				if err := rdb.HSet(ctx, seckill.MetaKey(activity), "price_cent", 0).Err(); err != nil {
					t.Fatal(err)
				}
			}
			v, err := service(src, rdb, p, nil).Buy(ctx, activity, tenant)
			if err == nil || v != "" || p.calls != 0 {
				t.Errorf("zero Buy voucher=%q err=%v publish=%d", v, err, p.calls)
			}
			if mode == "uninitialized" {
				checkCode(t, err, mallerr.CodeSeckillNotOpen)
			} else {
				checkCode(t, err, mallerr.CodeInternal)
			}
			if mode != "uninitialized" {
				checkReservation(t, rdb, activity, 3, false)
			} else if n, err := rdb.Exists(ctx, seckill.StockKey(activity), seckill.BuyerKey(activity), seckill.PendingKey(activity)).Result(); err != nil || n != 0 {
				t.Fatalf("uninitialized state mutated n=%d err=%v", n, err)
			}
			if n, err := rdb.Exists(ctx, seckill.VoucherSeqKey("M"+testNow.Format("20060102150405"))).Result(); err != nil || n != 0 {
				t.Fatalf("sequence mutated n=%d err=%v", n, err)
			}
			if src.lists+src.gets+src.tickets != 0 {
				t.Fatal("Buy touched SQL")
			}
		})
	}
}

func TestBuyUnsupportedItemTypeNeverPublishes(t *testing.T) {
	rdb := redisFixture(t)
	ctx := context.Background()
	warm(t, rdb, activity, 3)
	rdb.HSet(ctx, seckill.MetaKey(activity), "item_type", 3)
	prefix := "M" + testNow.Format("20060102150405")
	rdb.Set(ctx, seckill.VoucherSeqKey(prefix), 7, 0)
	p := &fakeProducer{}
	src := &countingSource{}
	v, err := service(src, rdb, p, nil).Buy(ctx, activity, tenant)
	if v != "" || err == nil || p.calls != 0 {
		t.Fatalf("unsupported Buy=%q err=%v publish=%d", v, err, p.calls)
	}
	checkCode(t, err, mallerr.CodeInternal)
	checkReservation(t, rdb, activity, 3, false)
	if seq := rdb.Get(ctx, seckill.VoucherSeqKey(prefix)).Val(); seq != "7" {
		t.Fatal("unsupported type advanced sequence", seq)
	}
	if src.lists+src.gets+src.tickets != 0 {
		t.Fatal("Buy touched SQL")
	}
}

func TestBuyCreditTotalNeverPublishesInvalidSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name        string
		face, bonus int64
		valid       bool
	}{
		{"max_plus_one", quota.MaxCashLua, 1, false}, {"equal_max", quota.MaxCashLua - 1, 1, true}, {"normal_5300", 5000, 300, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rdb := redisFixture(t)
			ctx := context.Background()
			warm(t, rdb, activity, 3)
			if err := rdb.HSet(ctx, seckill.MetaKey(activity), "face_cent", tc.face, "bonus_cent", tc.bonus).Err(); err != nil {
				t.Fatal(err)
			}
			prefix := "M" + testNow.Format("20060102150405")
			if err := rdb.Set(ctx, seckill.VoucherSeqKey(prefix), 7, 0).Err(); err != nil {
				t.Fatal(err)
			}
			src := &countingSource{}
			p := &fakeProducer{}
			v, err := service(src, rdb, p, nil).Buy(ctx, activity, tenant)
			if !tc.valid {
				if err == nil || v != "" || p.calls != 0 {
					t.Errorf("invalid credit accepted voucher=%q err=%v publish=%d", v, err, p.calls)
				}
				checkCode(t, err, mallerr.CodeInternal)
				checkReservation(t, rdb, activity, 3, false)
				if seq := rdb.Get(ctx, seckill.VoucherSeqKey(prefix)).Val(); seq != "7" {
					t.Errorf("sequence changed %s", seq)
				}
			} else {
				if err != nil || v == "" || p.calls != 1 {
					t.Fatalf("valid Buy voucher=%q err=%v publish=%d", v, err, p.calls)
				}
				ev, err := store.DecodeOrderEvent(p.body)
				if err != nil || ev.FaceCent != tc.face || ev.BonusCent != tc.bonus {
					t.Fatalf("consumer snapshot %+v err=%v", ev, err)
				}
				checkReservation(t, rdb, activity, 2, true)
			}
			if src.lists+src.gets+src.tickets != 0 {
				t.Fatal("Buy touched SQL")
			}
		})
	}
}

func TestBuyReturnsVoucherAndPublishesSnapshot(t *testing.T) {
	rdb := redisFixture(t)
	warm(t, rdb, activity, 10)
	src := &countingSource{}
	p := &fakeProducer{}
	v, err := service(src, rdb, p, &fakeGoods{}).Buy(context.Background(), activity, tenant)
	if err != nil {
		t.Fatal(err)
	}
	var ev seckill.OrderEvent
	if err := json.Unmarshal(p.body, &ev); err != nil {
		t.Fatal(err)
	}
	raw, err := rdb.HGet(context.Background(), seckill.PendingKey(activity), v).Result()
	if err != nil {
		t.Fatal(err)
	}
	var pending seckill.OrderEvent
	if err := json.Unmarshal([]byte(raw), &pending); err != nil {
		t.Fatal(err)
	}
	if ev != pending || ev.PriceCent != 6900 || ev.FaceCent != 8000 || ev.BonusCent != 1100 || ev.ItemType != 2 || ev.GoodsID != 9113 || ev.ActivityID != activity || ev.TenantID != tenant || ev.Voucher != v || ev.CreatedAtMs != testNow.UnixMilli() || p.key != "41" {
		t.Fatalf("snapshot=%+v pending=%+v key=%s", ev, pending, p.key)
	}
	if src.lists+src.gets+src.tickets != 0 {
		t.Fatal("Buy touched DB")
	}
	checkReservation(t, rdb, activity, 9, true)
}
func TestBuyErrorCodes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*redis.Client)
		code   mallerr.Code
	}{
		{"sold out", func(r *redis.Client) { r.Set(context.Background(), seckill.StockKey(activity), 0, 0) }, mallerr.CodeSeckillSoldOut},
		{"duplicate", func(r *redis.Client) { r.HSet(context.Background(), seckill.BuyerKey(activity), "920001", voucher) }, mallerr.CodeSeckillDuplicate},
		{"upcoming", func(r *redis.Client) {
			r.HSet(context.Background(), seckill.MetaKey(activity), "start_at_ms", testNow.Add(time.Minute).UnixMilli())
		}, mallerr.CodeSeckillNotOpen},
		{"ended", func(r *redis.Client) {
			r.HSet(context.Background(), seckill.MetaKey(activity), "end_at_ms", testNow.Add(-time.Millisecond).UnixMilli())
		}, mallerr.CodeSeckillNotOpen},
		{"not warm", func(r *redis.Client) { r.Del(context.Background(), seckill.MetaKey(activity)) }, mallerr.CodeSeckillNotOpen},
		{"exhausted", func(r *redis.Client) {
			r.Set(context.Background(), seckill.VoucherSeqKey("M20261128123456"), 999999, 0)
		}, mallerr.CodeInternal},
		{"corrupt", func(r *redis.Client) { r.Set(context.Background(), seckill.StockKey(activity), "oops", 0) }, mallerr.CodeInternal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rdb := redisFixture(t)
			warm(t, rdb, activity, 10)
			tc.change(rdb)
			p := &fakeProducer{}
			_, err := service(&countingSource{}, rdb, p, nil).Buy(context.Background(), activity, tenant)
			checkCode(t, err, tc.code)
			if p.calls != 0 {
				t.Fatal("rejected buy published")
			}
		})
	}
}
func TestBuyValidationAndDependencies(t *testing.T) {
	for _, ids := range [][2]uint64{{0, tenant}, {activity, 0}, {1 << 53, tenant}, {activity, 1 << 53}, {^uint64(0), tenant}} {
		_, err := app.NewService(nil, nil, nil, nil, nil, nil, nil).Buy(context.Background(), ids[0], ids[1])
		checkCode(t, err, mallerr.CodeInvalidParam)
	}
	rdb := redisFixture(t)
	warm(t, rdb, activity, 10)
	var typedProducer *fakeProducer
	var typedRedis *redis.Client
	for _, tc := range []struct {
		r redis.Cmdable
		p seckill.Producer
	}{{nil, &fakeProducer{}}, {typedRedis, &fakeProducer{}}, {rdb, nil}, {rdb, typedProducer}} {
		_, err := app.NewService(nil, nil, nil, tc.r, tc.p, nil, nil).Buy(context.Background(), activity, tenant)
		checkCode(t, err, mallerr.CodeUpstreamUnavailable)
	}
	checkReservation(t, rdb, activity, 10, false)
	_, err := app.NewService(nil, nil, nil, rdb, &fakeProducer{}, nil, func() time.Time { return time.Time{} }).Buy(context.Background(), activity, tenant)
	checkCode(t, err, mallerr.CodeInternal)
	_ = rdb.Close()
	_, err = service(&countingSource{}, rdb, &fakeProducer{}, nil).Buy(context.Background(), activity, tenant)
	checkCode(t, err, mallerr.CodeUpstreamUnavailable)
}

func TestGetVoucherQueuedThenPersisted(t *testing.T) {
	s, rdb, done := storetest.New(t)
	defer done()
	id := storetest.SeedWarmActivity(t, s, rdb, 10)
	src := &countingSource{inner: s}
	svc := app.NewService(src, src, src, rdb, &fakeProducer{}, &fakeGoods{}, time.Now)
	v, err := svc.Buy(context.Background(), id, tenant)
	if err != nil {
		t.Fatal(err)
	}
	if src.lists+src.gets+src.tickets != 0 {
		t.Fatal("Buy touched store")
	}
	reply, err := svc.GetVoucher(context.Background(), v, tenant)
	if err != nil || reply.Status != "queued" {
		t.Fatalf("reply=%v err=%v", reply, err)
	}
	row := store.SeckillOrderRow{VoucherNo: v, ActivityID: id, TenantID: tenant, Status: store.SeckillPendingPayment}
	if err := s.DB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	// The persisted ticket alone is not payable: the durable create-order intent
	// is still pending, so mall_orders does not exist yet.
	reply, err = svc.GetVoucher(context.Background(), v, tenant)
	if err != nil || reply.Status != "queued" || reply.OrderNo != "" {
		t.Fatalf("pending intent advertised payable: reply=%v err=%v", reply, err)
	}
	if err := s.DB().Exec("INSERT INTO seckill_outbox (voucher_no,kind,payload,status) VALUES (?,?,?,2)", v, 1, `{}`).Error; err != nil {
		t.Fatal(err)
	}
	reply, err = svc.GetVoucher(context.Background(), v, tenant)
	if err != nil || reply.Status != "pending_payment" || reply.OrderNo != v {
		t.Fatalf("reply=%v err=%v", reply, err)
	}
	// A stale pending hash left after commit must not mask the committed status:
	// the persisted ticket wins and no intent re-check can downgrade it.
	if err := rdb.HSet(context.Background(), seckill.PendingKey(id), v, `{"voucher":"`+v+`"}`).Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&store.SeckillOrderRow{}).Where("voucher_no=?", v).Update("status", store.SeckillPaid).Error; err != nil {
		t.Fatal(err)
	}
	reply, err = svc.GetVoucher(context.Background(), v, tenant)
	if err != nil || reply.Status != "paid" || reply.OrderNo != v {
		t.Fatalf("stale pending masked committed status: reply=%v err=%v", reply, err)
	}
	_, err = svc.GetVoucher(context.Background(), v, tenant+1)
	checkCode(t, err, mallerr.CodeVoucherNotFound)
}
func TestGetVoucherPersistedFirstAndTenantHiding(t *testing.T) {
	for i, want := range []string{"queued", "pending_payment", "paid", "fulfilled", "timeout", "cancelled"} {
		t.Run(want, func(t *testing.T) {
			rdb := redisFixture(t)
			warm(t, rdb, activity, 10)
			src := &countingSource{}
			svc := service(src, rdb, &fakeProducer{}, nil)
			v, err := svc.Buy(context.Background(), activity, tenant)
			if err != nil {
				t.Fatal(err)
			}
			src.ticket = &store.SeckillOrderRow{VoucherNo: v, ActivityID: activity, TenantID: tenant, Status: int8(i + 1)}
			// A pending_payment ticket is only payable after its durable create
			// intent is done; the fake source declares that intent state.
			src.intentDone = want == "pending_payment"
			_ = rdb.Close()
			reply, err := svc.GetVoucher(context.Background(), v, tenant)
			if err != nil || reply.Status != want {
				t.Fatalf("reply=%v err=%v", reply, err)
			}
			if want != "queued" && reply.OrderNo != v {
				t.Fatalf("order_no=%s", reply.OrderNo)
			}
			_, err = svc.GetVoucher(context.Background(), v, tenant+1)
			checkCode(t, err, mallerr.CodeVoucherNotFound)
		})
	}
	// A mismatched persisted tenant must never fall through to a seemingly matching pending event.
	rdb := redisFixture(t)
	warm(t, rdb, activity, 10)
	src := &countingSource{}
	svc := service(src, rdb, &fakeProducer{}, nil)
	v, err := svc.Buy(context.Background(), activity, tenant)
	if err != nil {
		t.Fatal(err)
	}
	src.ticket = &store.SeckillOrderRow{VoucherNo: v, ActivityID: activity, TenantID: tenant + 1, Status: store.SeckillPaid}
	_, err = svc.GetVoucher(context.Background(), v, tenant)
	checkCode(t, err, mallerr.CodeVoucherNotFound)
}
func TestGetVoucherValidationMissingAndMalformed(t *testing.T) {
	for _, v := range []string{"", "garbage", "M20261128123456000000", "M2026112812345600000x"} {
		_, err := app.NewService(nil, nil, nil, nil, nil, nil, nil).GetVoucher(context.Background(), v, tenant)
		checkCode(t, err, mallerr.CodeInvalidParam)
	}
	_, err := app.NewService(nil, nil, nil, nil, nil, nil, nil).GetVoucher(context.Background(), voucher, 0)
	checkCode(t, err, mallerr.CodeInvalidParam)
	rdb := redisFixture(t)
	src := &countingSource{}
	svc := service(src, rdb, &fakeProducer{}, nil)
	_, err = svc.GetVoucher(context.Background(), voucher, tenant)
	checkCode(t, err, mallerr.CodeVoucherNotFound)
	_, err = app.NewService(nil, nil, nil, rdb, nil, nil, nil).GetVoucher(context.Background(), voucher, tenant)
	checkCode(t, err, mallerr.CodeUpstreamUnavailable)
	src.err = errors.New("DB down")
	_, err = svc.GetVoucher(context.Background(), voucher, tenant)
	checkCode(t, err, mallerr.CodeUpstreamUnavailable)
	src.err = nil
	for _, raw := range []string{"bad json", `{}`, `{"voucher":"M20261128123456000001","activity_id":42,"tenant_id":920001}`} {
		if err := rdb.HSet(context.Background(), seckill.PendingKey(activity), voucher, raw).Err(); err != nil {
			t.Fatal(err)
		}
		_, err = svc.GetVoucher(context.Background(), voucher, tenant)
		checkCode(t, err, mallerr.CodeInternal)
	}
	ev := seckill.OrderEvent{Voucher: voucher, ActivityID: activity, TenantID: tenant + 1, GoodsID: 9113}
	raw, _ := json.Marshal(ev)
	if err := rdb.HSet(context.Background(), seckill.PendingKey(activity), voucher, raw).Err(); err != nil {
		t.Fatal(err)
	}
	_, err = svc.GetVoucher(context.Background(), voucher, tenant)
	checkCode(t, err, mallerr.CodeVoucherNotFound)
	src.ticket = &store.SeckillOrderRow{VoucherNo: voucher, TenantID: tenant, Status: 99}
	_, err = svc.GetVoucher(context.Background(), voucher, tenant)
	checkCode(t, err, mallerr.CodeInternal)
}

// handoffRedis commits the fake ticket and removes pending at a deterministic
// boundary after the initial SQL miss, before SCAN or before HGET.
type handoffRedis struct {
	redis.Cmdable
	phase   string
	handoff func()
}

func (r *handoffRedis) Scan(ctx context.Context, cursor uint64, match string, count int64) *redis.ScanCmd {
	if r.phase == "before scan" && r.handoff != nil {
		r.handoff()
		r.handoff = nil
	}
	return r.Cmdable.Scan(ctx, cursor, match, count)
}
func (r *handoffRedis) HGet(ctx context.Context, key, field string) *redis.StringCmd {
	if r.phase == "before hget" && r.handoff != nil {
		r.handoff()
		r.handoff = nil
	}
	return r.Cmdable.HGet(ctx, key, field)
}
func TestGetVoucherHandoffRereadsPersistedTicket(t *testing.T) {
	for _, phase := range []string{"before scan", "before hget"} {
		for _, tc := range []struct {
			name   string
			status int8
			caller uint64
			want   mallerr.Code
		}{
			{"queued", store.SeckillQueued, tenant, ""},
			{"pending_payment", store.SeckillPendingPayment, tenant, ""},
			{"paid", store.SeckillPaid, tenant, ""},
			{"fulfilled", store.SeckillFulfilled, tenant, ""},
			{"timeout", store.SeckillTimeout, tenant, ""},
			{"cancelled", store.SeckillCancelled, tenant, ""},
			{"other tenant", store.SeckillPaid, tenant + 1, mallerr.CodeVoucherNotFound},
			{"SQL reread failure", store.SeckillPaid, tenant, mallerr.CodeUpstreamUnavailable},
			{"invalid status", 99, tenant, mallerr.CodeInternal},
		} {
			t.Run(phase+"/"+tc.name, func(t *testing.T) {
				rdb := redisFixture(t)
				warm(t, rdb, activity, 10)
				src := &countingSource{}
				r := &handoffRedis{Cmdable: rdb, phase: phase}
				svc := service(src, r, &fakeProducer{}, nil)
				v, err := svc.Buy(context.Background(), activity, tenant)
				if err != nil {
					t.Fatal(err)
				}
				r.handoff = func() {
					if src.tickets != 1 {
						t.Fatalf("initial SQL miss count=%d", src.tickets)
					}
					src.ticket = &store.SeckillOrderRow{VoucherNo: v, ActivityID: activity, TenantID: tenant, Status: tc.status}
					src.intentDone = tc.status == store.SeckillPendingPayment
					if tc.name == "SQL reread failure" {
						src.err = errors.New("SQL reread failed")
					}
					if err := rdb.HDel(context.Background(), seckill.PendingKey(activity), v).Err(); err != nil {
						t.Fatal(err)
					}
				}
				reply, err := svc.GetVoucher(context.Background(), v, tc.caller)
				if tc.want != "" {
					checkCode(t, err, tc.want)
					if reply != nil {
						t.Fatalf("failure exposed reply=%v", reply)
					}
				} else {
					if err != nil || reply == nil || reply.Status != tc.name || reply.Voucher != v {
						t.Fatalf("handoff reply=%v err=%v", reply, err)
					}
					wantOrder := ""
					if tc.status != store.SeckillQueued {
						wantOrder = v
					}
					if reply.OrderNo != wantOrder {
						t.Fatalf("order=%s", reply.OrderNo)
					}
				}
				if src.tickets != 2 {
					t.Fatalf("SQL calls=%d want 2", src.tickets)
				}
			})
		}
	}
}
func TestGetVoucherCompletedMissRereadsSQL(t *testing.T) {
	rdb := redisFixture(t)
	src := &countingSource{}
	_, err := service(src, rdb, nil, nil).GetVoucher(context.Background(), voucher, tenant)
	checkCode(t, err, mallerr.CodeVoucherNotFound)
	if src.tickets != 2 {
		t.Fatalf("SQL calls=%d want 2", src.tickets)
	}
}

// scanStub simulates a keyspace too large to finish and forbids production KEYS.
type scanStub struct {
	redis.Cmdable
	calls int
	keys  []string
}

func (r *scanStub) Scan(ctx context.Context, cursor uint64, match string, count int64) *redis.ScanCmd {
	r.calls++
	return redis.NewScanCmdResult(r.keys, 1, nil)
}
func (r *scanStub) Keys(ctx context.Context, pattern string) *redis.StringSliceCmd {
	panic("read-side must not use KEYS")
}
func TestGetVoucherScanBudget(t *testing.T) {
	for _, keyBudget := range []bool{false, true} {
		t.Run(strconv.FormatBool(keyBudget), func(t *testing.T) {
			rdb := redisFixture(t)
			r := &scanStub{Cmdable: rdb}
			if keyBudget {
				for id := uint64(1); id <= 1001; id++ {
					r.keys = append(r.keys, seckill.PendingKey(id))
				}
			}
			src := &countingSource{}
			_, err := service(src, r, nil, nil).GetVoucher(context.Background(), voucher, tenant)
			checkCode(t, err, mallerr.CodeUpstreamUnavailable)
			if r.calls > 100 || src.lists != 0 || src.gets != 0 || src.tickets != 1 {
				t.Fatalf("scan=%d lists=%d gets=%d tickets=%d", r.calls, src.lists, src.gets, src.tickets)
			}
		})
	}
}

func TestListActivitiesRemainAndStatus(t *testing.T) {
	rdb := redisFixture(t)
	src := &countingSource{}
	for i := uint64(1); i <= 3; i++ {
		start, end := testNow.Add(-time.Minute), testNow.Add(time.Hour)
		if i == 1 {
			start = testNow.Add(time.Minute)
		}
		if i == 3 {
			end = testNow.Add(-time.Millisecond)
		}
		src.rows = append(src.rows, store.ActivityRow{ID: i, GoodsID: 9113, PriceCent: 6900, TotalStock: 10, SoldStock: 2, StartAt: start, EndAt: end, Status: 2})
	}
	if err := rdb.Set(context.Background(), seckill.StockKey(2), 4, 0).Err(); err != nil {
		t.Fatal(err)
	}
	items, err := service(src, rdb, &fakeProducer{}, &fakeGoods{}).ListActivities(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"upcoming", "ongoing", "ended"} {
		if items[i].Status != want || items[i].Goods == nil || items[i].Goods.Id != 9113 || items[i].SeckillPriceCent != 6900 || items[i].StartAt != src.rows[i].StartAt.Format(time.RFC3339) {
			t.Fatalf("item=%v", items[i])
		}
	}
	if items[0].Remain != 8 || items[1].Remain != 4 || items[2].Remain != 8 {
		t.Fatalf("items=%v", items)
	}
}
func TestListActivitiesRequiresGoodsAndValidDeps(t *testing.T) {
	rdb := redisFixture(t)
	src := &countingSource{rows: []store.ActivityRow{{ID: activity, GoodsID: 9113, TotalStock: 10, StartAt: testNow, EndAt: testNow.Add(time.Hour), Status: 2}}}
	var typed *fakeGoods
	for _, goods := range []app.GoodsSource{nil, typed, &fakeGoods{err: errors.New("RPC failed")}, &fakeGoods{nilReply: true}, &fakeGoods{wrongID: true}} {
		_, err := service(src, rdb, &fakeProducer{}, goods).ListActivities(context.Background())
		checkCode(t, err, mallerr.CodeUpstreamUnavailable)
	}
	_, err := app.NewService(nil, nil, nil, rdb, nil, &fakeGoods{}, nil).ListActivities(context.Background())
	checkCode(t, err, mallerr.CodeUpstreamUnavailable)
	if err := rdb.Set(context.Background(), seckill.StockKey(activity), "bad", 0).Err(); err != nil {
		t.Fatal(err)
	}
	_, err = service(src, rdb, nil, &fakeGoods{}).ListActivities(context.Background())
	checkCode(t, err, mallerr.CodeInternal)
	if err := rdb.Del(context.Background(), seckill.StockKey(activity)).Err(); err != nil {
		t.Fatal(err)
	}
	src.rows[0].SoldStock = 11
	_, err = service(src, rdb, nil, &fakeGoods{}).ListActivities(context.Background())
	checkCode(t, err, mallerr.CodeInternal)
	src.rows[0].SoldStock = 0
	src.err = errors.New("store down")
	_, err = service(src, rdb, nil, &fakeGoods{}).ListActivities(context.Background())
	checkCode(t, err, mallerr.CodeUpstreamUnavailable)
	src.err = nil
	_ = rdb.Close()
	_, err = service(src, rdb, nil, &fakeGoods{}).ListActivities(context.Background())
	checkCode(t, err, mallerr.CodeUpstreamUnavailable)
}

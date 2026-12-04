package main

import (
	"context"
	"encoding/json"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"google.golang.org/grpc"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type stubSeckill struct {
	err      error
	tenant   uint64
	activity uint64
}

func (s *stubSeckill) ListActivities(context.Context, *mallv1.ListActivitiesReq, ...grpc.CallOption) (*mallv1.ListActivitiesReply, error) {
	return &mallv1.ListActivitiesReply{Items: []*mallv1.ActivityItem{{Id: 7, Goods: &mallv1.GoodsItem{Id: 113, Type: 1}, Remain: 2, Status: "ongoing"}}}, s.err
}
func (s *stubSeckill) Buy(ctx context.Context, r *mallv1.BuyReq, _ ...grpc.CallOption) (*mallv1.BuyReply, error) {
	s.tenant = r.TenantId
	s.activity = r.ActivityId
	if _, ok := ctx.Deadline(); !ok {
		panic("missing RPC deadline")
	}
	return &mallv1.BuyReply{Voucher: "M20261128000000000001", Status: "queued"}, s.err
}
func (s *stubSeckill) GetBuyerReservation(ctx context.Context, r *mallv1.BuyerReservationReq, _ ...grpc.CallOption) (*mallv1.VoucherReply, error) {
	s.tenant = r.TenantId
	s.activity = r.ActivityId
	if _, ok := ctx.Deadline(); !ok {
		panic("missing recovery RPC deadline")
	}
	return &mallv1.VoucherReply{Voucher: "M20261128000000000001", Status: "queued"}, s.err
}
func (s *stubSeckill) GetVoucher(_ context.Context, r *mallv1.VoucherReq, _ ...grpc.CallOption) (*mallv1.VoucherReply, error) {
	s.tenant = r.TenantId
	return &mallv1.VoucherReply{Voucher: r.Voucher, Status: "pending_payment", OrderNo: r.Voucher}, s.err
}

var _ SeckillClient = (*stubSeckill)(nil)

func seckillTestApp(t *testing.T, s SeckillClient) (*App, string) {
	t.Helper()
	fg := newFakeGateway(t)
	a := NewApp(Config{GatewayBase: fg.srv.URL}, nil, nil, nil, nil, nil, s)
	return a, fg.issue(t, 920901)
}
func seckillRequest(a *App, method, path, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	return w
}
func checkSeckillError(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var b struct {
		Code      string `json:"code"`
		Retryable bool   `json:"retryable"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	if w.Code != status || b.Code != code || b.Retryable {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}
func TestBuyReturns202WithVoucher(t *testing.T) {
	s := &stubSeckill{}
	a, tok := seckillTestApp(t, s)
	w := seckillRequest(a, "POST", "/api/v1/seckill/7/buy?tenant_id=1", tok)
	var b map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &b)
	if w.Code != 202 || b["status"] != "queued" || b["voucher"] == "" || s.tenant != 920901 || s.activity != 7 {
		t.Fatalf("got %d %s %+v", w.Code, w.Body.String(), s)
	}
}
func TestBuyMapsSeckillCodes(t *testing.T) {
	for _, code := range []mallerr.Code{mallerr.CodeSeckillNotOpen, mallerr.CodeSeckillSoldOut, mallerr.CodeSeckillDuplicate} {
		t.Run(string(code), func(t *testing.T) {
			a, tok := seckillTestApp(t, &stubSeckill{err: mallerr.ToGRPC(mallerr.E(code, false, "rejected"))})
			checkSeckillError(t, seckillRequest(a, "POST", "/api/v1/seckill/7/buy", tok), 409, string(code))
		})
	}
}
func TestVoucherTenantMismatchHidesExistence(t *testing.T) {
	a, tok := seckillTestApp(t, &stubSeckill{err: mallerr.ToGRPC(mallerr.E(mallerr.CodeVoucherNotFound, false, "not found"))})
	checkSeckillError(t, seckillRequest(a, "GET", "/api/v1/seckill/orders/M20261128000000000001", tok), 404, "MALL_40005")
}
func TestSeckillRoutesRequireSession(t *testing.T) {
	a, _ := seckillTestApp(t, &stubSeckill{})
	for _, p := range []struct{ method, path string }{{"GET", "/api/v1/seckill/activities"}, {"POST", "/api/v1/seckill/7/buy"}, {"GET", "/api/v1/seckill/orders/M20261128000000000001"}} {
		checkSeckillError(t, seckillRequest(a, p.method, p.path, ""), 401, "MALL_10001")
	}
}
func TestSeckillNilClientIs503(t *testing.T) {
	a, tok := seckillTestApp(t, nil)
	for _, p := range []struct{ method, path string }{{"GET", "/api/v1/seckill/activities"}, {"POST", "/api/v1/seckill/7/buy"}, {"GET", "/api/v1/seckill/orders/M20261128000000000001"}} {
		w := seckillRequest(a, p.method, p.path, tok)
		if w.Code != 503 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		var b map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &b)
		if b["code"] != "MALL_50003" {
			t.Fatal(b)
		}
	}
}
func TestSeckillMalformedPaths(t *testing.T) {
	a, tok := seckillTestApp(t, &stubSeckill{})
	for _, p := range []string{"/api/v1/seckill/0/buy", "/api/v1/seckill/-1/buy", "/api/v1/seckill/18446744073709551616/buy", "/api/v1/seckill/9007199254740992/buy", "/api/v1/seckill/orders/bogus", "/api/v1/seckill/orders/M20261328000000000001", "/api/v1/seckill/orders/M20261128000000000000", "/api/v1/seckill/orders/S20261128000000000000", "/api/v1/seckill/orders/S20261328000000000001", "/api/v1/seckill/orders/A20261128000000000001"} {
		m := http.MethodPost
		if strings.Contains(p, "/orders/") {
			m = http.MethodGet
		}
		checkSeckillError(t, seckillRequest(a, m, p, tok), 400, "MALL_10005")
	}
}
func TestSeckillListAndVoucherViews(t *testing.T) {
	s := &stubSeckill{}
	a, tok := seckillTestApp(t, s)
	w := seckillRequest(a, "GET", "/api/v1/seckill/activities", tok)
	var b struct {
		Items []struct {
			Goods  goodsJSON `json:"goods"`
			Remain int       `json:"remain"`
		}
	}
	_ = json.Unmarshal(w.Body.Bytes(), &b)
	if w.Code != 200 || len(b.Items) != 1 || b.Items[0].Goods.Type != "general" || b.Items[0].Remain != 2 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	w = seckillRequest(a, "GET", "/api/v1/seckill/orders/M20261128000000000001", tok)
	if w.Code != 200 || s.tenant != 920901 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	// A managed S voucher is a valid public shape; the ordinary M path is unchanged.
	w = seckillRequest(a, "GET", "/api/v1/seckill/orders/S20261128000000000001", tok)
	if w.Code != 200 {
		t.Fatalf("managed S voucher rejected: %d %s", w.Code, w.Body.String())
	}
}

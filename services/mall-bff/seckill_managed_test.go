package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	mallv1 "github.com/frostloom/my-market/gen/go/commerce"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type managedReservationSeckill struct {
	*stubSeckill
	voucher string
}

func (s *managedReservationSeckill) GetBuyerReservation(context.Context, *mallv1.BuyerReservationReq, ...grpc.CallOption) (*mallv1.VoucherReply, error) {
	return &mallv1.VoucherReply{Voucher: s.voucher, Status: "queued"}, nil
}

func TestManagedSeckillVoucherUsesJavaAuthority(t *testing.T) {
	voucher := "S20261216120000000001"
	reply := &mallv1.OrderReply{OrderNo: voucher, Status: "paid"}
	fx := newTestApp(t, func(cfg *Config) {
		cfg.CommerceEntry = "java"
		cfg.SeckillOrderAuthority = true
	})
	fx.ord.getOrder = func(_ context.Context, req *mallv1.GetOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
		if req.GetOrderNo() != voucher || req.GetTenantId() != 1 {
			return nil, status.Error(codes.NotFound, "not found")
		}
		return reply, nil
	}
	sk := &managedReservationSeckill{stubSeckill: &stubSeckill{}, voucher: voucher}
	fx.app.seckill = sk
	tok := fx.gw.issue(t, 1)
	rec := doReq(t, fx.app.Handler(), "GET", "/api/v1/seckill/orders/"+voucher, tok, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("voucher status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Voucher string `json:"voucher"`
		Status  string `json:"status"`
		OrderNo string `json:"order_no"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	// Stub Go seckill answers pending_payment; paid proves Java answered.
	if body.Status != "paid" || body.OrderNo != voucher {
		t.Fatalf("body=%+v", body)
	}

	// Buyer reservation recovery enriches the pending S voucher with Java state.
	rec = doReq(t, fx.app.Handler(), "GET", "/api/v1/seckill/7/reservation", tok, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("reservation status=%d body=%s", rec.Code, rec.Body.String())
	}
	body = struct {
		Voucher string `json:"voucher"`
		Status  string `json:"status"`
		OrderNo string `json:"order_no"`
	}{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Voucher != voucher || body.Status != "paid" || body.OrderNo != voucher {
		t.Fatalf("reservation body=%+v", body)
	}

	// Before Java creates the order, the Go pending view still answers queued.
	fx.ord.getOrder = func(context.Context, *mallv1.GetOrderReq, ...grpc.CallOption) (*mallv1.OrderReply, error) {
		return nil, status.Error(codes.NotFound, "pending create")
	}
	fx.app.seckill = &sQueuedSeckill{stubSeckill: &stubSeckill{}, voucher: voucher}
	rec = doReq(t, fx.app.Handler(), "GET", "/api/v1/seckill/orders/"+voucher, tok, "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"queued"`) {
		t.Fatalf("pending voucher status=%d body=%s", rec.Code, rec.Body.String())
	}
}

type sQueuedSeckill struct {
	*stubSeckill
	voucher string
}

func (s *sQueuedSeckill) GetVoucher(_ context.Context, r *mallv1.VoucherReq, _ ...grpc.CallOption) (*mallv1.VoucherReply, error) {
	return &mallv1.VoucherReply{Voucher: r.GetVoucher(), Status: "queued"}, nil
}

func TestManagedVoucherStatusMapping(t *testing.T) {
	cases := []struct {
		status string
		reason string
		want   string
	}{
		{"created", "", "pending_payment"},
		{"paid", "", "paid"},
		{"fulfilled", "", "fulfilled"},
		{"closed", "timeout", "timeout"},
		{"closed", "user", "cancelled"},
		{"refunding", "", "cancelled"},
		{"refunded", "", "cancelled"},
	}
	for _, tc := range cases {
		got := managedVoucherStatus(&mallv1.OrderReply{Status: tc.status, ClosedReason: tc.reason})
		if got != tc.want {
			t.Fatalf("status=%s reason=%s got=%s want=%s", tc.status, tc.reason, got, tc.want)
		}
	}
}

func TestJavaEntryKeepsManagedSeckillOrderRoutesOnBff(t *testing.T) {
	fx := newTestApp(t, func(cfg *Config) {
		cfg.CommerceEntry = "java"
		cfg.SeckillOrderAuthority = true
	})
	fx.ord.getOrder = func(_ context.Context, req *mallv1.GetOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
		return &mallv1.OrderReply{
			OrderNo:    req.GetOrderNo(),
			Status:     "created",
			AmountCent: 100,
		}, nil
	}
	tok := fx.gw.issue(t, 1)
	rec := doReq(t, fx.app.Handler(), "POST", "/api/v1/orders/S20261216120000000001/pay", tok, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("managed pay status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(fx.ord.beginPaymentCalls()) != 1 {
		t.Fatal("managed pay did not reach the Java order authority")
	}

	// Ordinary commerce paths stay refused under the Java entry.
	rec = doReq(t, fx.app.Handler(), "GET", "/api/v1/orders", tok, "", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/v1/orders = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	rec = doReq(t, fx.app.Handler(), "POST", "/api/v1/orders/M20261216120000000001/pay", tok, "", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("ordinary pay = %d, want 503: %s", rec.Code, rec.Body.String())
	}

	// Payment callbacks reach Java only for S vouchers under the Java entry.
	var marked []string
	fx.ord.markPaid = func(req *mallv1.MarkPaidReq) (*mallv1.OrderReply, error) {
		marked = append(marked, req.GetOrderNo())
		return &mallv1.OrderReply{OrderNo: req.GetOrderNo(), Status: "paid"}, nil
	}
	payload := `{"order_no":"S20261216120000000001","provider":"mock","provider_trade_no":"T1","paid":true,"amount_cent":100,"tenant_id":1}`
	sig := signPayload(t, []byte("test-pay-secret"), []byte(payload))
	rec = doReq(t, fx.app.Handler(), "POST", "/api/v1/payments/callback", "", payload,
		map[string]string{"X-Signature": sig})
	if rec.Code != http.StatusOK || len(marked) != 1 || marked[0] != "S20261216120000000001" {
		t.Fatalf("managed callback status=%d marked=%v body=%s", rec.Code, marked, rec.Body.String())
	}
	ordinary := `{"order_no":"M1","provider":"mock","provider_trade_no":"T2","paid":true,"amount_cent":100,"tenant_id":1}`
	sig = signPayload(t, []byte("test-pay-secret"), []byte(ordinary))
	rec = doReq(t, fx.app.Handler(), "POST", "/api/v1/payments/callback", "", ordinary,
		map[string]string{"X-Signature": sig})
	if rec.Code != http.StatusServiceUnavailable || len(marked) != 1 {
		t.Fatalf("ordinary callback status=%d marked=%v body=%s", rec.Code, marked, rec.Body.String())
	}
}

func TestManagedOrderWithoutAuthorityConfigStaysRefused(t *testing.T) {
	fx := newTestApp(t, func(cfg *Config) {
		cfg.CommerceEntry = "java"
		cfg.SeckillOrderAuthority = false
	})
	tok := fx.gw.issue(t, 1)
	rec := doReq(t, fx.app.Handler(), "POST", "/api/v1/orders/S20261216120000000001/pay", tok, "", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

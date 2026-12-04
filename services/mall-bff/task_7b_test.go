package main

// Task7b BFF callback test: the HTTP callback response carries the optional
// compensation_status returned by the order service (empty on ordinary success),
// while the order status stays the original value. No new price is submitted.

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
)

func TestTask7bCallbackReturnsCompensationStatus(t *testing.T) {
	fx := newTestApp(t, nil)
	fx.ord.markPaid = func(req *mallv1.MarkPaidReq) (*mallv1.OrderReply, error) {
		o := sampleOrder("created")
		o.OrderNo = req.GetOrderNo()
		o.CompensationStatus = "pending"
		return o, nil
	}
	payload := `{"order_no":"M1","provider":"mock","provider_trade_no":"T7B","paid":true,"amount_cent":6900,"tenant_id":1}`
	sig := signPayload(t, []byte("test-pay-secret"), []byte(payload))
	rec := doReq(t, fx.app.Handler(), "POST", "/api/v1/payments/callback", "", payload,
		map[string]string{"X-Signature": sig})
	if rec.Code != http.StatusOK {
		t.Fatalf("callback: HTTP = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var resp struct {
		OrderNo            string `json:"order_no"`
		Status             string `json:"status"`
		CompensationStatus string `json:"compensation_status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.OrderNo != "M1" || resp.Status != "created" || resp.CompensationStatus != "pending" {
		t.Fatalf("callback response = %+v want {M1 created pending}", resp)
	}
}

func TestTask7bCallbackOmitsEmptyCompensationStatus(t *testing.T) {
	fx := newTestApp(t, nil)
	fx.ord.markPaid = func(req *mallv1.MarkPaidReq) (*mallv1.OrderReply, error) {
		o := sampleOrder("paid")
		o.OrderNo = req.GetOrderNo()
		return o, nil
	}
	payload := `{"order_no":"M1","provider":"mock","provider_trade_no":"T7B2","paid":true,"amount_cent":6900,"tenant_id":1}`
	sig := signPayload(t, []byte("test-pay-secret"), []byte(payload))
	rec := doReq(t, fx.app.Handler(), "POST", "/api/v1/payments/callback", "", payload,
		map[string]string{"X-Signature": sig})
	if rec.Code != http.StatusOK {
		t.Fatalf("callback: HTTP = %d (body=%s)", rec.Code, rec.Body.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["compensation_status"]; ok {
		t.Fatalf("empty compensation_status must be omitted: %s", rec.Body.String())
	}
}

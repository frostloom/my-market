package main

// Task 6b1 BFF tests: strict managed pay confirmation and typed quote-changed
// error preservation. These use the existing in-process stubs (no SQL) and pin
// the exact wire contract.

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
)

func managedOrderReply(status string, version uint64, amount int64) *mallv1.OrderReply {
	o := sampleOrder(status)
	o.AmountCent = amount
	o.Quote = &mallv1.OrderQuote{
		Version: version, Phase: "promotion", AmountCent: amount,
		DiscountDeadlineMs: 1796000000000, PaymentDeadlineMs: 1796000000000 + 1800000,
	}
	return o
}

func Test6b1BFFPayStrictBody(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		status int
	}{
		{"missing-amount", `{"quote_version":1}`, 400},
		{"missing-version", `{"amount_cent":80}`, 400},
		{"unknown-field", `{"quote_version":1,"amount_cent":80,"x":1}`, 400},
		{"null-field", `{"quote_version":null,"amount_cent":80}`, 400},
		{"negative", `{"quote_version":1,"amount_cent":-1}`, 400},
		{"duplicate", `{"quote_version":1,"quote_version":2,"amount_cent":80}`, 400},
		{"trailing", `{"quote_version":1,"amount_cent":80}{"x":1}`, 400},
		{"overflow", `{"quote_version":1,"amount_cent":99999999999999999999}`, 400},
		{"bad-json", `not json`, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newTestApp(t, nil)
			prov := &recordingProvider{}
			fx.app.provider = prov
			tok := fx.gw.issue(t, 1)
			fx.ord.getOrder = func(_ context.Context, req *mallv1.GetOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
				return managedOrderReply("created", 1, 80), nil
			}
			rec := doReq(t, fx.app.Handler(), "POST", "/api/v1/orders/M1/pay", tok, tc.body, nil)
			if rec.Code != tc.status {
				t.Fatalf("HTTP=%d want %d body=%s", rec.Code, tc.status, rec.Body.String())
			}
			if len(fx.ord.beginPaymentCalls()) != 0 {
				t.Fatal("malformed body reached BeginPayment")
			}
			if prov.calls() != 0 {
				t.Fatal("malformed body scheduled a provider callback")
			}
		})
	}
}

func Test6b1BFFManagedPayRequiresConfirmation(t *testing.T) {
	fx := newTestApp(t, nil)
	prov := &recordingProvider{}
	fx.app.provider = prov
	tok := fx.gw.issue(t, 1)
	fx.ord.getOrder = func(_ context.Context, req *mallv1.GetOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
		return managedOrderReply("created", 2, 100), nil
	}
	// Empty body on a managed order: 409 + current quote, zero BeginPayment.
	rec := doReq(t, fx.app.Handler(), "POST", "/api/v1/orders/M1/pay", tok, "", nil)
	if rec.Code != 409 {
		t.Fatalf("HTTP=%d want 409 body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Code  string          `json:"code"`
		Quote json.RawMessage `json:"quote"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Code != "MALL_30009" || len(body.Quote) == 0 {
		t.Fatalf("body=%s err=%v", rec.Body.String(), err)
	}
	if len(fx.ord.beginPaymentCalls()) != 0 {
		t.Fatal("empty managed body reached BeginPayment")
	}
	if prov.calls() != 0 {
		t.Fatal("empty managed body scheduled a provider callback")
	}
}

func Test6b1BFFManagedPayStaleLocalConfirmation(t *testing.T) {
	fx := newTestApp(t, nil)
	prov := &recordingProvider{}
	fx.app.provider = prov
	tok := fx.gw.issue(t, 1)
	fx.ord.getOrder = func(_ context.Context, req *mallv1.GetOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
		return managedOrderReply("created", 2, 100), nil
	}
	// Version/amount from the stale pre-reprice quote: 409 without an RPC.
	rec := doReq(t, fx.app.Handler(), "POST", "/api/v1/orders/M1/pay", tok, `{"quote_version":1,"amount_cent":80}`, nil)
	if rec.Code != 409 {
		t.Fatalf("HTTP=%d want 409 body=%s", rec.Code, rec.Body.String())
	}
	if len(fx.ord.beginPaymentCalls()) != 0 {
		t.Fatal("stale confirmation reached BeginPayment")
	}
	if prov.calls() != 0 {
		t.Fatal("stale confirmation scheduled a provider callback")
	}
}

func Test6b1BFFManagedPayConfirmsAndUsesReplyQuote(t *testing.T) {
	fx := newTestApp(t, nil)
	tok := fx.gw.issue(t, 1)
	fx.ord.getOrder = func(_ context.Context, req *mallv1.GetOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
		return managedOrderReply("created", 2, 100), nil
	}
	fx.ord.beginPaymentHook = func(req *mallv1.BeginPaymentReq) (*mallv1.BeginPaymentReply, error) {
		// The reply quote (authoritative callback amount) differs from the stale
		// pre-read amount; the callback must use the reply's amount.
		return &mallv1.BeginPaymentReply{TradeNo: "MPQUOTE", Quote: &mallv1.OrderQuote{
			Version: 2, Phase: "ordinary", AmountCent: 100,
			DiscountDeadlineMs: 1796000000000, PaymentDeadlineMs: 1796000000000 + 1800000,
		}}, nil
	}
	ts := httptest.NewServer(fx.app.Handler())
	t.Cleanup(ts.Close)
	fx.app.cfg.CallbackSelfURL = ts.URL
	var mu sync.Mutex
	var cb callbackPayload
	fx.ord.markPaid = func(req *mallv1.MarkPaidReq) (*mallv1.OrderReply, error) {
		mu.Lock()
		cb = callbackPayload{OrderNo: req.GetOrderNo(), Provider: req.GetProvider(), TradeNo: req.GetProviderTradeNo(), Paid: req.GetPaid(), AmountCent: req.GetAmountCent(), TenantID: req.GetTenantId()}
		mu.Unlock()
		return managedOrderReply("paid", 2, 100), nil
	}

	rec := doReq(t, fx.app.Handler(), "POST", "/api/v1/orders/M1/pay", tok, `{"quote_version":2,"amount_cent":100}`, nil)
	if rec.Code != 200 {
		t.Fatalf("HTTP=%d want 200 body=%s", rec.Code, rec.Body.String())
	}
	begins := fx.ord.beginPaymentCalls()
	if len(begins) != 1 || begins[0].GetExpectedQuoteVersion() != 2 || begins[0].GetAmountCent() != 100 {
		t.Fatalf("BeginPaymentReq=%+v", begins)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		got := cb
		mu.Unlock()
		if got.TradeNo != "" || time.Now().After(deadline) {
			if got.AmountCent != 100 || got.TradeNo != "MPQUOTE" {
				t.Fatalf("callback payload=%+v", got)
			}
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func Test6b1BFFPayRPCQuoteChangedPreserved(t *testing.T) {
	fx := newTestApp(t, nil)
	prov := &recordingProvider{}
	fx.app.provider = prov
	tok := fx.gw.issue(t, 1)
	fx.ord.getOrder = func(_ context.Context, req *mallv1.GetOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
		return managedOrderReply("created", 1, 80), nil
	}
	fx.ord.beginPaymentHook = func(req *mallv1.BeginPaymentReq) (*mallv1.BeginPaymentReply, error) {
		// Order service crossed D: typed FailedPrecondition + ErrorInfo + quote.
		st := status.New(codes.FailedPrecondition, "报价已变更")
		with, err := st.WithDetails(
			&errdetails.ErrorInfo{Reason: "MALL_30009", Domain: "mall", Metadata: map[string]string{"retryable": "true"}},
			&mallv1.OrderQuote{Version: 2, Phase: "ordinary", AmountCent: 100,
				DiscountDeadlineMs: 1796000000000, PaymentDeadlineMs: 1796000000000 + 1800000},
		)
		if err != nil {
			t.Fatal(err)
		}
		return nil, with.Err()
	}
	resp := doReq(t, fx.app.Handler(), "POST", "/api/v1/orders/M1/pay", tok, `{"quote_version":1,"amount_cent":80}`, nil)
	if resp.Code != 409 {
		t.Fatalf("HTTP=%d want 409 body=%s", resp.Code, resp.Body.String())
	}
	var body struct {
		Code      string `json:"code"`
		Retryable bool   `json:"retryable"`
		Quote     struct {
			Version    uint64 `json:"version"`
			Phase      string `json:"phase"`
			AmountCent int64  `json:"amount_cent"`
		} `json:"quote"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != "MALL_30009" || !body.Retryable || body.Quote.Version != 2 || body.Quote.Phase != "ordinary" || body.Quote.AmountCent != 100 {
		t.Fatalf("body=%s", resp.Body.String())
	}
	if prov.calls() != 0 {
		t.Fatal("RPC quote-changed still scheduled a provider callback")
	}
}

func Test6b1BFFPayForeignCarrierRejected(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(t *testing.T) error
	}{
		{"foreign-domain", func(t *testing.T) error {
			st := status.New(codes.FailedPrecondition, "x")
			with, _ := st.WithDetails(
				&errdetails.ErrorInfo{Reason: "MALL_30009", Domain: "billing", Metadata: map[string]string{"retryable": "true"}},
				&mallv1.OrderQuote{Version: 2, Phase: "ordinary", AmountCent: 100, DiscountDeadlineMs: 1796000000000, PaymentDeadlineMs: 1796000000000 + 1800000},
			)
			return with.Err()
		}},
		{"duplicate-info", func(t *testing.T) error {
			st := status.New(codes.FailedPrecondition, "x")
			info := &errdetails.ErrorInfo{Reason: "MALL_30009", Domain: "mall", Metadata: map[string]string{"retryable": "true"}}
			with, _ := st.WithDetails(info, info,
				&mallv1.OrderQuote{Version: 2, Phase: "ordinary", AmountCent: 100, DiscountDeadlineMs: 1796000000000, PaymentDeadlineMs: 1796000000000 + 1800000})
			return with.Err()
		}},
		{"bad-quote", func(t *testing.T) error {
			st := status.New(codes.FailedPrecondition, "x")
			with, _ := st.WithDetails(
				&errdetails.ErrorInfo{Reason: "MALL_30009", Domain: "mall", Metadata: map[string]string{"retryable": "true"}},
				&mallv1.OrderQuote{Version: 2, Phase: "bogus", AmountCent: -1, DiscountDeadlineMs: 1, PaymentDeadlineMs: 2},
			)
			return with.Err()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newTestApp(t, nil)
			tok := fx.gw.issue(t, 1)
			fx.ord.getOrder = func(_ context.Context, req *mallv1.GetOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
				return managedOrderReply("created", 1, 80), nil
			}
			fx.ord.beginPaymentHook = func(req *mallv1.BeginPaymentReq) (*mallv1.BeginPaymentReply, error) {
				return nil, tc.build(t)
			}
			rec := doReq(t, fx.app.Handler(), "POST", "/api/v1/orders/M1/pay", tok, `{"quote_version":1,"amount_cent":80}`, nil)
			if rec.Code == 200 {
				t.Fatalf("unsafe carrier accepted: %s", rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), `"quote"`) {
				t.Fatalf("unvalidated carrier injected a quote: %s", rec.Body.String())
			}
		})
	}
}

func Test6b1BFFOrdinaryBodylessPayStillWorks(t *testing.T) {
	fx := newTestApp(t, nil)
	tok := fx.gw.issue(t, 1)
	fx.ord.getOrder = func(_ context.Context, req *mallv1.GetOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
		return sampleOrder("created"), nil // Quote=nil (ordinary)
	}
	rec := doReq(t, fx.app.Handler(), "POST", "/api/v1/orders/M1/pay", tok, "", nil)
	if rec.Code != 200 {
		t.Fatalf("ordinary bodyless pay HTTP=%d body=%s", rec.Code, rec.Body.String())
	}
	begins := fx.ord.beginPaymentCalls()
	if len(begins) != 1 || begins[0].GetExpectedQuoteVersion() != 0 {
		t.Fatalf("ordinary begin=%+v", begins)
	}
}

func Test6b1BFFOrderJSONQuote(t *testing.T) {
	fx := newTestApp(t, nil)
	tok := fx.gw.issue(t, 1)
	fx.ord.getOrder = func(_ context.Context, req *mallv1.GetOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
		return managedOrderReply("created", 3, 100), nil
	}
	rec := doReq(t, fx.app.Handler(), "GET", "/api/v1/orders/M1", tok, "", nil)
	if rec.Code != 200 {
		t.Fatalf("HTTP=%d", rec.Code)
	}
	var ord struct {
		Quote *struct {
			Version uint64 `json:"version"`
			Phase   string `json:"phase"`
		} `json:"quote"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ord); err != nil || ord.Quote == nil || ord.Quote.Version != 3 {
		t.Fatalf("body=%s err=%v", rec.Body.String(), err)
	}
}

// Test6b1BFFOrderJSONQuoteNullForLegacy pins the ordinary/legacy null quote.
func Test6b1BFFOrderJSONQuoteNullForLegacy(t *testing.T) {
	fx := newTestApp(t, nil)
	tok := fx.gw.issue(t, 1)
	fx.ord.getOrder = func(_ context.Context, req *mallv1.GetOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
		return sampleOrder("created"), nil
	}
	rec := doReq(t, fx.app.Handler(), "GET", "/api/v1/orders/M1", tok, "", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"quote":null`) {
		t.Fatalf("body=%s", rec.Body.String())
	}
}

var _ = mallerr.CodeQuoteChanged

// Test6b1Fix1BFFManagedPaidEmptyBodyIdempotent pins M1: an already paid/fulfilled
// managed order retried without a body returns the idempotent 200 with zero
// BeginPayment and provider calls. Created managed empty body stays 409.
func Test6b1Fix1BFFManagedPaidEmptyBodyIdempotent(t *testing.T) {
	for _, status := range []string{"paid", "fulfilled"} {
		t.Run(status, func(t *testing.T) {
			fx := newTestApp(t, nil)
			prov := &recordingProvider{}
			fx.app.provider = prov
			tok := fx.gw.issue(t, 1)
			fx.ord.getOrder = func(_ context.Context, req *mallv1.GetOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
				return managedOrderReply(status, 2, 100), nil
			}
			rec := doReq(t, fx.app.Handler(), "POST", "/api/v1/orders/M1/pay", tok, "", nil)
			if rec.Code != 200 {
				t.Fatalf("%s empty-body pay HTTP=%d want 200 body=%s", status, rec.Code, rec.Body.String())
			}
			if len(fx.ord.beginPaymentCalls()) != 0 {
				t.Fatal("paid/fulfilled empty body reached BeginPayment")
			}
			if prov.calls() != 0 {
				t.Fatal("paid/fulfilled empty body scheduled a provider callback")
			}
		})
	}
	// Created managed order with an empty body still requires confirmation.
	fx := newTestApp(t, nil)
	tok := fx.gw.issue(t, 1)
	fx.ord.getOrder = func(_ context.Context, req *mallv1.GetOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
		return managedOrderReply("created", 2, 100), nil
	}
	rec := doReq(t, fx.app.Handler(), "POST", "/api/v1/orders/M1/pay", tok, "", nil)
	if rec.Code != 409 {
		t.Fatalf("created managed empty body HTTP=%d want 409 body=%s", rec.Code, rec.Body.String())
	}
	if len(fx.ord.beginPaymentCalls()) != 0 {
		t.Fatal("created managed empty body reached BeginPayment")
	}
}

// recordingProvider counts ScheduleCallback invocations (409 paths must not
// schedule any provider callback).
type recordingProvider struct {
	mu   sync.Mutex
	n    int
	seen []callbackPayload
}

func (p *recordingProvider) ScheduleCallback(cb callbackPayload) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.n++
	p.seen = append(p.seen, cb)
}

func (p *recordingProvider) calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.n
}

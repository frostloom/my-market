package main

import (
	"context"
	"net/http/httptest"
	"net/url"
	"testing"

	mallv1 "github.com/frostloom/my-market/gen/go/commerce"
	"github.com/gin-gonic/gin"
	"google.golang.org/grpc"
)

// TestRoutedOrderClientSplitsManagedAndLegacyAuthorities prevents a gray
// cutover from sending an S voucher's payment to the old order writer while
// ordinary orders still use it.
func TestRoutedOrderClientSplitsManagedAndLegacyAuthorities(t *testing.T) {
	legacy := &stubOrder{}
	java := &stubOrder{}
	var legacyOrders, javaOrders int
	legacy.getOrder = func(context.Context, *mallv1.GetOrderReq, ...grpc.CallOption) (*mallv1.OrderReply, error) {
		legacyOrders++
		return &mallv1.OrderReply{OrderNo: "M20261212120000000001"}, nil
	}
	java.getOrder = func(_ context.Context, req *mallv1.GetOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
		javaOrders++
		return &mallv1.OrderReply{OrderNo: req.GetOrderNo()}, nil
	}
	java.markPaid = func(req *mallv1.MarkPaidReq) (*mallv1.OrderReply, error) {
		return &mallv1.OrderReply{OrderNo: req.GetOrderNo(), Status: "paid"}, nil
	}

	routed := newRoutedOrderClient(legacy, java)
	managed, err := routed.GetOrder(context.Background(), &mallv1.GetOrderReq{
		TenantId: 7, OrderNo: "S20261212120000000001",
	})
	if err != nil || managed.GetOrderNo() != "S20261212120000000001" {
		t.Fatalf("managed GetOrder = %+v, %v", managed, err)
	}
	ordinary, err := routed.GetOrder(context.Background(), &mallv1.GetOrderReq{
		TenantId: 7, OrderNo: "M20261212120000000001",
	})
	if err != nil || ordinary.GetOrderNo() != "M20261212120000000001" {
		t.Fatalf("ordinary GetOrder = %+v, %v", ordinary, err)
	}
	if javaOrders != 1 || legacyOrders != 1 {
		t.Fatalf("GetOrder routes java=%d legacy=%d", javaOrders, legacyOrders)
	}

	begin, err := routed.BeginPayment(context.Background(), &mallv1.BeginPaymentReq{
		TenantId: 7, OrderNo: "S20261212120000000001", AmountCent: 100,
	})
	if err != nil || begin.GetTradeNo() == "" {
		t.Fatalf("managed BeginPayment = %+v, %v", begin, err)
	}
	if len(java.beginPaymentCalls()) != 1 || len(legacy.beginPaymentCalls()) != 0 {
		t.Fatal("managed BeginPayment reached the legacy authority")
	}
	paid, err := routed.MarkPaid(context.Background(), &mallv1.MarkPaidReq{
		TenantId: 7, OrderNo: "S20261212120000000001", Provider: "mock",
		ProviderTradeNo: begin.GetTradeNo(), AmountCent: 100, Paid: true,
	})
	if err != nil || paid.GetStatus() != "paid" {
		t.Fatalf("managed MarkPaid = %+v, %v", paid, err)
	}
	if len(java.markPaidCalls()) != 1 || len(legacy.markPaidCalls()) != 0 {
		t.Fatal("managed MarkPaid reached the legacy authority")
	}
}

// TestRoutedOrderClientRoutesManagedCancelToJava prevents a cancel from
// returning stock through the old writer after payment moved.
func TestRoutedOrderClientRoutesManagedCancelToJava(t *testing.T) {
	java := &stubOrder{cancelOrderHook: func(req *mallv1.CancelOrderReq) (*mallv1.OrderReply, error) {
		return &mallv1.OrderReply{OrderNo: req.GetOrderNo(), Status: "closed", ClosedReason: "released"}, nil
	}}
	routed := newRoutedOrderClient(&stubOrder{}, java)

	reply, err := routed.CancelOrder(context.Background(), &mallv1.CancelOrderReq{
		TenantId: 7, OrderNo: "S20261212120000000001",
	})
	if err != nil || reply.GetStatus() != "closed" || reply.GetClosedReason() != "released" {
		t.Fatalf("managed CancelOrder = %+v, %v", reply, err)
	}
}

// TestRoutedOrderClientRoutesManagedRefundToJava prevents a refund from
// silently falling back to the old writer.
func TestRoutedOrderClientRoutesManagedRefundToJava(t *testing.T) {
	java := &stubOrder{refundOrderHook: func(req *mallv1.RefundOrderReq) (*mallv1.RefundReply, error) {
		return &mallv1.RefundReply{Status: "refunding", RefundCent: 100}, nil
	}}
	routed := newRoutedOrderClient(&stubOrder{}, java)

	reply, err := routed.RefundOrder(context.Background(), &mallv1.RefundOrderReq{
		TenantId: 7, OrderNo: "S20261212120000000001",
	})
	if err != nil || reply.GetStatus() != "refunding" || reply.GetRefundCent() != 100 {
		t.Fatalf("managed RefundOrder = %+v, %v", reply, err)
	}
}

func TestRoutedOrderClientMergesAndPaginatesBothAuthorities(t *testing.T) {
	legacy := &stubOrder{}
	java := &stubOrder{}
	var legacySecond, javaSecond string
	legacy.listOrdersHook = func(req *mallv1.ListOrdersReq) (*mallv1.ListOrdersReply, error) {
		if req.GetPage().GetCursor() != "" {
			legacySecond = req.GetPage().GetCursor()
			return &mallv1.ListOrdersReply{}, nil
		}
		return &mallv1.ListOrdersReply{
			Items: []*mallv1.OrderReply{
				listOrder("M20261212100000000001", "2026-12-12T10:00:00Z", "legacy-1"),
				listOrder("M20261212090000000001", "2026-12-12T09:00:00Z", "legacy-2"),
			},
			NextCursor: "legacy-page-2",
			HasMore:    true,
		}, nil
	}
	java.listOrdersHook = func(req *mallv1.ListOrdersReq) (*mallv1.ListOrdersReply, error) {
		if req.GetPage().GetCursor() != "" {
			javaSecond = req.GetPage().GetCursor()
			return &mallv1.ListOrdersReply{}, nil
		}
		return &mallv1.ListOrdersReply{
			Items: []*mallv1.OrderReply{
				listOrder("S20261212093000000001", "2026-12-12T09:30:00Z", "java-1"),
				listOrder("S20261212080000000001", "2026-12-12T08:00:00Z", "java-2"),
			},
			NextCursor: "java-page-2",
			HasMore:    true,
		}, nil
	}
	routed := newRoutedOrderClient(legacy, java)

	first, err := routed.ListOrders(context.Background(), &mallv1.ListOrdersReq{
		TenantId: 7, Page: &mallv1.PageReq{PageSize: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.GetItems()) != 2 || first.GetItems()[0].GetOrderNo() != "M20261212100000000001" ||
		first.GetItems()[1].GetOrderNo() != "S20261212093000000001" || !first.GetHasMore() {
		t.Fatalf("first merged page=%+v", first)
	}

	_, err = routed.ListOrders(context.Background(), &mallv1.ListOrdersReq{
		TenantId: 7,
		Page:     &mallv1.PageReq{PageSize: 2, Cursor: first.GetNextCursor()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if legacySecond != "legacy-1" || javaSecond != "java-1" {
		t.Fatalf("source cursors legacy=%q java=%q", legacySecond, javaSecond)
	}
}

func listOrder(orderNo, createdAt, cursor string) *mallv1.OrderReply {
	return &mallv1.OrderReply{OrderNo: orderNo, Status: "created", CreatedAt: createdAt,
		Cursor: cursor}
}

func TestOrderListEndpointAcceptsHybridCursor(t *testing.T) {
	cursor, err := encodeHybridOrderCursor(hybridCursor{Legacy: "legacy-1", Seckill: "java-1"})
	if err != nil {
		t.Fatal(err)
	}
	// parseOrderPageReq is the HTTP boundary that otherwise accepts only the
	// ordinary mallpage cursor shape.
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest("GET", "/orders?page_size=2&cursor="+url.QueryEscape(cursor), nil)

	page, err := parseOrderPageReq(c)
	if err != nil {
		t.Fatal(err)
	}
	if page.GetCursor() != cursor || page.GetPageSize() != 2 {
		t.Fatalf("page=%+v", page)
	}
}

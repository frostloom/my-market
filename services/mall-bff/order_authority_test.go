package main

import (
	"context"
	"testing"

	mallv1 "github.com/frostloom/my-market/gen/go/commerce"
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

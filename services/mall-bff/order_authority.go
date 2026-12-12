package main

import (
	"context"
	"strings"

	mallv1 "github.com/frostloom/my-market/gen/go/commerce"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// routedOrderClient keeps ordinary orders on the legacy writer while an
// explicitly cut-over S-voucher payment uses Java Trade.
type routedOrderClient struct {
	legacy  OrderClient
	seckill OrderClient
}

func newRoutedOrderClient(legacy, seckill OrderClient) OrderClient {
	return &routedOrderClient{legacy: legacy, seckill: seckill}
}

func (r *routedOrderClient) CreateCartOrder(ctx context.Context, in *mallv1.CreateCartOrderReq, opts ...grpc.CallOption) (*mallv1.OrderReply, error) {
	return r.legacy.CreateCartOrder(ctx, in, opts...)
}

func (r *routedOrderClient) CreateRechargeOrder(ctx context.Context, in *mallv1.CreateRechargeOrderReq, opts ...grpc.CallOption) (*mallv1.OrderReply, error) {
	return r.legacy.CreateRechargeOrder(ctx, in, opts...)
}

func (r *routedOrderClient) GetOrder(ctx context.Context, in *mallv1.GetOrderReq, opts ...grpc.CallOption) (*mallv1.OrderReply, error) {
	if isManagedSeckillOrder(in.GetOrderNo()) {
		return r.seckill.GetOrder(ctx, in, opts...)
	}
	return r.legacy.GetOrder(ctx, in, opts...)
}

func (r *routedOrderClient) ListOrders(ctx context.Context, in *mallv1.ListOrdersReq, opts ...grpc.CallOption) (*mallv1.ListOrdersReply, error) {
	return r.legacy.ListOrders(ctx, in, opts...)
}

func (r *routedOrderClient) MarkPaid(ctx context.Context, in *mallv1.MarkPaidReq, opts ...grpc.CallOption) (*mallv1.OrderReply, error) {
	if isManagedSeckillOrder(in.GetOrderNo()) {
		return r.seckill.MarkPaid(ctx, in, opts...)
	}
	return r.legacy.MarkPaid(ctx, in, opts...)
}

func (r *routedOrderClient) BeginPayment(ctx context.Context, in *mallv1.BeginPaymentReq, opts ...grpc.CallOption) (*mallv1.BeginPaymentReply, error) {
	if isManagedSeckillOrder(in.GetOrderNo()) {
		return r.seckill.BeginPayment(ctx, in, opts...)
	}
	return r.legacy.BeginPayment(ctx, in, opts...)
}

func (r *routedOrderClient) CancelOrder(ctx context.Context, in *mallv1.CancelOrderReq, opts ...grpc.CallOption) (*mallv1.OrderReply, error) {
	if isManagedSeckillOrder(in.GetOrderNo()) {
		return nil, status.Error(codes.Unimplemented,
			"managed seckill cancellation is not available on the Java authority")
	}
	return r.legacy.CancelOrder(ctx, in, opts...)
}

func (r *routedOrderClient) RefundOrder(ctx context.Context, in *mallv1.RefundOrderReq, opts ...grpc.CallOption) (*mallv1.RefundReply, error) {
	if isManagedSeckillOrder(in.GetOrderNo()) {
		return nil, status.Error(codes.Unimplemented,
			"managed seckill refund is not available on the Java authority")
	}
	return r.legacy.RefundOrder(ctx, in, opts...)
}

func (r *routedOrderClient) GetCart(ctx context.Context, in *mallv1.GetCartReq, opts ...grpc.CallOption) (*mallv1.CartReply, error) {
	return r.legacy.GetCart(ctx, in, opts...)
}

func (r *routedOrderClient) AddCart(ctx context.Context, in *mallv1.AddCartReq, opts ...grpc.CallOption) (*mallv1.CartReply, error) {
	return r.legacy.AddCart(ctx, in, opts...)
}

func (r *routedOrderClient) PatchCartQty(ctx context.Context, in *mallv1.PatchCartQtyReq, opts ...grpc.CallOption) (*mallv1.CartReply, error) {
	return r.legacy.PatchCartQty(ctx, in, opts...)
}

func (r *routedOrderClient) RemoveCart(ctx context.Context, in *mallv1.RemoveCartReq, opts ...grpc.CallOption) (*mallv1.CartReply, error) {
	return r.legacy.RemoveCart(ctx, in, opts...)
}

func isManagedSeckillOrder(orderNo string) bool {
	return strings.HasPrefix(orderNo, "S")
}

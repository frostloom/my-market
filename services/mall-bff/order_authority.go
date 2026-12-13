package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"sort"
	"strings"
	"time"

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
	size := int(in.GetPage().GetPageSize())
	if size <= 0 {
		size = 20
	}
	if size > 50 {
		size = 50
	}
	cursor, err := decodeHybridOrderCursor(in.GetPage().GetCursor())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid hybrid order cursor")
	}
	legacy, err := r.legacy.ListOrders(ctx, &mallv1.ListOrdersReq{
		TenantId: in.GetTenantId(),
		Page:     &mallv1.PageReq{Cursor: cursor.Legacy, PageSize: int32(size)},
	}, opts...)
	if err != nil {
		return nil, err
	}
	seckill, err := r.seckill.ListOrders(ctx, &mallv1.ListOrdersReq{
		TenantId: in.GetTenantId(),
		Page:     &mallv1.PageReq{Cursor: cursor.Seckill, PageSize: int32(size)},
	}, opts...)
	if err != nil {
		return nil, err
	}
	merged := append(append([]*mallv1.OrderReply{}, legacy.GetItems()...), seckill.GetItems()...)
	sort.SliceStable(merged, func(i, j int) bool {
		left, right := orderTime(merged[i]), orderTime(merged[j])
		if !left.Equal(right) {
			return left.After(right)
		}
		return merged[i].GetOrderNo() > merged[j].GetOrderNo()
	})
	hasMore := len(merged) > size || legacy.GetHasMore() || seckill.GetHasMore()
	if len(merged) > size {
		merged = merged[:size]
	}
	next := hybridCursor{Legacy: cursor.Legacy, Seckill: cursor.Seckill}
	for _, item := range merged {
		if isManagedSeckillOrder(item.GetOrderNo()) {
			next.Seckill = item.GetCursor()
		} else {
			next.Legacy = item.GetCursor()
		}
	}
	nextCursor := ""
	if hasMore {
		nextCursor, err = encodeHybridOrderCursor(next)
		if err != nil {
			return nil, status.Error(codes.Internal, "encode hybrid order cursor")
		}
	}
	return &mallv1.ListOrdersReply{Items: merged, NextCursor: nextCursor, HasMore: hasMore}, nil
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
		return r.seckill.CancelOrder(ctx, in, opts...)
	}
	return r.legacy.CancelOrder(ctx, in, opts...)
}

func (r *routedOrderClient) RefundOrder(ctx context.Context, in *mallv1.RefundOrderReq, opts ...grpc.CallOption) (*mallv1.RefundReply, error) {
	if isManagedSeckillOrder(in.GetOrderNo()) {
		return r.seckill.RefundOrder(ctx, in, opts...)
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

type hybridCursor struct {
	Legacy  string `json:"legacy,omitempty"`
	Seckill string `json:"seckill,omitempty"`
}

func decodeHybridOrderCursor(cursor string) (hybridCursor, error) {
	if cursor == "" {
		return hybridCursor{}, nil
	}
	if !strings.HasPrefix(cursor, "h1.") {
		return hybridCursor{}, status.Error(codes.InvalidArgument, "not a hybrid order cursor")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(cursor, "h1."))
	if err != nil {
		return hybridCursor{}, err
	}
	var decoded hybridCursor
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return hybridCursor{}, err
	}
	return decoded, nil
}

func encodeHybridOrderCursor(cursor hybridCursor) (string, error) {
	raw, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return "h1." + base64.RawURLEncoding.EncodeToString(raw), nil
}

func orderTime(order *mallv1.OrderReply) time.Time {
	at, err := time.Parse(time.RFC3339Nano, order.GetCreatedAt())
	if err != nil {
		return time.Time{}
	}
	return at
}

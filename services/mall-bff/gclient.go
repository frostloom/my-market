// gclient.go：下游 gRPC 客户端接口化。
//
// 设计取舍（报告已注明）：选择"generated client 接口化"而非"generated server 桩"——
// 接口方法签名与 mall-gen 生成 client 完全一致，真实 client 直接满足接口，
// 测试用函数字段桩（httptest 直驱 gin 引擎，无需 bufconn/grpc server）。
// bff 业务代码只依赖这两个接口 + 错误经 mallerr.FromGRPC 还原载体。
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/frostloom/my-market/gen/go/commerce"
	"github.com/frostloom/my-market/pkg/controlplane"
)

// GoodsClient 商品域下游（mall-goods :9111）。签名与 mallv1.GoodsServiceClient 一致。
type GoodsClient interface {
	ListCategories(ctx context.Context, in *emptypb.Empty, opts ...grpc.CallOption) (*mallv1.ListCategoriesReply, error)
	ListGoods(ctx context.Context, in *mallv1.ListGoodsReq, opts ...grpc.CallOption) (*mallv1.ListGoodsReply, error)
	GetGoods(ctx context.Context, in *mallv1.GetGoodsReq, opts ...grpc.CallOption) (*mallv1.GoodsItem, error)
}

// OrderClient 订单/购物车/支付落账下游（mall-order :9112）。签名与
// mallv1.OrderServiceClient 一致。
type OrderClient interface {
	CreateCartOrder(ctx context.Context, in *mallv1.CreateCartOrderReq, opts ...grpc.CallOption) (*mallv1.OrderReply, error)
	CreateRechargeOrder(ctx context.Context, in *mallv1.CreateRechargeOrderReq, opts ...grpc.CallOption) (*mallv1.OrderReply, error)
	GetOrder(ctx context.Context, in *mallv1.GetOrderReq, opts ...grpc.CallOption) (*mallv1.OrderReply, error)
	ListOrders(ctx context.Context, in *mallv1.ListOrdersReq, opts ...grpc.CallOption) (*mallv1.ListOrdersReply, error)
	MarkPaid(ctx context.Context, in *mallv1.MarkPaidReq, opts ...grpc.CallOption) (*mallv1.OrderReply, error)
	BeginPayment(ctx context.Context, in *mallv1.BeginPaymentReq, opts ...grpc.CallOption) (*mallv1.BeginPaymentReply, error)
	CancelOrder(ctx context.Context, in *mallv1.CancelOrderReq, opts ...grpc.CallOption) (*mallv1.OrderReply, error)
	RefundOrder(ctx context.Context, in *mallv1.RefundOrderReq, opts ...grpc.CallOption) (*mallv1.RefundReply, error)
	GetCart(ctx context.Context, in *mallv1.GetCartReq, opts ...grpc.CallOption) (*mallv1.CartReply, error)
	AddCart(ctx context.Context, in *mallv1.AddCartReq, opts ...grpc.CallOption) (*mallv1.CartReply, error)
	PatchCartQty(ctx context.Context, in *mallv1.PatchCartQtyReq, opts ...grpc.CallOption) (*mallv1.CartReply, error)
	RemoveCart(ctx context.Context, in *mallv1.RemoveCartReq, opts ...grpc.CallOption) (*mallv1.CartReply, error)
}

// SeckillClient 秒杀域下游（mall-seckill :9113）。
type SeckillClient interface {
	ListActivities(context.Context, *mallv1.ListActivitiesReq, ...grpc.CallOption) (*mallv1.ListActivitiesReply, error)
	Buy(context.Context, *mallv1.BuyReq, ...grpc.CallOption) (*mallv1.BuyReply, error)
	GetVoucher(context.Context, *mallv1.VoucherReq, ...grpc.CallOption) (*mallv1.VoucherReply, error)
	GetBuyerReservation(context.Context, *mallv1.BuyerReservationReq, ...grpc.CallOption) (*mallv1.VoucherReply, error)
}

// SeckillAdminClient is the independent management capability. It is a separate
// interface so the existing user-facing SeckillClient stubs are not forced to
// implement internal admin RPCs.
type SeckillAdminClient interface {
	ConfigurePromotion(context.Context, *mallv1.ConfigurePromotionReq, ...grpc.CallOption) (*mallv1.PromotionReply, error)
	ListPromotionActivities(context.Context, *mallv1.ListPromotionActivitiesReq, ...grpc.CallOption) (*mallv1.ListPromotionActivitiesReply, error)
	StopPromotion(context.Context, *mallv1.StopPromotionReq, ...grpc.CallOption) (*mallv1.PromotionReply, error)
	ListFailedSeckillTasks(context.Context, *mallv1.ListFailedSeckillTasksReq, ...grpc.CallOption) (*mallv1.ListFailedSeckillTasksReply, error)
	RequeueSeckillTask(context.Context, *mallv1.RequeueSeckillTaskReq, ...grpc.CallOption) (*mallv1.SeckillTaskReply, error)
}

// AdminOrderClient is the independent order-task recovery capability. The
// existing OrderClient interface stays unchanged for user-facing stubs.
type AdminOrderClient interface {
	ListFailedOrderTasks(context.Context, *mallv1.ListFailedOrderTasksReq, ...grpc.CallOption) (*mallv1.ListFailedOrderTasksReply, error)
	RequeueOrderTask(context.Context, *mallv1.RequeueOrderTaskReq, ...grpc.CallOption) (*mallv1.OrderTaskReply, error)
}

// Replace caller-provided token metadata rather than appending a second value;
// other metadata survives and no caller can override the BFF's internal secret.
func seckillTokenUnaryClient(secret string) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		md, _ := metadata.FromOutgoingContext(ctx)
		md = md.Copy()
		md.Set(controlplane.MetadataKey, secret)
		return invoker(metadata.NewOutgoingContext(ctx, md), method, req, reply, cc, opts...)
	}
}
func validInternalToken(secret string) bool {
	if secret == "" || strings.TrimSpace(secret) != secret {
		return false
	}
	for _, r := range secret {
		if r <= ' ' || r > '~' {
			return false
		}
	}
	return true
}

func dialSeckill(addr, secret string) (SeckillClient, func(), error) {
	conn, close, err := dialSeckillConn(addr, secret)
	if err != nil {
		return nil, nil, err
	}
	return mallv1.NewSeckillServiceClient(conn), close, nil
}

// dialSeckillConn builds the internal-token-fenced connection once; both the user
// client and the independent admin capability share it.
func dialSeckillConn(addr, secret string) (*grpc.ClientConn, func(), error) {
	if !validInternalToken(secret) {
		return nil, nil, errors.New("mall-bff: valid CONTROL_PLANE_TOKEN required for seckill")
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithUnaryInterceptor(seckillTokenUnaryClient(secret)))
	if err != nil {
		return nil, nil, err
	}
	return conn, func() { _ = conn.Close() }, nil
}

// DialSeckillAdmin returns the management capability plus the user client over
// one fenced connection.
func DialSeckillAdmin(addr, secret string) (SeckillAdminClient, SeckillClient, func(), error) {
	conn, close, err := dialSeckillConn(addr, secret)
	if err != nil {
		return nil, nil, nil, err
	}
	return mallv1.NewSeckillServiceClient(conn), mallv1.NewSeckillServiceClient(conn), close, nil
}

// DialAdminOrder returns the order-task recovery capability over its own fenced
// connection; the token is replaced, never appended.
func DialAdminOrder(addr, secret string) (AdminOrderClient, func(), error) {
	if !validInternalToken(secret) {
		return nil, nil, errors.New("mall-bff: valid CONTROL_PLANE_TOKEN required for order admin")
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithUnaryInterceptor(seckillTokenUnaryClient(secret)))
	if err != nil {
		return nil, nil, err
	}
	return mallv1.NewOrderServiceClient(conn), func() { _ = conn.Close() }, nil
}

// dialSeckillOrderAuthority opens the Java Trade OrderService with the same
// exactly-one control token used by the Go seckill consumer.
func dialSeckillOrderAuthority(addr, secret string) (OrderClient, func(), error) {
	conn, closeFn, err := dialSeckillConn(addr, secret)
	if err != nil {
		return nil, nil, err
	}
	return mallv1.NewOrderServiceClient(conn), closeFn, nil
}

// 编译期守卫：生成 client 满足接口（签名漂移在编译期暴露）。
var (
	_ SeckillAdminClient = mallv1.NewSeckillServiceClient(nil)
	_ AdminOrderClient   = mallv1.NewOrderServiceClient(nil)
	_ SeckillClient      = mallv1.NewSeckillServiceClient(nil)
	_ GoodsClient        = mallv1.NewGoodsServiceClient(nil)
	_ OrderClient        = mallv1.NewOrderServiceClient(nil)
)

// dialGoods / dialOrder 建立 gRPC 连接（进程内复用单连接；非阻塞握手，
// 首个 RPC 时才真正建连——下游暂不可达不阻塞 bff 起服）。
//
// 两个下游都要求业务调用带服务身份，所以连接挂 serviceAuthUnaryClient：
// token 来自 Keycloak client-credentials，缓存到临近过期。health/reflection
// 在服务端匿名，BFF 不调它们。
func dialGoods(addr string, token func(context.Context) (string, error), tlsConfig *tls.Config) (GoodsClient, func(), error) {
	transportCredentials := credentials.TransportCredentials(insecure.NewCredentials())
	if tlsConfig != nil {
		transportCredentials = credentials.NewTLS(tlsConfig)
	}
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(transportCredentials),
		grpc.WithUnaryInterceptor(serviceAuthUnaryClient(token)))
	if err != nil {
		return nil, nil, err
	}
	return mallv1.NewGoodsServiceClient(conn), func() { _ = conn.Close() }, nil
}

func dialOrder(addr string, token func(context.Context) (string, error)) (OrderClient, func(), error) {
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(serviceAuthUnaryClient(token)))
	if err != nil {
		return nil, nil, err
	}
	return mallv1.NewOrderServiceClient(conn), func() { _ = conn.Close() }, nil
}

// rpcTimeout 下游调用统一超时（契约 5xxx：超时→MALL_50002、不可达→MALL_50003，
// 由 mw_errors 按 gRPC 码映射；这里只给 ctx 上界）。
const rpcTimeout = 5 * time.Second

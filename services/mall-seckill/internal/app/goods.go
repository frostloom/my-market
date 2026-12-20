package app

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/frostloom/my-market/gen/go/commerce"
	"github.com/frostloom/my-market/libs/go/servicecall"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

type GoodsSource interface {
	GetGoods(context.Context, *mallv1.GetGoodsReq, ...grpc.CallOption) (*mallv1.GoodsItem, error)
}

var _ GoodsSource = mallv1.NewGoodsServiceClient(nil)

type goodsClient struct {
	mallv1.GoodsServiceClient
	health healthpb.HealthClient
}

// Ping checks health rather than assuming grpc.NewClient completed a handshake.
func (g *goodsClient) Ping(ctx context.Context) error {
	reply, err := g.health.Check(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		return err
	}
	if reply.Status != healthpb.HealthCheckResponse_SERVING {
		return errors.New("goods is not serving")
	}
	return nil
}

// DialGoods is nonblocking like the BFF's client. Main explicitly calls Ping
// with a deadline before exposing readiness; the returned closure owns the conn.
func DialGoods(addr string) (GoodsSource, func(), error) {
	if strings.TrimSpace(addr) == "" {
		return nil, nil, errors.New("goods address is required")
	}
	// The goods service verifies every business call, so the seckill service
	// presents its own service identity rather than calling unauthenticated.
	// Health checks stay anonymous and are unaffected by the interceptor.
	service, err := servicecall.FromEnv(os.Getenv)
	if err != nil {
		return nil, nil, err
	}
	tlsConfig, err := goodsClientTLSConfigFromEnv(addr)
	if err != nil {
		return nil, nil, err
	}
	transportCredentials := credentials.TransportCredentials(insecure.NewCredentials())
	if tlsConfig != nil {
		transportCredentials = credentials.NewTLS(tlsConfig)
	}
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(transportCredentials),
		grpc.WithUnaryInterceptor(service.UnaryClientInterceptor()))
	if err != nil {
		return nil, nil, err
	}
	return &goodsClient{GoodsServiceClient: mallv1.NewGoodsServiceClient(conn), health: healthpb.NewHealthClient(conn)}, func() { _ = conn.Close() }, nil
}

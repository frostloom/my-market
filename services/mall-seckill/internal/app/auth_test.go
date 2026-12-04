package app_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/app"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

func TestSeckillBusinessRPCRequiresExactlyOneControlToken(t *testing.T) {
	for _, secret := range []string{"", "test-control-token"} {
		t.Run(secret, func(t *testing.T) {
			rdb := redisFixture(t)
			warm(t, rdb, activity, 10)
			svc := service(&countingSource{}, rdb, &fakeProducer{}, &fakeGoods{})
			ln := bufconn.Listen(1 << 20)
			gs := grpc.NewServer(grpc.UnaryInterceptor(app.SeckillControlTokenInterceptor(secret)))
			mallv1.RegisterSeckillServiceServer(gs, app.NewGRPCServer(svc))
			hs := health.NewServer()
			hs.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
			healthpb.RegisterHealthServer(gs, hs)
			go func() { _ = gs.Serve(ln) }()
			t.Cleanup(gs.Stop)
			conn, err := grpc.NewClient("passthrough:///buf", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return ln.Dial() }))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			client := mallv1.NewSeckillServiceClient(conn)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			for _, tokens := range [][]string{nil, {""}, {"wrong"}, {"test-control-token", "test-control-token"}, {"wrong", "test-control-token"}} {
				callCtx := metadata.NewOutgoingContext(ctx, metadata.MD{controlplane.MetadataKey: tokens})
				calls := []func() error{
					func() error {
						_, e := client.Buy(callCtx, &mallv1.BuyReq{ActivityId: activity, TenantId: tenant})
						return e
					},
					func() error {
						_, e := client.GetVoucher(callCtx, &mallv1.VoucherReq{Voucher: voucher, TenantId: tenant})
						return e
					},
					func() error { _, e := client.ListActivities(callCtx, &mallv1.ListActivitiesReq{}); return e },
					func() error {
						_, e := client.GetBuyerReservation(callCtx, &mallv1.BuyerReservationReq{ActivityId: activity, TenantId: tenant})
						return e
					},
				}
				for _, call := range calls {
					if e := call(); status.Code(e) != codes.Unauthenticated {
						t.Fatalf("token-count=%d err=%v", len(tokens), e)
					}
				}
			}
			if _, e := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{}); e != nil {
				t.Fatal("health gated", e)
			}
			authed := metadata.AppendToOutgoingContext(ctx, controlplane.MetadataKey, "test-control-token")
			reply, e := client.Buy(authed, &mallv1.BuyReq{ActivityId: activity, TenantId: tenant})
			if secret == "" {
				if status.Code(e) != codes.Unauthenticated {
					t.Fatal(e)
				}
				return
			}
			if e != nil || reply.GetVoucher() == "" {
				t.Fatal(reply, e)
			}
			if _, e = client.GetVoucher(authed, &mallv1.VoucherReq{Voucher: reply.GetVoucher(), TenantId: tenant}); e != nil {
				t.Fatal(e)
			}
			reservation, e := client.GetBuyerReservation(authed, &mallv1.BuyerReservationReq{ActivityId: activity, TenantId: tenant})
			if e != nil || reservation.GetVoucher() != reply.GetVoucher() {
				t.Fatal(reservation, e)
			}
			checkReservation(t, rdb, activity, 9, true)
		})
	}
}

func TestValidateSeckillControlTokenRejectsUnconfigured(t *testing.T) {
	for _, v := range []string{"", " ", " token", "token ", "token\n"} {
		if _, e := app.ValidateControlToken(v); e == nil {
			t.Fatal("invalid token accepted")
		}
	}
	if v, e := app.ValidateControlToken("valid-test-token"); e != nil || v != "valid-test-token" {
		t.Fatal(e)
	}
}

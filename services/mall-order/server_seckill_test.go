package main

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

const task5TestToken = "task5-test-only-token"

func task5InternalContext() context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs(controlplane.MetadataKey, task5TestToken))
}

func TestSeckillRPCTokenRequiredBeforeSQL(t *testing.T) {
	for _, tc := range []struct {
		name, configured string
		values           []string
	}{
		{"missing", task5TestToken, nil}, {"wrong", task5TestToken, []string{"wrong"}},
		{"empty", task5TestToken, []string{""}}, {"unconfigured", "", []string{task5TestToken}},
		{"ambiguous", task5TestToken, []string{task5TestToken, "wrong"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newOrderServer(nil, tc.configured) // any SQL access would panic
			ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{controlplane.MetadataKey: tc.values})
			_, err := s.CreateSeckillOrder(ctx, nil)
			if status.Code(err) != codes.Unauthenticated {
				t.Fatalf("create=%v", err)
			}
			_, err = s.GetSeckillOrderState(ctx, nil)
			if status.Code(err) != codes.Unauthenticated {
				t.Fatalf("state=%v", err)
			}
			_, err = s.ExpireSeckillOrder(ctx, nil)
			if status.Code(err) != codes.Unauthenticated {
				t.Fatalf("expire=%v", err)
			}
		})
	}
}

func TestSeckillRPCValidationBeforeNarrowing(t *testing.T) {
	s := newOrderServer(&Store{}, task5TestToken)
	for _, item := range []int32{0, 3, 257, -255} {
		_, err := s.CreateSeckillOrder(task5InternalContext(), &mallv1.CreateSeckillOrderReq{ItemType: item})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("item=%d err=%v", item, err)
		}
	}
	_, err := s.CreateSeckillOrder(task5InternalContext(), nil)
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("nil=%v", err)
	}
}

func TestSeckillRPCGeneratedClientAndLegacyAuthCompatibility(t *testing.T) {
	s, g := seckillFixture(t)
	server := grpc.NewServer()
	mallv1.RegisterOrderServiceServer(server, newOrderServer(s, task5TestToken))
	listener := bufconn.Listen(1024 * 1024)
	go server.Serve(listener)
	t.Cleanup(func() { server.Stop(); listener.Close() })
	conn, err := grpc.NewClient("passthrough:///task5", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	client := mallv1.NewOrderServiceClient(conn)
	ctx := metadata.AppendToOutgoingContext(context.Background(), controlplane.MetadataKey, task5TestToken)
	v := ownedSeckillVoucher(t, s)
	req := &mallv1.CreateSeckillOrderReq{TenantId: seckillTestTenant, Voucher: v, GoodsId: g, PriceCent: 123, FaceValueCent: 456, BonusCent: 7, ItemType: 2}
	if _, err := client.CreateSeckillOrder(context.Background(), req); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unauth create=%v", err)
	}
	o, err := client.CreateSeckillOrder(ctx, req)
	if err != nil || o.GetOrderNo() != v || o.GetAmountCent() != 123 {
		t.Fatalf("create=%+v %v", o, err)
	}
	replay, err := client.CreateSeckillOrder(ctx, req)
	if err != nil || replay.GetOrderNo() != v {
		t.Fatalf("replay=%+v %v", replay, err)
	}
	state, err := client.GetSeckillOrderState(ctx, &mallv1.GetSeckillOrderStateReq{OrderNo: v})
	if err != nil || !state.GetExists() || state.GetStatus() != "created" || state.GetKind() != 3 {
		t.Fatalf("state=%+v %v", state, err)
	}
	expiry, err := client.ExpireSeckillOrder(ctx, &mallv1.ExpireSeckillOrderReq{OrderNo: v})
	if err != nil || expiry.GetExpired() || expiry.GetStatus() != "created" {
		t.Fatalf("fresh=%+v %v", expiry, err)
	}
	// Existing RPCs remain callable without the control token.
	legacy, err := client.GetOrder(context.Background(), &mallv1.GetOrderReq{TenantId: seckillTestTenant, OrderNo: v})
	if err != nil || legacy.GetOrderNo() != v {
		t.Fatalf("legacy auth changed=%+v %v", legacy, err)
	}
	req.TenantId++
	if _, err := client.CreateSeckillOrder(ctx, req); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("snapshot conflict=%v", err)
	}
	ageSeckillOrder(t, s, v, 16*time.Minute)
	expiry, err = client.ExpireSeckillOrder(ctx, &mallv1.ExpireSeckillOrderReq{OrderNo: v})
	if err != nil || !expiry.GetExpired() || expiry.GetClosedReason() != "timeout" {
		t.Fatalf("expiry=%+v %v", expiry, err)
	}
	if stockOf(t, s, g) != 17 {
		t.Fatal("RPC mutated goods.stock")
	}
}

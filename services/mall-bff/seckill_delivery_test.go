package main

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestBuyerReservationRouteUsesSessionIdentityAndShape(t *testing.T) {
	s := &stubSeckill{}
	a, token := seckillTestApp(t, s)
	w := seckillRequest(a, "GET", "/api/v1/seckill/7/reservation?tenant_id=1", token)
	if w.Code != 200 || s.tenant != 920901 || s.activity != 7 {
		t.Fatal(w.Code, w.Body.String(), s)
	}
	checkSeckillError(t, seckillRequest(a, "GET", "/api/v1/seckill/7/reservation", ""), 401, "MALL_10001")
	for _, id := range []string{"0", "-1", "bad", "9007199254740992"} {
		checkSeckillError(t, seckillRequest(a, "GET", "/api/v1/seckill/"+id+"/reservation", token), 400, "MALL_10005")
	}
	s.err = status.Error(codes.Unavailable, "backend unavailable")
	if w := seckillRequest(a, "GET", "/api/v1/seckill/7/reservation", token); w.Code != 503 {
		t.Fatal(w.Code)
	}
}

func TestUncertainBuyHTTPErrorCanRecoverViaReservation(t *testing.T) {
	s := &stubSeckill{err: status.Error(codes.Unavailable, "publish uncertain")}
	a, token := seckillTestApp(t, s)
	if w := seckillRequest(a, "POST", "/api/v1/seckill/7/buy", token); w.Code != 503 {
		t.Fatal(w.Code, w.Body.String())
	}
	s.err = nil
	w := seckillRequest(a, "GET", "/api/v1/seckill/7/reservation", token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"queued"`) || !strings.Contains(w.Body.String(), `"voucher":"M20261128000000000001"`) {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestSeckillClientTokenReplacesMetadata(t *testing.T) {
	original := metadata.Pairs(controlplane.MetadataKey, "untrusted", controlplane.MetadataKey, "second", "other", "kept")
	ctx := metadata.NewOutgoingContext(context.Background(), original)
	invoked := false
	err := seckillTokenUnaryClient("configured")(ctx, "/mall.v1.SeckillService/Buy", nil, nil, nil, func(call context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		invoked = true
		md, _ := metadata.FromOutgoingContext(call)
		if got := md.Get(controlplane.MetadataKey); len(got) != 1 || got[0] != "configured" {
			t.Fatal(got)
		}
		if md.Get("other")[0] != "kept" {
			t.Fatal(md)
		}
		return nil
	})
	if err != nil || !invoked || len(original.Get(controlplane.MetadataKey)) != 2 {
		t.Fatal(err, original)
	}
	for _, secret := range []string{"", " ", " token", "token\n"} {
		if _, close, e := dialSeckill("127.0.0.1:1", secret); e == nil {
			if close != nil {
				close()
			}
			t.Fatal("invalid secret accepted")
		}
	}
}

type tokenSeckillStub struct {
	mallv1.UnimplementedSeckillServiceServer
}

func (tokenSeckillStub) Buy(ctx context.Context, in *mallv1.BuyReq) (*mallv1.BuyReply, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	values := md.Get(controlplane.MetadataKey)
	if len(values) != 1 || !controlplane.Valid(values[0], "configured") {
		return nil, status.Error(codes.Unauthenticated, "required")
	}
	return &mallv1.BuyReply{Voucher: "M20261128000000000001", Status: "queued"}, nil
}
func TestDialSeckillAuthenticatesActualRPC(t *testing.T) {
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	gs := grpc.NewServer()
	mallv1.RegisterSeckillServiceServer(gs, tokenSeckillStub{})
	go func() { _ = gs.Serve(ln) }()
	defer gs.Stop()
	client, close, e := dialSeckill(ln.Addr().String(), "configured")
	if e != nil {
		t.Fatal(e)
	}
	defer close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, controlplane.MetadataKey, "spoof", controlplane.MetadataKey, "another")
	reply, e := client.Buy(ctx, &mallv1.BuyReq{ActivityId: 7, TenantId: 1})
	if e != nil || reply.GetVoucher() == "" {
		t.Fatal(reply, e)
	}
}

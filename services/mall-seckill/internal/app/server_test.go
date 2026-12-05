package app_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/gen/go/commerce"
	"github.com/frostloom/my-market/services/mall-seckill/internal/app"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/test/bufconn"
)

func TestGRPCServerTransport(t *testing.T) {
	rdb := redisFixture(t)
	warm(t, rdb, activity, 10)
	src := &countingSource{}
	svc := service(src, rdb, &fakeProducer{}, &fakeGoods{})
	ln := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	mallv1.RegisterSeckillServiceServer(gs, app.NewGRPCServer(svc))
	go func() { _ = gs.Serve(ln) }()
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient("passthrough:///buf", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return ln.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client := mallv1.NewSeckillServiceClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	reply, err := client.Buy(ctx, &mallv1.BuyReq{ActivityId: activity, TenantId: tenant})
	if err != nil || reply.Status != "queued" || reply.Voucher == "" {
		t.Fatalf("reply=%v err=%v", reply, err)
	}
	ticket, err := client.GetVoucher(ctx, &mallv1.VoucherReq{Voucher: reply.Voucher, TenantId: tenant})
	if err != nil || ticket.Status != "queued" {
		t.Fatalf("ticket=%v err=%v", ticket, err)
	}
	list, err := client.ListActivities(ctx, &mallv1.ListActivitiesReq{})
	if err != nil || list == nil {
		t.Fatalf("list=%v err=%v", list, err)
	}
	for _, req := range []*mallv1.BuyReq{{ActivityId: 0, TenantId: tenant}, {ActivityId: activity, TenantId: 0}} {
		_, err = client.Buy(ctx, req)
		code, retry, ok := mallerr.FromGRPC(err)
		if !ok || code != mallerr.CodeInvalidParam || retry {
			t.Fatalf("transport=%v %v %v err=%v", code, retry, ok, err)
		}
	}
	_, err = client.Buy(ctx, &mallv1.BuyReq{ActivityId: activity, TenantId: tenant})
	code, _, ok := mallerr.FromGRPC(err)
	if !ok || code != mallerr.CodeSeckillDuplicate {
		t.Fatalf("duplicate=%v", err)
	}
	// Direct nil request entrypoints use generated nil-safe getters, not panics.
	_, err = app.NewGRPCServer(svc).Buy(ctx, nil)
	code, _, ok = mallerr.FromGRPC(err)
	if !ok || code != mallerr.CodeInvalidParam {
		t.Fatalf("nil buy=%v", err)
	}
	_, err = app.NewGRPCServer(svc).GetVoucher(ctx, nil)
	code, _, ok = mallerr.FromGRPC(err)
	if !ok || code != mallerr.CodeInvalidParam {
		t.Fatalf("nil voucher=%v", err)
	}
	_, err = app.NewGRPCServer(nil).Buy(ctx, &mallv1.BuyReq{ActivityId: activity, TenantId: tenant})
	code, retry, ok := mallerr.FromGRPC(err)
	if !ok || code != mallerr.CodeUpstreamUnavailable || !retry {
		t.Fatalf("nil service=%v", err)
	}
	_ = rdb.Close()
	_, err = client.Buy(ctx, &mallv1.BuyReq{ActivityId: activity, TenantId: tenant + 1})
	code, retry, ok = mallerr.FromGRPC(err)
	if !ok || code != mallerr.CodeUpstreamUnavailable || !retry {
		t.Fatalf("backend=%v", err)
	}
}

type goodsServer struct {
	mallv1.UnimplementedGoodsServiceServer
}

func (goodsServer) GetGoods(_ context.Context, in *mallv1.GetGoodsReq) (*mallv1.GoodsItem, error) {
	return &mallv1.GoodsItem{Id: in.Id, Name: "RPC goods", Type: 1}, nil
}
// serviceIdentity configures the process env so DialGoods can mint a service
// token. The token endpoint answers any client; this test asserts the dial and
// readiness behaviour, not the realm.
func serviceIdentity(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"svc-token","token_type":"Bearer","expires_in":60}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("MARKET_OIDC_ISSUER", srv.URL)
	t.Setenv("MARKET_SERVICE_CLIENT_ID", "mall-seckill")
	t.Setenv("MARKET_SERVICE_CLIENT_SECRET", "test-secret")
}

func TestDialGoodsAndReadiness(t *testing.T) {
	serviceIdentity(t)
	if _, close, err := app.DialGoods(""); err == nil {
		if close != nil {
			close()
		}
		t.Fatal("empty address accepted")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	mallv1.RegisterGoodsServiceServer(gs, goodsServer{})
	hs := health.NewServer()
	hs.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(gs, hs)
	go func() { _ = gs.Serve(ln) }()
	defer gs.Stop()
	goods, close, err := app.DialGoods(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	item, err := goods.GetGoods(ctx, &mallv1.GetGoodsReq{Id: 9113})
	if err != nil || item.Id != 9113 {
		t.Fatalf("item=%v err=%v", item, err)
	}
	ping, ok := goods.(interface{ Ping(context.Context) error })
	if !ok {
		t.Fatal("production goods client has no readiness check")
	}
	if err := ping.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	hs.SetServingStatus("", healthpb.HealthCheckResponse_NOT_SERVING)
	if err := ping.Ping(ctx); err == nil {
		t.Fatal("NOT_SERVING is not ready")
	}
}

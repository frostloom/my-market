package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/gen/go/commerce"
	"github.com/frostloom/my-market/services/mall-seckill/internal/consumer"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/segmentio/kafka-go"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

func TestConsumerMissingTokenFailsBeforeDependencies(t *testing.T) {
	t.Setenv(controlplane.Env, " ")
	t.Setenv("MARKET_MYSQL_DSN", "not-valid-dsn")
	if err := run(); err == nil || !strings.Contains(err.Error(), controlplane.Env) {
		t.Fatalf("err=%v", err)
	}
}
func TestConsumerBoundedDSNAndHealth(t *testing.T) {
	if _, err := boundedDSN(""); err == nil {
		t.Fatal("empty DSN accepted")
	}
	dsn, err := boundedDSN("root:private@tcp(127.0.0.1:1)/test?timeout=30s&readTimeout=30s&writeTimeout=30s")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(dsn, "30s") {
		t.Fatal("timeouts not bounded")
	}
	r := &readiness{}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/healthz", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal(w.Code)
	}
	r.ready.Store(true)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/healthz", nil))
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := checkDependencies(ctx, time.Second, func(ctx context.Context) error { return ctx.Err() }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type tokenOrders struct {
	mallv1.UnimplementedOrderServiceServer
}

func (*tokenOrders) CreateSeckillOrder(context.Context, *mallv1.CreateSeckillOrderReq) (*mallv1.OrderReply, error) {
	return &mallv1.OrderReply{}, nil
}
func (*tokenOrders) GetSeckillOrderState(context.Context, *mallv1.GetSeckillOrderStateReq) (*mallv1.SeckillOrderStateReply, error) {
	return &mallv1.SeckillOrderStateReply{}, nil
}
func (*tokenOrders) ExpireSeckillOrder(context.Context, *mallv1.ExpireSeckillOrderReq) (*mallv1.ExpireSeckillOrderReply, error) {
	return &mallv1.ExpireSeckillOrderReply{}, nil
}
// serviceIdentity configures the process env so dialOrders can mint a service
// token. The token endpoint answers any client; the test asserts the control
// token fence, not the realm.
func serviceIdentity(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"svc-token","token_type":"Bearer","expires_in":60}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("MARKET_OIDC_ISSUER", srv.URL)
	t.Setenv("MARKET_SERVICE_CLIENT_ID", "seckill-consumer")
	t.Setenv("MARKET_SERVICE_CLIENT_SECRET", "test-secret")
}

func TestConsumerSignedDialExactlyOneTokenAllThreeRPCs(t *testing.T) {
	serviceIdentity(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	calls := make(chan []string, 3)
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		calls <- md.Get(controlplane.MetadataKey)
		return next(ctx, req)
	}))
	mallv1.RegisterOrderServiceServer(server, &tokenOrders{})
	go server.Serve(ln)
	defer server.Stop()
	if _, err := dialOrders(ln.Addr().String(), ""); err == nil {
		t.Fatal("empty token dial accepted")
	}
	conn, err := dialOrders(ln.Addr().String(), "test-token")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client := mallv1.NewOrderServiceClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ctx = metadata.NewOutgoingContext(ctx, metadata.Pairs(controlplane.MetadataKey, "old", controlplane.MetadataKey, "ambiguous"))
	if _, err := client.CreateSeckillOrder(ctx, &mallv1.CreateSeckillOrderReq{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetSeckillOrderState(ctx, &mallv1.GetSeckillOrderStateReq{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ExpireSeckillOrder(ctx, &mallv1.ExpireSeckillOrderReq{}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		tokens := <-calls
		if len(tokens) != 1 || tokens[0] != "test-token" {
			t.Fatalf("tokens=%v", tokens)
		}
	}
}
func TestConsumerComposeTokenInjected(t *testing.T) {
	data, err := os.ReadFile("../../../../deploy/compose/docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(data), "  mall-seckill-consumer:")
	if !ok {
		t.Fatal("consumer missing")
	}
	section, _, _ = strings.Cut(section, "\n  #")
	if !strings.Contains(section, "CONTROL_PLANE_TOKEN: ${CONTROL_PLANE_TOKEN:?") {
		t.Fatal("consumer token injection missing")
	}
}
func TestConsumerStatusCountersAndSQLFailure(t *testing.T) {
	st, rdb, _ := storetest.New(t)
	h := consumer.NewHandler(st, rdb, nil)
	if err := h.Handle(context.Background(), kafka.Message{Value: []byte("invalid")}); err != nil {
		t.Fatal(err)
	}
	ready := &readiness{}
	ready.ready.Store(true)
	endpoint := statusHandler(st, h, ready)
	w := httptest.NewRecorder()
	endpoint.ServeHTTP(w, httptest.NewRequest("GET", "/status", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"poison":1`) || !strings.Contains(w.Body.String(), `"outbox_pending":0`) || !strings.Contains(w.Body.String(), `"compensation_pending":0`) {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if err := st.DB().Exec("DROP TABLE seckill_outbox").Error; err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	endpoint.ServeHTTP(w, httptest.NewRequest("GET", "/status", nil))
	if w.Code != http.StatusServiceUnavailable || ready.ready.Load() {
		t.Fatalf("status=%d ready=%v", w.Code, ready.ready.Load())
	}
}

func TestConsumerKafkaConfigRejectsInvalidAndClosedReader(t *testing.T) {
	if _, err := consumer.NewKafkaFetcher([]string{""}, "group", "topic"); err == nil {
		t.Fatal("empty broker accepted")
	}
	f, err := consumer.NewKafkaFetcher([]string{"127.0.0.1:1"}, "group", "topic")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Ping(context.Background()); err == nil {
		t.Fatal("closed reader ready")
	}
}

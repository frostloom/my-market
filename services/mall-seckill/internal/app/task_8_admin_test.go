package app_test

// Task8 app acceptance: a real bufconn gRPC server WITHOUT the interceptor. Each
// admin method must self-check exactly one control token before any SQL work, and
// must never fall through to a business RPC when unauthenticated.

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/app"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

// countingAdmin records every source call so a rejected request can prove it
// performed zero SQL-facing work.
type countingAdmin struct {
	configure, stop, list, get, failed, requeue atomic.Int64
	operator                                    atomic.Value
	stopAt                                      atomic.Int64
	missing                                     func() bool
	requeueErr                                  error
}

func (c *countingAdmin) ConfigurePromotion(_ context.Context, goodsID, version uint64, cfg store.PromotionConfig, operator string) (*store.ActivityRow, error) {
	c.configure.Add(1)
	c.operator.Store(operator)
	return &store.ActivityRow{ID: 71, GoodsID: goodsID}, nil
}
func (c *countingAdmin) StopPromotion(_ context.Context, id, version uint64, now time.Time) error {
	c.stop.Add(1)
	c.stopAt.Store(now.UnixMilli())
	return nil
}
func (c *countingAdmin) ListManagedPromotions(context.Context, uint64, int, uint64) ([]store.ManagedPromotionView, error) {
	c.list.Add(1)
	return []store.ManagedPromotionView{{ActivityID: 71, GoodsID: 811, PromotionState: 2, StartAtMs: 1, EndAtMs: 2, EffectiveDeadlineMs: 2, PromotionVersion: 1, SaleModeVersion: 2, AllocationSource: "finite_goods"}}, nil
}
func (c *countingAdmin) GetManagedPromotion(_ context.Context, id uint64) (*store.ManagedPromotionView, error) {
	c.get.Add(1)
	if c.missing != nil && c.missing() {
		return nil, nil
	}
	return &store.ManagedPromotionView{ActivityID: id, GoodsID: 811, PromotionState: 2, StartAtMs: 1, EndAtMs: 2, EffectiveDeadlineMs: 2, PromotionVersion: 2, SaleModeVersion: 3, AllocationSource: "finite_goods"}, nil
}
func (c *countingAdmin) ListFailedManagedCreates(context.Context, uint64, int) ([]store.FailedManagedCreate, error) {
	c.failed.Add(1)
	return []store.FailedManagedCreate{{TaskID: 5, Kind: "managed_create", ActivityID: 71, Voucher: "M202612011200008888", Generation: 2, LastError: "conflict", OriginalPayload: []byte(`{"a":1}`)}}, nil
}
func (c *countingAdmin) RequeueManagedCreateKind(context.Context, string, uint64, uint64, string, string) error {
	c.requeue.Add(1)
	if c.requeueErr != nil {
		return c.requeueErr
	}
	return nil
}

func (c *countingAdmin) total() int64 {
	return c.configure.Load() + c.stop.Load() + c.list.Load() + c.get.Load() + c.failed.Load() + c.requeue.Load()
}

func task8Server(t *testing.T, admin app.PromotionAdminSource, token string) (mallv1.SeckillServiceClient, *grpc.Server) {
	return task8ServerWithClock(t, admin, token, nil)
}

func task8ServerWithClock(t *testing.T, admin app.PromotionAdminSource, token string, clock func() time.Time) (mallv1.SeckillServiceClient, *grpc.Server) {
	t.Helper()
	rdb := redisFixture(t)
	warm(t, rdb, activity, 10)
	svc := service(&countingSource{}, rdb, &fakeProducer{}, &fakeGoods{})
	ln := bufconn.Listen(1 << 20)
	// No interceptor: the server methods themselves must reject bad tokens.
	gs := grpc.NewServer()
	mallv1.RegisterSeckillServiceServer(gs, app.NewGRPCServerWithAdmin(svc, admin, token, clock))
	go func() { _ = gs.Serve(ln) }()
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient("passthrough:///buf", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return ln.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return mallv1.NewSeckillServiceClient(conn), gs
}

func adminCalls(client mallv1.SeckillServiceClient, ctx context.Context) []error {
	var errs []error
	_, e := client.ConfigurePromotion(ctx, &mallv1.ConfigurePromotionReq{GoodsId: 811, SeckillPriceCent: 90, Quantity: 3, StartAtMs: 1, EndAtMs: 2, Operator: "ops"})
	errs = append(errs, e)
	_, e = client.StopPromotion(ctx, &mallv1.StopPromotionReq{ActivityId: 71, ExpectedPromotionVersion: 1, Operator: "ops"})
	errs = append(errs, e)
	_, e = client.ListPromotionActivities(ctx, &mallv1.ListPromotionActivitiesReq{Limit: 10})
	errs = append(errs, e)
	_, e = client.ListFailedSeckillTasks(ctx, &mallv1.ListFailedSeckillTasksReq{Kind: "managed_create", Limit: 10})
	errs = append(errs, e)
	_, e = client.RequeueSeckillTask(ctx, &mallv1.RequeueSeckillTaskReq{Kind: "managed_create", TaskId: 5, Operator: "ops", Reason: "r"})
	errs = append(errs, e)
	return errs
}

func TestTask8AdminRPCRequiresExactlyOneControlToken(t *testing.T) {
	for _, secret := range []string{"", "task8-control-token"} {
		t.Run(secret, func(t *testing.T) {
			admin := &countingAdmin{}
			client, _ := task8Server(t, admin, secret)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for _, tokens := range [][]string{nil, {""}, {"wrong"}, {"task8-control-token", "task8-control-token"}, {"wrong", "task8-control-token"}} {
				callCtx := metadata.NewOutgoingContext(ctx, metadata.MD{controlplane.MetadataKey: tokens})
				for _, e := range adminCalls(client, callCtx) {
					if status.Code(e) != codes.Unauthenticated {
						t.Fatalf("secret=%q tokens=%d err=%v", secret, len(tokens), e)
					}
				}
			}
			if admin.total() != 0 {
				t.Fatalf("rejected admin calls reached the source: %d", admin.total())
			}
			if secret == "" {
				return
			}
			authed := metadata.AppendToOutgoingContext(ctx, controlplane.MetadataKey, "task8-control-token")
			reply, err := client.ConfigurePromotion(authed, &mallv1.ConfigurePromotionReq{GoodsId: 811, SeckillPriceCent: 90, Quantity: 3, StartAtMs: 1, EndAtMs: 2, Operator: "admin-alice"})
			if err != nil || reply.GetActivityId() != 71 || reply.GetPromotionState() != "active" || reply.GetEffectiveDeadlineMs() != 2 {
				t.Fatalf("configure=%v %v", reply, err)
			}
			if admin.operator.Load() != "admin-alice" || admin.configure.Load() != 1 {
				t.Fatalf("operator=%v configure=%d", admin.operator.Load(), admin.configure.Load())
			}
			list, err := client.ListPromotionActivities(authed, &mallv1.ListPromotionActivitiesReq{Limit: 10})
			if err != nil || len(list.GetItems()) != 1 || list.GetItems()[0].GetAllocationSource() != "finite_goods" {
				t.Fatalf("list=%v %v", list, err)
			}
			failed, err := client.ListFailedSeckillTasks(authed, &mallv1.ListFailedSeckillTasksReq{Kind: "managed_create", Limit: 10})
			if err != nil || len(failed.GetItems()) != 1 || string(failed.GetItems()[0].GetOriginalPayload()) != `{"a":1}` || failed.GetItems()[0].GetVoucher() == "" {
				t.Fatalf("failed=%v %v", failed, err)
			}
			if _, err := client.RequeueSeckillTask(authed, &mallv1.RequeueSeckillTaskReq{Kind: "managed_create", TaskId: 5, Operator: "ops", Reason: "r"}); err != nil {
				t.Fatal(err)
			}
			// Unknown kinds are rejected before any source call.
			before := admin.total()
			_, err = client.ListFailedSeckillTasks(authed, &mallv1.ListFailedSeckillTasksReq{Kind: "restock", Limit: 10})
			if code, _, ok := mallerr.FromGRPC(err); !ok || code != mallerr.CodeInvalidParam {
				t.Fatalf("kind list err=%v", err)
			}
			_, err = client.RequeueSeckillTask(authed, &mallv1.RequeueSeckillTaskReq{Kind: "restock", TaskId: 5, Operator: "ops", Reason: "r"})
			if code, _, ok := mallerr.FromGRPC(err); !ok || code != mallerr.CodeInvalidParam {
				t.Fatalf("kind requeue err=%v", err)
			}
			if admin.total() != before {
				t.Fatalf("unknown kinds reached the source")
			}
		})
	}
}

func TestTask8AdminWithoutSourceIs503(t *testing.T) {
	rdb := redisFixture(t)
	warm(t, rdb, activity, 10)
	svc := service(&countingSource{}, rdb, &fakeProducer{}, &fakeGoods{})
	ln := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	mallv1.RegisterSeckillServiceServer(gs, app.NewGRPCServerWithAdmin(svc, nil, "task8-control-token", nil))
	go func() { _ = gs.Serve(ln) }()
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient("passthrough:///buf", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return ln.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, controlplane.MetadataKey, "task8-control-token")
	_, err = mallv1.NewSeckillServiceClient(conn).ListPromotionActivities(ctx, &mallv1.ListPromotionActivitiesReq{Limit: 10})
	if code, retry, ok := mallerr.FromGRPC(err); !ok || code != mallerr.CodeUpstreamUnavailable || !retry {
		t.Fatalf("no-source err=%v", err)
	}
	// The legacy constructor keeps business RPCs working and admin 503.
	legacy := app.NewGRPCServer(svc)
	if _, err := legacy.ListActivities(ctx, &mallv1.ListActivitiesReq{}); err != nil {
		t.Fatal(err)
	}
	_, err = legacy.ListPromotionActivities(ctx, &mallv1.ListPromotionActivitiesReq{Limit: 10})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("legacy admin err=%v", err)
	}
}

func TestTask8StopUsesServerClockNotClientInput(t *testing.T) {
	admin := &countingAdmin{}
	client, _ := task8ServerWithClock(t, admin, "task8-control-token", func() time.Time { return time.UnixMilli(1767225600123) })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, controlplane.MetadataKey, "task8-control-token")
	reply, err := client.StopPromotion(ctx, &mallv1.StopPromotionReq{ActivityId: 71, ExpectedPromotionVersion: 1, Operator: "ops"})
	if err != nil || reply.GetPromotionState() != "active" {
		t.Fatalf("stop=%v %v", reply, err)
	}
	if admin.stop.Load() != 1 {
		t.Fatalf("stop calls=%d", admin.stop.Load())
	}
	// The instant handed to the store is the injected server clock, and the RPC
	// carries no client-controlled now/stop_at field at all.
	if admin.stopAt.Load() != 1767225600123 {
		t.Fatalf("stop instant=%d", admin.stopAt.Load())
	}
}

// TestTask8AdminMissingResourceIs409Not404Or500 pins the contract §9.3 code for a
// missing/undecidable admin resource: 409/MALL_30008, never 30001 and never 500.
func TestTask8AdminMissingResourceIs409Not404Or500(t *testing.T) {
	admin := &countingAdmin{missing: func() bool { return true }}
	client, _ := task8Server(t, admin, "task8-control-token")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, controlplane.MetadataKey, "task8-control-token")

	// Stop succeeded at the store but the fresh view is gone: explicit 409.
	_, err := client.StopPromotion(ctx, &mallv1.StopPromotionReq{ActivityId: 71, ExpectedPromotionVersion: 1, Operator: "ops"})
	assertAdminCarrier(t, err, mallerr.CodeFulfillmentInProgress)

	// Store-level ErrNotFound from a stop/requeue maps to the same visible state.
	admin2 := &countingAdmin{requeueErr: store.ErrNotFound}
	client2, _ := task8Server(t, admin2, "task8-control-token")
	_, err = client2.RequeueSeckillTask(ctx, &mallv1.RequeueSeckillTaskReq{Kind: "managed_create", TaskId: 5, ExpectedGeneration: 1, Operator: "ops", Reason: "r"})
	assertAdminCarrier(t, err, mallerr.CodeFulfillmentInProgress)

	// An unexpected SQL-shaped error must not become 500 with raw text.
	admin3 := &countingAdmin{requeueErr: errors.New("Error 1146 (42S02): Table 'market.seckill_outbox' doesn't exist")}
	client3, _ := task8Server(t, admin3, "task8-control-token")
	_, err = client3.RequeueSeckillTask(ctx, &mallv1.RequeueSeckillTaskReq{Kind: "managed_create", TaskId: 5, ExpectedGeneration: 1, Operator: "ops", Reason: "r"})
	code, retry, ok := mallerr.FromGRPC(err)
	if !ok || code != mallerr.CodeUpstreamUnavailable || !retry {
		t.Fatalf("unexpected error mapping code=%v retry=%v err=%v", code, retry, err)
	}
	if st, okStatus := status.FromError(err); okStatus && strings.Contains(st.Message(), "seckill_outbox") {
		t.Fatalf("raw SQL text leaked: %s", st.Message())
	}
}

func assertAdminCarrier(t *testing.T, err error, want mallerr.Code) {
	t.Helper()
	// The carrier's retryable flag follows the frozen contract table (§1); 30008 is
	// retryable=true there, so only the code is asserted here.
	code, _, ok := mallerr.FromGRPC(err)
	if !ok || code != want {
		t.Fatalf("code=%v want=%v err=%v", code, want, err)
	}
	if code == mallerr.CodeOrderNotFound {
		t.Fatalf("admin resource misused order-not-found code: %v", err)
	}
	if st, okStatus := status.FromError(err); okStatus && st.Code() == codes.Internal {
		t.Fatalf("admin resource surfaced as internal: %v", err)
	}
}

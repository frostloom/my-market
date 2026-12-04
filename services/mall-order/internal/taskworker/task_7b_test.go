package taskworker

// Task7b worker tests: the provider_refund envelope decodes to the exact task
// kind with its generation (0 legal), gets the longer 15s RPC budget only for
// this kind, and a wrong aggregate stays a non-ACKing RPC failure.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func refundDelivery(t *testing.T, taskID, generation uint64) mallmq.Delivery {
	t.Helper()
	payload := json.RawMessage(`{"task_id":` + itoa(taskID) + `,"generation":` + itoa(generation) + `}`)
	e := mallmq.Envelope{EventID: "order.provider_refund:" + itoa(taskID) + ":" + itoa(generation),
		EventType: "order.provider_refund", SchemaVersion: 1, AggregateID: "M202611300000000000001",
		AggregateVersion: 1, OccurredAtMs: time.Now().UnixMilli(), Payload: payload}
	raw, _ := json.Marshal(e)
	return mallmq.Delivery{Raw: raw, Event: e, MessageID: "broker-refund-id", Topic: WorkTopic, Receipt: struct{}{}}
}

func itoa(v uint64) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

func TestTask7bDecodeProviderRefundEnvelope(t *testing.T) {
	d := refundDelivery(t, 42, 0)
	req, err := decode(d)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if req.TaskKind != "provider_refund" || req.TaskId != 42 || req.Generation != 0 || req.AggregateId != "M202611300000000000001" {
		t.Fatalf("decoded=%+v", req)
	}
	// Generation 1 is equally legal.
	if req, err := decode(refundDelivery(t, 42, 1)); err != nil || req.Generation != 1 {
		t.Fatalf("generation 1 decode=%+v err=%v", req, err)
	}
	// An event id that does not match type:id:gen is not durable work.
	bad := refundDelivery(t, 42, 0)
	bad.Event.EventID = "order.provider_refund:42:9"
	bad.Raw, _ = json.Marshal(bad.Event)
	if _, err := decode(bad); err == nil {
		t.Fatal("mismatched refund event id accepted")
	}
	// The refund envelope only travels on the NORMAL work topic.
	badTopic := refundDelivery(t, 42, 0)
	badTopic.Topic = DeadlineTopic
	if _, err := decode(badTopic); err == nil {
		t.Fatal("refund envelope accepted from the deadline topic")
	}
	// An extra payload field is rejected (exact {task_id,generation}).
	extra := refundDelivery(t, 42, 0)
	extra.Event.Payload = []byte(`{"task_id":42,"generation":0,"task_type":"x"}`)
	extra.Raw, _ = json.Marshal(extra.Event)
	if _, err := decode(extra); err == nil {
		t.Fatal("refund payload with an extra field accepted")
	}
}

func TestTask7bProviderRefundRPCBudget(t *testing.T) {
	if got := rpcBudget("provider_refund"); got != RefundRPCBudget {
		t.Fatalf("provider_refund budget=%v want %v", got, RefundRPCBudget)
	}
	if RefundRPCBudget != 15*time.Second {
		t.Fatalf("RefundRPCBudget=%v want 15s", RefundRPCBudget)
	}
	for _, kind := range []string{"fulfillment", "deadline"} {
		if got := rpcBudget(kind); got != RPCBudget {
			t.Fatalf("%s budget=%v want %v", kind, got, RPCBudget)
		}
	}
}

// budgetOrder records the deadline of the context handed to ProcessOrderTask.
type budgetOrder struct {
	mallv1.OrderServiceClient
	kind    string
	hadDL   bool
	budget  time.Duration
	err     error
	isolate int
}

func (b *budgetOrder) IsolateOrderMessage(context.Context, *mallv1.IsolateOrderMessageReq, ...grpc.CallOption) (*mallv1.OrderTaskReply, error) {
	b.isolate++
	return &mallv1.OrderTaskReply{}, nil
}

func (b *budgetOrder) ProcessOrderTask(ctx context.Context, r *mallv1.ProcessOrderTaskReq, _ ...grpc.CallOption) (*mallv1.OrderTaskReply, error) {
	b.kind = r.TaskKind
	if dl, ok := ctx.Deadline(); ok {
		b.hadDL = true
		b.budget = time.Until(dl)
	}
	return &mallv1.OrderTaskReply{}, b.err
}

func TestTask7bHandleUsesKindBudget(t *testing.T) {
	var calls []string
	orders := &budgetOrder{}
	c := Consumer{Receiver: &fakeReceiver{calls: &calls}, Orders: orders, Token: "test-token"}
	if err := c.Handle(context.Background(), refundDelivery(t, 42, 0)); err != nil {
		t.Fatal(err)
	}
	if orders.kind != "provider_refund" || !orders.hadDL {
		t.Fatalf("kind=%q deadline=%v", orders.kind, orders.hadDL)
	}
	if orders.budget < 14*time.Second || orders.budget > RefundRPCBudget {
		t.Fatalf("provider_refund RPC budget=%v want ~15s", orders.budget)
	}
	// A wrong aggregate (typed envelope mismatch) is isolated before ACK, never
	// silently ACKed as success.
	calls = nil
	orders = &budgetOrder{err: typedFailure("mall.order.tasks", "TASK_ENVELOPE_MISMATCH")}
	c = Consumer{Receiver: &fakeReceiver{calls: &calls}, Orders: orders, Token: "test-token"}
	if err := c.Handle(context.Background(), refundDelivery(t, 42, 0)); err != nil {
		t.Fatalf("mismatch isolate: %v", err)
	}
	if orders.isolate != 1 || calls[len(calls)-1] != "ack" {
		t.Fatalf("mismatch isolate=%d calls=%v want isolate then ack", orders.isolate, calls)
	}
	// A manual/unsafe refund (TASK_UNSAFE) must NOT be isolated/ACKed; it is a
	// retryable operator condition.
	calls = nil
	orders = &budgetOrder{err: typedFailure("mall.order.tasks", "TASK_UNSAFE")}
	c = Consumer{Receiver: &fakeReceiver{calls: &calls}, Orders: orders, Token: "test-token"}
	if err := c.Handle(context.Background(), refundDelivery(t, 42, 0)); err == nil {
		t.Fatal("TASK_UNSAFE was ACKed")
	}
	for _, call := range calls {
		if call == "ack" {
			t.Fatal("TASK_UNSAFE ACKed the refund message")
		}
	}
	if orders.isolate != 0 {
		t.Fatal("TASK_UNSAFE isolated the message instead of leaving it retryable")
	}
	_ = errors.New
	_ = status.Code
	_ = codes.OK
}

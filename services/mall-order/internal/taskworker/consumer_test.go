package taskworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"reflect"
	"testing"
	"time"
)

type fakeReceiver struct {
	deliveries  []mallmq.Delivery
	err, ackErr error
	calls       *[]string
	max         int32
	invisible   time.Duration
}

func (r *fakeReceiver) Receive(_ context.Context, max int32, invisible time.Duration) ([]mallmq.Delivery, error) {
	r.max = max
	r.invisible = invisible
	return r.deliveries, r.err
}
func (r *fakeReceiver) Ack(context.Context, mallmq.Delivery) error {
	*r.calls = append(*r.calls, "ack")
	return r.ackErr
}
func (r *fakeReceiver) Close() error { return nil }

type fakeOrder struct {
	mallv1.OrderServiceClient
	calls                  *[]string
	processErr, isolateErr error
	nilProcess, nilIsolate bool
	isolated               []byte
	kind                   string
	token                  string
}

func (f *fakeOrder) ProcessOrderTask(ctx context.Context, r *mallv1.ProcessOrderTaskReq, _ ...grpc.CallOption) (*mallv1.OrderTaskReply, error) {
	*f.calls = append(*f.calls, "process")
	f.kind = r.TaskKind
	if r.AggregateId != "M202611300000000000001" {
		return nil, status.Error(codes.InvalidArgument, "missing aggregate anchor")
	}
	md, _ := metadata.FromOutgoingContext(ctx)
	values := md.Get(controlplane.MetadataKey)
	if len(values) == 1 {
		f.token = values[0]
	}
	if f.nilProcess {
		return nil, f.processErr
	}
	return &mallv1.OrderTaskReply{}, f.processErr
}
func (f *fakeOrder) IsolateOrderMessage(_ context.Context, r *mallv1.IsolateOrderMessageReq, _ ...grpc.CallOption) (*mallv1.OrderTaskReply, error) {
	*f.calls = append(*f.calls, "isolate")
	f.isolated = append([]byte(nil), r.Body...)
	if f.nilIsolate {
		return nil, f.isolateErr
	}
	return &mallv1.OrderTaskReply{}, f.isolateErr
}
func typedFailure(domain, reason string) error {
	s, _ := status.New(codes.FailedPrecondition, "not an authority by text").WithDetails(&errdetails.ErrorInfo{Domain: domain, Reason: reason})
	return s.Err()
}
func delivery(t *testing.T, eventType string) mallmq.Delivery {
	t.Helper()
	payload := json.RawMessage(`{"task_id":1,"generation":0}`)
	if eventType == "order.deadline" {
		payload = json.RawMessage(`{"task_id":1,"generation":0,"task_type":"ordinary_payment_timeout","version":1}`)
	}
	e := mallmq.Envelope{EventID: eventType + ":1:0", EventType: eventType, SchemaVersion: 1, AggregateID: "M202611300000000000001", AggregateVersion: 1, OccurredAtMs: time.Now().UnixMilli(), Payload: payload}
	raw, _ := json.Marshal(e)
	return mallmq.Delivery{Raw: raw, Event: e, MessageID: "broker-id", Topic: "mall_order_work_v1", Receipt: struct{}{}}
}
func TestConsumerACKOnlySuccessOrDurableIsolation(t *testing.T) {
	cases := []struct {
		name             string
		perr, ierr, aerr error
		nilP, nilI, bad  bool
		want             []string
		fail             bool
	}{
		{name: "success", want: []string{"process", "ack"}},
		{name: "nil process", nilP: true, want: []string{"process"}, fail: true},
		{name: "ordinary precondition", perr: status.Error(codes.FailedPrecondition, "TASK_POISON"), want: []string{"process"}, fail: true},
		{name: "wrong domain", perr: typedFailure("billing", "TASK_POISON"), want: []string{"process"}, fail: true},
		{name: "unsafe", perr: typedFailure("mall.order.tasks", "TASK_UNSAFE"), want: []string{"process"}, fail: true},
		{name: "poison", perr: typedFailure("mall.order.tasks", "TASK_POISON"), want: []string{"process", "isolate", "ack"}},
		{name: "poison SQL failure", perr: typedFailure("mall.order.tasks", "TASK_POISON"), ierr: errors.New("SQL unavailable"), want: []string{"process", "isolate"}, fail: true},
		// A valid-but-wrong durable aggregate anchor is its own authenticated
		// reason: the raw message must be durably isolated before ACK.
		{name: "envelope mismatch", perr: typedFailure("mall.order.tasks", "TASK_ENVELOPE_MISMATCH"), want: []string{"process", "isolate", "ack"}},
		{name: "envelope mismatch SQL failure", perr: typedFailure("mall.order.tasks", "TASK_ENVELOPE_MISMATCH"), ierr: errors.New("SQL unavailable"), want: []string{"process", "isolate"}, fail: true},
		{name: "mismatch wrong domain", perr: typedFailure("billing", "TASK_ENVELOPE_MISMATCH"), want: []string{"process"}, fail: true},
		{name: "mismatch untyped", perr: status.Error(codes.FailedPrecondition, "TASK_ENVELOPE_MISMATCH"), want: []string{"process"}, fail: true},
		{name: "nil isolation", bad: true, nilI: true, want: []string{"isolate"}, fail: true},
		{name: "bad raw", bad: true, want: []string{"isolate", "ack"}},
		{name: "ACK failed", aerr: errors.New("lost ACK"), want: []string{"process", "ack"}, fail: true},
		{name: "auth", perr: status.Error(codes.Unauthenticated, "token"), want: []string{"process"}, fail: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			d := delivery(t, "order.fulfillment")
			if tc.bad {
				d.Raw = []byte("invalid raw")
			}
			r := &fakeReceiver{calls: &calls, ackErr: tc.aerr}
			f := &fakeOrder{calls: &calls, processErr: tc.perr, isolateErr: tc.ierr, nilProcess: tc.nilP, nilIsolate: tc.nilI}
			c := Consumer{Receiver: r, Orders: f, Token: "test-token"}
			err := c.Handle(context.Background(), d)
			if (err != nil) != tc.fail {
				t.Fatalf("error=%v want fail=%v", err, tc.fail)
			}
			if !reflect.DeepEqual(calls, tc.want) {
				t.Fatalf("calls=%v want=%v", calls, tc.want)
			}
			if f.isolated != nil && string(f.isolated) != string(d.Raw) {
				t.Fatal("raw not preserved")
			}
			if f.kind != "" && f.token != "test-token" {
				t.Fatal("missing exact token")
			}
		})
	}
}
func TestConsumerOnAckOnlyAfterConfirmedAck(t *testing.T) {
	type ackEvent struct {
		stage, kind, eventID string
		id, generation       uint64
	}
	cases := []struct {
		name             string
		perr, ierr, aerr error
		bad              bool
		wantAck          bool
	}{
		{name: "success", wantAck: true},
		{name: "poison isolated then ack", perr: typedFailure("mall.order.tasks", "TASK_POISON"), wantAck: true},
		{name: "mismatch isolated then ack", perr: typedFailure("mall.order.tasks", "TASK_ENVELOPE_MISMATCH"), wantAck: true},
		{name: "bad raw isolated then ack", bad: true, wantAck: true},
		{name: "ACK failed no confirmation", aerr: errors.New("lost ACK"), wantAck: false},
		{name: "isolation SQL failure no ack", perr: typedFailure("mall.order.tasks", "TASK_ENVELOPE_MISMATCH"), ierr: errors.New("SQL unavailable"), wantAck: false},
		{name: "ordinary precondition no ack", perr: status.Error(codes.FailedPrecondition, "TASK_POISON"), wantAck: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			var acks []ackEvent
			d := delivery(t, "order.fulfillment")
			if tc.bad {
				d.Raw = []byte("invalid raw")
			}
			r := &fakeReceiver{calls: &calls, ackErr: tc.aerr}
			f := &fakeOrder{calls: &calls, processErr: tc.perr, isolateErr: tc.ierr}
			c := Consumer{Receiver: r, Orders: f, Token: "test-token", OnAck: func(stage, kind string, id, generation uint64, brokerMessageID, eventID string) {
				acks = append(acks, ackEvent{stage, kind, eventID, id, generation})
				// Broker message ID must be the transport id, never the receipt/raw.
				if brokerMessageID != "broker-id" {
					t.Fatalf("broker message id=%q", brokerMessageID)
				}
			}}
			err := c.Handle(context.Background(), d)
			if tc.wantAck {
				if err != nil {
					t.Fatalf("error=%v want ack", err)
				}
				if len(acks) != 1 || acks[0].stage != "ack_confirmed" {
					t.Fatalf("acks=%v want one ack_confirmed", acks)
				}
				// OnAck must fire strictly after the receiver ACK call.
				if calls[len(calls)-1] != "ack" {
					t.Fatalf("calls=%v ack not last", calls)
				}
				if !tc.bad && (acks[0].kind != "fulfillment" || acks[0].id != 1 || acks[0].eventID != "order.fulfillment:1:0") {
					t.Fatalf("ack identity=%+v", acks[0])
				}
			} else if len(acks) != 0 {
				t.Fatalf("acks=%v want none", acks)
			}
		})
	}
}
func TestConsumerStrictIdentityAndPastDueRoute(t *testing.T) {
	d := delivery(t, "order.deadline")
	var calls []string
	f := &fakeOrder{calls: &calls}
	c := Consumer{Receiver: &fakeReceiver{calls: &calls}, Orders: f, Token: "test-token"}
	if err := c.Handle(context.Background(), d); err != nil || f.kind != "deadline" {
		t.Fatalf("normal past due deadline err=%v kind=%s", err, f.kind)
	}
	for _, raw := range []string{
		`{"task_id":1}`, `{"task_id":1,"generation":null}`, `{"task_id":"1","generation":0}`, `{"task_id":1,"generation":0,"extra":1}`,
	} {
		calls = nil
		bad := delivery(t, "order.fulfillment")
		bad.Event.Payload = []byte(raw)
		bad.Raw, _ = json.Marshal(bad.Event)
		if err := c.Handle(context.Background(), bad); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(calls, []string{"isolate", "ack"}) {
			t.Fatalf("invalid payload accepted: %s calls=%v", raw, calls)
		}
	}
	calls = nil
	bad := delivery(t, "order.fulfillment")
	bad.Event.EventID = "order.fulfillment:2:0"
	bad.Raw, _ = json.Marshal(bad.Event)
	if err := c.Handle(context.Background(), bad); err != nil {
		t.Fatal(err)
	}
	if calls[0] != "isolate" {
		t.Fatal("mismatched event ID processed")
	}
}
func TestConsumerReceiveFailureAndWindow(t *testing.T) {
	var calls []string
	r := &fakeReceiver{calls: &calls, err: errors.New("receive failed")}
	c := Consumer{Receiver: r, Orders: &fakeOrder{calls: &calls}, Token: "test-token"}
	if err := c.Poll(context.Background()); err == nil {
		t.Fatal("Receive failure swallowed")
	}
	if len(calls) != 0 {
		t.Fatal("ACK on Receive failure")
	}
	if r.max != 1 || r.invisible != 30*time.Second {
		t.Fatalf("max=%d invisible=%s", r.max, r.invisible)
	}
}

// supplementalOldPoisonPredicate is the pre-fix classifier verbatim: it accepted
// ONLY TASK_POISON. It exists solely to replay the new mismatch cases against the
// historical predicate as an offline focused regression RED (no production use).
func supplementalOldPoisonPredicate(err error) bool {
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.FailedPrecondition {
		return false
	}
	for _, detail := range st.Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok && info.Domain == "mall.order.tasks" && info.Reason == "TASK_POISON" {
			return true
		}
	}
	return false
}

// TestConsumerSupplementalMismatchRED documents the supplemental regression:
// the OLD predicate (TASK_POISON only) rejects TASK_ENVELOPE_MISMATCH, so the
// historical consumer would have returned the error without isolating or ACKng.
// The real failing-first run is captured separately by temporarily swapping the
// predicate (see task-431-consumer-supplemental-red.jsonlog); this test pins the
// distinction against the current source.
func TestConsumerSupplementalMismatchRED(t *testing.T) {
	mismatch := typedFailure("mall.order.tasks", "TASK_ENVELOPE_MISMATCH")
	if supplementalOldPoisonPredicate(mismatch) {
		t.Fatal("old predicate unexpectedly accepted TASK_ENVELOPE_MISMATCH")
	}
	// Current source must isolate+ACK the same authenticated mismatch.
	var calls []string
	acks := 0
	c := Consumer{Receiver: &fakeReceiver{calls: &calls}, Orders: &fakeOrder{calls: &calls, processErr: mismatch}, Token: "test-token", OnAck: func(string, string, uint64, uint64, string, string) { acks++ }}
	if err := c.Handle(context.Background(), delivery(t, "order.fulfillment")); err != nil {
		t.Fatalf("current source rejected mismatch: %v", err)
	}
	if !reflect.DeepEqual(calls, []string{"process", "isolate", "ack"}) || acks != 1 {
		t.Fatalf("current source calls=%v acks=%d want isolate+ack", calls, acks)
	}
}

// managedDeadlineDelivery builds a deadline delivery with the exact four-field
// payload for the given policy/version.
func managedDeadlineDelivery(t *testing.T, taskType string, version uint64) mallmq.Delivery {
	t.Helper()
	payload := json.RawMessage(fmt.Sprintf(`{"task_id":7,"generation":2,"task_type":%q,"version":%d}`, taskType, version))
	e := mallmq.Envelope{EventID: "order.deadline:7:2", EventType: "order.deadline", SchemaVersion: 1, AggregateID: "M202611300000000000001", AggregateVersion: 1, OccurredAtMs: time.Now().UnixMilli(), Payload: payload}
	raw, _ := json.Marshal(e)
	return mallmq.Delivery{Raw: raw, Event: e, MessageID: "broker-id", Topic: "mall_order_work_v1", Receipt: struct{}{}}
}

// TestConsumerManagedDeadlinePolicy documents the Task6b2a worker contract: the
// two known managed deadline policies are admitted to the token RPC and ACKed
// only after the business commit; unknown types/zero versions stay isolated.
func TestConsumerManagedDeadlinePolicy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		taskType string
		version  uint64
		want     []string
	}{
		{name: "quote-deadline", taskType: "promotion_quote_deadline", version: 1, want: []string{"process", "ack"}},
		{name: "payment-timeout-v2", taskType: "promotion_payment_timeout", version: 2, want: []string{"process", "ack"}},
		{name: "ordinary-v1", taskType: "ordinary_payment_timeout", version: 1, want: []string{"process", "ack"}},
		{name: "unknown-type", taskType: "promotion_refund_deadline", version: 1, want: []string{"isolate", "ack"}},
		{name: "zero-version", taskType: "promotion_quote_deadline", version: 0, want: []string{"isolate", "ack"}},
		{name: "ordinary-v2", taskType: "ordinary_payment_timeout", version: 2, want: []string{"isolate", "ack"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			f := &fakeOrder{calls: &calls}
			c := Consumer{Receiver: &fakeReceiver{calls: &calls}, Orders: f, Token: "test-token"}
			if err := c.Handle(context.Background(), managedDeadlineDelivery(t, tc.taskType, tc.version)); err != nil {
				t.Fatalf("handle: %v", err)
			}
			if !reflect.DeepEqual(calls, tc.want) {
				t.Fatalf("calls=%v want=%v", calls, tc.want)
			}
			if len(calls) > 0 && calls[0] == "process" && f.kind != "deadline" {
				t.Fatalf("managed deadline routed as %q", f.kind)
			}
		})
	}
}

// TestConsumerManagedDeadlineACKOnlyAfterCommit proves the ACK is withheld when
// the managed business RPC fails and when the broker ACK itself fails.
func TestConsumerManagedDeadlineACKOnlyAfterCommit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		perr    error
		aerr    error
		wantAck bool
	}{
		{name: "business-commit", wantAck: true},
		{name: "business-error", perr: status.Error(codes.Unavailable, "not committed"), wantAck: false},
		{name: "ack-error", aerr: errors.New("lost ACK"), wantAck: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			acks := 0
			f := &fakeOrder{calls: &calls, processErr: tc.perr}
			c := Consumer{Receiver: &fakeReceiver{calls: &calls, ackErr: tc.aerr}, Orders: f, Token: "test-token",
				OnAck: func(string, string, uint64, uint64, string, string) { acks++ }}
			err := c.Handle(context.Background(), managedDeadlineDelivery(t, "promotion_payment_timeout", 2))
			if tc.wantAck {
				if err != nil || acks != 1 {
					t.Fatalf("err=%v acks=%d want one confirmed ACK", err, acks)
				}
			} else if acks != 0 {
				t.Fatalf("acks=%d want none", acks)
			}
		})
	}
}

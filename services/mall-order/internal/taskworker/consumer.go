package taskworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const WorkTopic = "mall_order_work_v1"
const DeadlineTopic = "mall_order_deadlines_v1"
const EventsTopic = "mall_order_events_v1"
const Group = "mall_order_worker_v1"
const RPCBudget = 5 * time.Second

// RefundRPCBudget is the longer budget for one provider_refund RPC: claim, effect
// and finish each cap at 5s server-side, so the client must allow all three
// within the 30s invisibility window. Every other kind keeps RPCBudget.
const RefundRPCBudget = 15 * time.Second
const RecoverInterval = 30 * time.Second

// rpcBudget selects the bounded RPC budget by task kind.
func rpcBudget(kind string) time.Duration {
	if kind == "provider_refund" {
		return RefundRPCBudget
	}
	return RPCBudget
}

type Consumer struct {
	Receiver  mallmq.Receiver
	Orders    mallv1.OrderServiceClient
	Token     string
	OnOutcome func(kind string, id, generation uint64, outcome string)
	OnPoll    func(error)
	// OnAck is called only after Receiver.Ack returned nil (broker confirmed).
	// It carries non-secret identity for observability: stage, business ID,
	// broker message ID and business event ID. Never receipt/token/raw.
	OnAck func(stage, kind string, id, generation uint64, brokerMessageID, eventID string)
}

func ascii(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for _, b := range []byte(s) {
		if b < 33 || b > 126 {
			return false
		}
	}
	return true
}
func object(raw []byte, keys []string, out any) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || len(fields) != len(keys) {
		return errors.New("invalid field set")
	}
	for _, k := range keys {
		v, ok := fields[k]
		if !ok || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return errors.New("missing required field")
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("trailing JSON")
	}
	return nil
}
func decode(d mallmq.Delivery) (*mallv1.ProcessOrderTaskReq, error) {
	var e mallmq.Envelope
	if len(d.Raw) == 0 || len(d.Raw) > 4*1024*1024 {
		return nil, errors.New("invalid envelope size")
	}
	if err := object(d.Raw, []string{"event_id", "event_type", "schema_version", "aggregate_id", "aggregate_version", "occurred_at_ms", "payload"}, &e); err != nil {
		return nil, err
	}
	if err := e.Validate(); err != nil {
		return nil, err
	}
	if !ascii(e.EventID, 128) || !ascii(e.AggregateID, 128) || e.SchemaVersion != 1 || e.AggregateVersion != 1 {
		return nil, errors.New("invalid envelope identity/version")
	}
	var p struct {
		TaskID     uint64 `json:"task_id"`
		Generation uint64 `json:"generation"`
		TaskType   string `json:"task_type"`
		Version    uint64 `json:"version"`
	}
	kind := ""
	keys := []string{"task_id", "generation"}
	switch e.EventType {
	case "order.fulfillment":
		if d.Topic != WorkTopic {
			return nil, errors.New("wrong fulfillment source")
		}
		kind = "fulfillment"
	case "order.deadline":
		if d.Topic != DeadlineTopic && d.Topic != WorkTopic {
			return nil, errors.New("wrong deadline source")
		}
		kind = "deadline"
		keys = append(keys, "task_type", "version")
	case "order.provider_refund":
		// The refund wake is NORMAL work only, schema1/aggregate1 with the exact
		// two-field payload; generation 0 is legal.
		if d.Topic != WorkTopic {
			return nil, errors.New("wrong provider refund source")
		}
		kind = "provider_refund"
	default:
		return nil, errors.New("unsupported event type")
	}
	if err := object(e.Payload, keys, &p); err != nil {
		return nil, err
	}
	// Accept the ordinary policy and the two known managed deadline policies. The
	// worker never guesses: the RPC re-reads the SQL row as the version/due
	// authority. Unknown types or a zero version stay isolated as invalid.
	if p.TaskID == 0 || (kind == "deadline" && !knownDeadlinePolicy(p.TaskType, p.Version)) ||
		(kind == "provider_refund" && p.TaskType != "") ||
		e.EventID != fmt.Sprintf("%s:%d:%d", e.EventType, p.TaskID, p.Generation) {
		return nil, errors.New("mismatched task identity/policy")
	}
	return &mallv1.ProcessOrderTaskReq{TaskKind: kind, TaskId: p.TaskID, Generation: p.Generation, AggregateId: e.AggregateID}, nil
}

// knownDeadlinePolicy pins the accepted deadline policies: the ordinary v1 task
// and the two managed (policy2) quote/payment deadlines with a positive version.
// A managed policy the worker admits is still validated against the SQL row.
func knownDeadlinePolicy(taskType string, version uint64) bool {
	if taskType == "ordinary_payment_timeout" && version == 1 {
		return true
	}
	return (taskType == "promotion_quote_deadline" || taskType == "promotion_payment_timeout") && version > 0
}

// isolateReason reports whether err is an authenticated, exact durable reason
// that authorizes raw-message isolation before ACK. Only the server-owned
// mall.order.tasks domain counts; error text/code alone is never authority.
func isolateReason(err error) (string, bool) {
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.FailedPrecondition {
		return "", false
	}
	for _, detail := range st.Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok && info.Domain == "mall.order.tasks" && (info.Reason == "TASK_POISON" || info.Reason == "TASK_ENVELOPE_MISMATCH") {
			return info.Reason, true
		}
	}
	return "", false
}
func (c *Consumer) rpcContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return c.rpcContextKind(ctx, "")
}

// rpcContextKind builds the bounded RPC context for one kind. A provider_refund
// RPC gets the 15s budget; everything else keeps 5s. A shorter caller deadline is
// honored because context.WithTimeout never extends the parent.
func (c *Consumer) rpcContextKind(ctx context.Context, kind string) (context.Context, context.CancelFunc) {
	// Replace, do not append, so inherited metadata cannot create two tokens.
	md, _ := metadata.FromOutgoingContext(ctx)
	md = md.Copy()
	md.Set(controlplane.MetadataKey, c.Token)
	return context.WithTimeout(metadata.NewOutgoingContext(ctx, md), rpcBudget(kind))
}
func (c *Consumer) Handle(ctx context.Context, d mallmq.Delivery) error {
	if c.Receiver == nil || c.Orders == nil || strings.TrimSpace(c.Token) == "" {
		return errors.New("worker dependencies/token required")
	}
	// Missing transport identity is not durable poison evidence. Never invent it.
	if !ascii(d.MessageID, 128) || (d.Topic != WorkTopic && d.Topic != DeadlineTopic) || d.Receipt == nil {
		return errors.New("missing/unsupported broker identity")
	}
	req, decodeErr := decode(d)
	isolate := decodeErr != nil
	isolateCause := ""
	kind, id, generation, eventID := "", uint64(0), uint64(0), ""
	if !isolate {
		kind, id, generation, eventID = req.TaskKind, req.TaskId, req.Generation, d.Event.EventID
		call, cancel := c.rpcContextKind(ctx, req.TaskKind)
		reply, err := c.Orders.ProcessOrderTask(call, req)
		cancel()
		if c.OnOutcome != nil {
			outcome := "success_or_old_skip"
			if err != nil {
				outcome = status.Code(err).String()
			}
			c.OnOutcome(req.TaskKind, req.TaskId, req.Generation, outcome)
		}
		if err != nil {
			reason, ok := isolateReason(err)
			if !ok {
				return err
			}
			isolate = true
			isolateCause = "durable order task " + reason
		} else if reply == nil {
			return errors.New("order returned empty transport reply")
		}
	}
	if isolate {
		cause := "invalid local order envelope"
		if decodeErr == nil {
			cause = isolateCause
		}
		call, cancel := c.rpcContext(ctx)
		reply, err := c.Orders.IsolateOrderMessage(call, &mallv1.IsolateOrderMessageReq{Source: d.Topic, MessageId: d.MessageID, Body: d.Raw, Error: cause})
		cancel()
		if err != nil {
			return err
		}
		if reply == nil {
			return errors.New("isolation returned empty transport reply")
		}
	}
	// No SQL in this process. Success is RPC business commit/explicit old skip,
	// or isolation commit, followed by validated broker ACK (not paid completion).
	ack, cancel := context.WithTimeout(ctx, RPCBudget)
	defer cancel()
	if err := c.Receiver.Ack(ack, d); err != nil {
		return err // no ACK confirmation on error
	}
	if c.OnAck != nil {
		c.OnAck("ack_confirmed", kind, id, generation, d.MessageID, eventID)
	}
	return nil
}
func (c *Consumer) Poll(ctx context.Context) error {
	deliveries, err := c.Receiver.Receive(ctx, 1, 30*time.Second)
	if c.OnPoll != nil {
		c.OnPoll(err)
	}
	var failures []error
	for _, d := range deliveries {
		if e := c.Handle(ctx, d); e != nil {
			failures = append(failures, e)
		}
	}
	return errors.Join(append(failures, err)...)
}
func (c *Consumer) Recover(ctx context.Context) error {
	call, cancel := c.rpcContext(ctx)
	defer cancel()
	reply, err := c.Orders.RunDueOrderTasks(call, &mallv1.RunDueOrderTasksReq{Limit: 100})
	if err != nil {
		return err
	}
	if reply == nil {
		return errors.New("recovery returned empty transport reply")
	}
	return nil
}
func (c *Consumer) Run(ctx context.Context, onFailure func()) {
	ticker := time.NewTicker(RecoverInterval)
	defer ticker.Stop()
	// One serial loop: no Receive batch holds receipts while recovery is running.
	for ctx.Err() == nil {
		select {
		case <-ticker.C:
			if c.Recover(ctx) != nil && onFailure != nil {
				onFailure()
			}
		default:
		}
		if err := c.Poll(ctx); err != nil && ctx.Err() == nil {
			if onFailure != nil {
				onFailure()
			}
			timer := time.NewTimer(time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
			case <-timer.C:
			}
		}
	}
}

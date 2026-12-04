package mallmq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	rmq "github.com/apache/rocketmq-clients/golang/v5"
	"github.com/apache/rocketmq-clients/golang/v5/credentials"
	v2 "github.com/apache/rocketmq-clients/golang/v5/protocol/v2"
	"strings"
	"sync"
	"time"
)

type Publisher interface {
	Publish(context.Context, string, Envelope, time.Time) error
	Close() error
}

// Receipt is intentionally opaque. Preserve it for Ack; do not use it as a business key.
// Invalid envelopes carry ValidationError with Raw+Receipt for caller durable
// isolation before Ack. Batch errors are transport/protocol failures only.
type Delivery struct {
	// Read-only broker coordinates, independent of untrusted envelope identity.
	MessageID       string
	Topic           string
	Event           Envelope
	Raw             []byte
	Receipt         any
	ValidationError error
}
type Receiver interface {
	Receive(context.Context, int32, time.Duration) ([]Delivery, error)
	Ack(context.Context, Delivery) error
	Close() error
}

// Only our pre-invocation rejection proves Send was never invoked. SDK errors,
// timeouts and invalid/empty send receipts always mean an uncertain outcome.
type notSentError struct{ err error }

func (e *notSentError) Error() string { return "mallmq: definitely not sent: " + e.err.Error() }
func (e *notSentError) Unwrap() error { return e.err }

type uncertainSendError struct{ err error }

func (e *uncertainSendError) Error() string {
	return "mallmq: send outcome uncertain: " + e.err.Error()
}
func (e *uncertainSendError) Unwrap() error { return e.err }
func DefinitelyNotSent(err error) bool {
	var attempted *uncertainSendError
	if errors.As(err, &attempted) {
		return false
	}
	var e *notSentError
	return errors.As(err, &e)
}
func notSent(err error) error { return &notSentError{err: err} }

type sender interface {
	Send(context.Context, *rmq.Message) ([]*rmq.SendReceipt, error)
}
type publisher struct {
	cfg      Config
	send     sender
	now      func() time.Time
	close    func() error
	once     sync.Once
	closeErr error
}

func (p *publisher) Publish(ctx context.Context, topic string, e Envelope, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return notSent(err)
	}
	if err := e.Validate(); err != nil {
		return notSent(err)
	}
	kind, ok := p.cfg.Topics[topic]
	if !ok {
		return notSent(errors.New("topic not configured"))
	}
	now := p.now()
	if kind == Normal && !at.IsZero() {
		return notSent(errors.New("NORMAL topic cannot carry delay"))
	}
	if kind == Delay && (at.IsZero() || !at.After(now) || at.Sub(now) > p.cfg.MaxDelay) {
		return notSent(errors.New("DELAY must be in future within configured 24h window"))
	}
	body, err := json.Marshal(e)
	if err != nil {
		return notSent(err)
	}
	msg := &rmq.Message{Topic: topic, Body: body}
	msg.SetKeys(e.EventID)
	if kind == Delay {
		msg.SetDelayTimestamp(at)
	}
	callCtx, cancel := context.WithTimeout(ctx, p.cfg.RequestTimeout)
	defer cancel()
	receipts, err := p.send.Send(callCtx, msg)
	if err != nil {
		return &uncertainSendError{err: err}
	}
	if len(receipts) != 1 || receipts[0] == nil || strings.TrimSpace(receipts[0].MessageID) == "" {
		return errors.New("mallmq: send outcome uncertain: invalid broker receipt")
	}
	return nil // broker accepted only, never a business-completion claim
}
func (p *publisher) Close() error {
	p.once.Do(func() {
		if p.close != nil {
			p.closeErr = p.close()
		}
	})
	return p.closeErr
}
func sdkConfig(c Config) *rmq.Config {
	return &rmq.Config{Endpoint: c.Endpoint, ConsumerGroup: c.ConsumerGroup, Credentials: &credentials.SessionCredentials{AccessKey: c.AccessKey, AccessSecret: c.SecretKey}}
}
func clientFactory(c Config) rmq.NewClientFunc {
	return func(cfg *rmq.Config, opts ...rmq.ClientOption) (rmq.Client, error) {
		// Request timeout remains a per-client setting; transport is installed
		// once on NewRpcClient because SDK manager drops client ConnOptions.
		opts = append(opts, rmq.WithQueryRouteTimeout(c.RequestTimeout))
		return rmq.NewClient(cfg, opts...)
	}
}
func NewPublisher(c Config) (Publisher, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	c = c.snapshot()
	topics := make([]string, 0, len(c.Topics))
	var kind TopicType
	for topic, k := range c.Topics {
		if kind != "" && k != kind {
			return nil, errors.New("mallmq: use separate NORMAL and DELAY publisher instances")
		}
		kind = k
		topics = append(topics, topic)
	}
	if err := initTransport(c); err != nil {
		return nil, err
	}
	sdk, err := rmq.NewProducer(sdkConfig(c), rmq.WithTopics(topics...), rmq.WithMaxAttempts(1), rmq.WithClientFunc(clientFactory(c)))
	if err != nil {
		return nil, err
	}
	if err := sdk.Start(); err != nil {
		_ = sdk.GracefulStop()
		return nil, err
	}
	return &publisher{cfg: c, send: sdk, now: time.Now, close: sdk.GracefulStop}, nil
}

type consumer interface {
	Receive(context.Context, int32, time.Duration) ([]*rmq.MessageView, error)
	Ack(context.Context, *rmq.MessageView) error
}
type receiver struct {
	cfg      Config
	consume  consumer
	close    func() error
	once     sync.Once
	closeErr error
}
type opaqueReceipt struct {
	owner *receiver
	view  *rmq.MessageView
}

func NewReceiver(c Config) (Receiver, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if c.ConsumerGroup == "" {
		return nil, errors.New("mallmq: explicit consumer group required")
	}
	c = c.snapshot()
	subscriptions := make(map[string]*rmq.FilterExpression, len(c.Topics))
	for t := range c.Topics {
		subscriptions[t] = rmq.SUB_ALL
	}
	if err := initTransport(c); err != nil {
		return nil, err
	}
	sdk, err := rmq.NewSimpleConsumer(sdkConfig(c), rmq.WithSimpleSubscriptionExpressions(subscriptions), rmq.WithSimpleAwaitDuration(c.AwaitDuration), rmq.WithClientFuncForSimpleConsumer(clientFactory(c)))
	if err != nil {
		return nil, err
	}
	if err := sdk.Start(); err != nil {
		_ = sdk.GracefulStop()
		return nil, err
	}
	return &receiver{cfg: c, consume: sdk, close: sdk.GracefulStop}, nil
}
func (r *receiver) Receive(ctx context.Context, max int32, invisible time.Duration) ([]Delivery, error) {
	if max < 1 || max > 32 || invisible < 10*time.Second || invisible > 12*time.Hour {
		return nil, errors.New("mallmq: require 1..32 messages and 10s..12h invisibility")
	}
	// Match the SDK long-poll budget, while retaining an earlier caller deadline.
	callCtx, cancel := context.WithTimeout(ctx, r.cfg.AwaitDuration+r.cfg.RequestTimeout)
	defer cancel()
	views, err := r.consume.Receive(callCtx, max, invisible)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// The server can observe the stream cancellation before the caller's local
		// timer flips ctx.Err(), surfacing as CANCEL/RST_STREAM. Once the caller's
		// deadline has elapsed, that is the caller's deadline, not a transport fault
		// — report it as such instead of leaking a raw gRPC error. Checked against
		// wall clock so the mapping does not depend on which side noticed first.
		if dl, ok := ctx.Deadline(); ok && !time.Now().Before(dl) {
			return nil, context.DeadlineExceeded
		}
		if callCtx.Err() != nil {
			// The long-poll window expired while the caller is still live: this is a
			// normal empty poll, not an error (otherwise every empty cycle logs and
			// backs off).
			return nil, nil
		}
		var status *rmq.ErrRpcStatus
		if errors.As(err, &status) && status.GetCode() == int32(v2.Code_MESSAGE_NOT_FOUND) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]Delivery, 0, len(views))
	var protocolErr error
	for _, v := range views {
		if v == nil {
			protocolErr = errors.Join(protocolErr, errors.New("mallmq: nil delivery"))
			continue
		}
		raw := append([]byte(nil), v.GetBody()...)
		d := Delivery{Raw: raw, Receipt: &opaqueReceipt{owner: r, view: v}, MessageID: v.GetMessageId(), Topic: v.GetTopic()}
		decodeErr := json.Unmarshal(raw, &d.Event)
		if decodeErr == nil {
			decodeErr = d.Event.Validate()
		}
		if decodeErr != nil {
			d.ValidationError = fmt.Errorf("mallmq: invalid envelope (durably isolate Raw before ACK): %w", decodeErr)
		}
		out = append(out, d)
	}
	return out, protocolErr
}

// Ack never commits business data. Call only after a business transaction or
// durable poison-message isolation has committed. Failure requires idempotent redelivery.
func (r *receiver) Ack(ctx context.Context, d Delivery) error {
	receipt, ok := d.Receipt.(*opaqueReceipt)
	if !ok || receipt == nil || receipt.owner != r || receipt.view == nil {
		return errors.New("mallmq: invalid or foreign opaque receipt")
	}
	v := receipt.view
	if v.GetMessageId() == "" || v.GetReceiptHandle() == "" {
		return errors.New("mallmq: empty receipt identity")
	}
	proof := &ackProof{id: v.GetMessageId(), handle: v.GetReceiptHandle()}
	callCtx, cancel := context.WithTimeout(context.WithValue(ctx, ackProofKey{}, proof), r.cfg.RequestTimeout)
	defer cancel()
	if err := r.consume.Ack(callCtx, v); err != nil {
		return fmt.Errorf("mallmq: ACK not confirmed: %w", err)
	}
	if !proof.validated.Load() {
		return errors.New("mallmq: ACK RPC returned without validated protocol confirmation")
	}
	return nil
}
func (r *receiver) Close() error {
	r.once.Do(func() {
		if r.close != nil {
			r.closeErr = r.close()
		}
	})
	return r.closeErr
}

package mallmq

import (
	"context"
	"errors"
	rmq "github.com/apache/rocketmq-clients/golang/v5"
	"testing"
	"time"
)

type fakeSend struct {
	calls    int
	err      error
	receipts []*rmq.SendReceipt
	msg      *rmq.Message
}

func (f *fakeSend) Send(_ context.Context, msg *rmq.Message) ([]*rmq.SendReceipt, error) {
	f.calls++
	f.msg = msg
	return f.receipts, f.err
}
func TestSendFailureIsUncertainAfterAttempt(t *testing.T) {
	for _, err := range []error{errors.New("disconnected"), context.DeadlineExceeded, context.Canceled, notSent(errors.New("nested prevalidation marker"))} {
		f := &fakeSend{err: err}
		p := &publisher{cfg: validConfig(), send: f, now: time.Now}
		got := p.Publish(context.Background(), "mall_verify_normal", validEvent(), time.Time{})
		if got == nil || DefinitelyNotSent(got) {
			t.Fatal("attempted send must be uncertain", got)
		}
		if f.calls != 1 {
			t.Fatal(f.calls)
		}
	}
	if DefinitelyNotSent(errors.New("ordinary")) {
		t.Fatal("ordinary errors are not proof of no send")
	}
}
func TestPublisherRejectsInvalidBeforeSend(t *testing.T) {
	f := &fakeSend{}
	p := &publisher{cfg: validConfig(), send: f, now: time.Now}
	for _, topic := range []string{"unconfigured", "mall_verify_delay"} {
		err := p.Publish(context.Background(), topic, validEvent(), time.Time{})
		if err == nil || !DefinitelyNotSent(err) || f.calls != 0 {
			t.Fatalf("zero-invocation validation: %v calls=%d", err, f.calls)
		}
	}
}
func TestPublisherRejectsEmptyBrokerReceipts(t *testing.T) {
	for _, rs := range [][]*rmq.SendReceipt{nil, {nil}, {{MessageID: ""}}} {
		f := &fakeSend{receipts: rs}
		p := &publisher{cfg: validConfig(), send: f, now: time.Now}
		err := p.Publish(context.Background(), "mall_verify_normal", validEvent(), time.Time{})
		if err == nil || DefinitelyNotSent(err) {
			t.Fatalf("invalid broker receipt must be uncertain: %v", err)
		}
	}
}
func TestPublisherSeparatesDelayAndNormal(t *testing.T) {
	now := time.Unix(1700000000, 0)
	f := &fakeSend{receipts: []*rmq.SendReceipt{{MessageID: "broker-1"}}}
	p := &publisher{cfg: validConfig(), send: f, now: func() time.Time { return now }}
	for _, at := range []time.Time{now.Add(-time.Second), now, now.Add(25 * time.Hour)} {
		if err := p.Publish(context.Background(), "mall_verify_delay", validEvent(), at); err == nil || !DefinitelyNotSent(err) {
			t.Fatalf("invalid delay accepted: %v", at)
		}
	}
	if f.calls != 0 {
		t.Fatal("invalid windows sent")
	}
	at := now.Add(2 * time.Second)
	if err := p.Publish(context.Background(), "mall_verify_delay", validEvent(), at); err != nil {
		t.Fatal(err)
	}
	if ts := f.msg.GetDeliveryTimestamp(); ts == nil || !ts.Equal(at) {
		t.Fatal("delay not set")
	}
	if err := p.Publish(context.Background(), "mall_verify_normal", validEvent(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	if f.msg.GetDeliveryTimestamp() != nil {
		t.Fatal("normal message delayed")
	}
	if err := p.Publish(context.Background(), "mall_verify_normal", validEvent(), at); err == nil {
		t.Fatal("normal topic accepted delay")
	}
}

// fakeConsumer models an SDK whose long-poll expires while the CALLER context is
// still live (the empty-long-poll case), or a caller-cancelled call.
type fakeConsumer struct {
	expireCallCtx bool
	cancelCaller  context.CancelFunc
	err           error
}

func (f *fakeConsumer) Receive(ctx context.Context, _ int32, _ time.Duration) ([]*rmq.MessageView, error) {
	if f.cancelCaller != nil {
		f.cancelCaller()
		return nil, ctx.Err()
	}
	if f.expireCallCtx {
		<-ctx.Done() // wait for the internal callCtx to expire, caller still live
		return nil, ctx.Err()
	}
	return nil, f.err
}
func (f *fakeConsumer) Ack(context.Context, *rmq.MessageView) error { return nil }

// TestReceiverEmptyLongPollReturnsNil proves an expired long-poll with a live
// caller is a normal empty poll (nil,nil), not an error, while caller cancellation
// still surfaces ctx.Err() and other SDK errors pass through.
func TestReceiverEmptyLongPollReturnsNil(t *testing.T) {
	r := &receiver{cfg: validConfig(), consume: &fakeConsumer{expireCallCtx: true}}
	start := time.Now()
	ds, err := r.Receive(context.Background(), 16, 30*time.Second)
	if err != nil || ds != nil {
		t.Fatalf("empty long-poll = (%v,%v), want (nil,nil)", ds, err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("empty long-poll did not return promptly")
	}

	// Caller cancellation still returns ctx.Err().
	ctx, cancel := context.WithCancel(context.Background())
	r2 := &receiver{cfg: validConfig(), consume: &fakeConsumer{cancelCaller: cancel}}
	if _, err := r2.Receive(ctx, 16, 30*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("caller cancel err=%v", err)
	}

	// Any other SDK error is preserved.
	r3 := &receiver{cfg: validConfig(), consume: &fakeConsumer{err: errors.New("sdk boom")}}
	if _, err := r3.Receive(context.Background(), 16, 30*time.Second); err == nil || err.Error() != "sdk boom" {
		t.Fatalf("sdk error not preserved: %v", err)
	}
}

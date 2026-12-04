package consumer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
)

// task9b1Fix2AckReceiver is a fake broker receiver whose Ack records the exact
// context it received, so a test can distinguish a fresh 5s ACK child from the
// shared processing child and can observe parent cancellation.
type task9b1Fix2AckReceiver struct {
	acks        int
	ackErr      error
	ackCtxErr   error
	ackDeadline time.Duration
	ackHadDL    bool
}

func (r *task9b1Fix2AckReceiver) Receive(context.Context, int32, time.Duration) ([]mallmq.Delivery, error) {
	return nil, errors.New("unused")
}
func (r *task9b1Fix2AckReceiver) Ack(ctx context.Context, _ mallmq.Delivery) error {
	r.acks++
	r.ackCtxErr = ctx.Err()
	if deadline, ok := ctx.Deadline(); ok {
		r.ackHadDL = true
		r.ackDeadline = time.Until(deadline)
	}
	return r.ackErr
}
func (r *task9b1Fix2AckReceiver) Close() error { return nil }

// TestTask9b1Fix2ProcessAndAckDeadlineFreshBudget proves the shared helper gives
// a deadline event a 15s process child then a fresh, non-cancelled ~5s ACK child
// derived from the original parent.
func TestTask9b1Fix2ProcessAndAckDeadlineFreshBudget(t *testing.T) {
	h := &Handler{}
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	rx := &task9b1Fix2AckReceiver{}
	handleErr, ackErr := h.processAndAck(parent, true,
		func(context.Context) error { return nil },
		func(ctx context.Context) error { return rx.Ack(ctx, mallmq.Delivery{}) },
		context.WithTimeout)
	if handleErr != nil || ackErr != nil {
		t.Fatalf("handle=%v ack=%v", handleErr, ackErr)
	}
	if rx.acks != 1 || rx.ackCtxErr != nil {
		t.Fatalf("acks=%d ctxErr=%v", rx.acks, rx.ackCtxErr)
	}
	if !rx.ackHadDL || rx.ackDeadline <= 0 || rx.ackDeadline > 5*time.Second || rx.ackDeadline < 4*time.Second {
		t.Fatalf("deadline ACK budget=%v want ~5s", rx.ackDeadline)
	}
}

// TestTask9b1Fix2ProcessAndAckOrdinarySharedBudget proves an ordinary (non
// deadline) event keeps the original semantics: one shared 6s child covers both
// processing and ACK (the ACK does NOT get a separate fresh 5s child).
func TestTask9b1Fix2ProcessAndAckOrdinarySharedBudget(t *testing.T) {
	h := &Handler{}
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	rx := &task9b1Fix2AckReceiver{}
	var processDeadline time.Duration
	handleErr, ackErr := h.processAndAck(parent, false,
		func(ctx context.Context) error {
			if d, ok := ctx.Deadline(); ok {
				processDeadline = time.Until(d)
			}
			return nil
		},
		func(ctx context.Context) error { return rx.Ack(ctx, mallmq.Delivery{}) },
		context.WithTimeout)
	if handleErr != nil || ackErr != nil {
		t.Fatalf("handle=%v ack=%v", handleErr, ackErr)
	}
	if !rx.ackHadDL || rx.ackDeadline <= 0 || rx.ackDeadline > 6*time.Second || rx.ackDeadline < 5*time.Second {
		t.Fatalf("ordinary ACK budget=%v want ~6s shared child", rx.ackDeadline)
	}
	// The ACK must share the same 6s window as processing, not a fresh 5s one:
	// its remaining budget tracks the shared child, so it is close to the
	// processing budget captured before the handler.
	if processDeadline-rx.ackDeadline > time.Second {
		t.Fatalf("ACK got a separate budget: process=%v ack=%v", processDeadline, rx.ackDeadline)
	}
}

// TestTask9b1Fix2ProcessAndAckSimulatedExhaustion proves a committed deadline
// handler can let its own shortened process child expire, return nil, and still
// ACK on a fresh live ~5s child from the still-live parent. The injected timeout
// factory collapses the 15s process budget to 1ms so no real sleep is needed.
// The first invocation retains the failed-handler/ACK0 case (explicitly allowed).
// This is an explicit mock protocol test (local committed flag), not broker/
// business SQL proof.
func TestTask9b1Fix2ProcessAndAckSimulatedExhaustion(t *testing.T) {
	h := &Handler{}
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	rx := &task9b1Fix2AckReceiver{}
	timeout := func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
		if d == 15*time.Second {
			return context.WithTimeout(ctx, time.Millisecond) // shortened process budget
		}
		return context.WithTimeout(ctx, d)
	}
	// First invocation: handler fails (process child expiry surfaced as error);
	// a failed handler must NOT ACK.
	handleErr, ackErr := h.processAndAck(parent, true,
		func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		},
		func(ctx context.Context) error { return rx.Ack(ctx, mallmq.Delivery{}) },
		timeout)
	if handleErr == nil {
		t.Fatal("exhausted handler reported success")
	}
	if ackErr != nil || rx.acks != 0 {
		t.Fatalf("failed handler ACKed: acks=%d ackErr=%v", rx.acks, ackErr)
	}
	// Second invocation (same helper): the handler commits, then waits for ITS OWN
	// shortened process child to expire, and returns nil. The ACK must see the old
	// child expired and run on a fresh live ~5s child from the still-live parent.
	var committed bool
	var processCtx context.Context
	handleErr, ackErr = h.processAndAck(parent, true,
		func(ctx context.Context) error {
			processCtx = ctx
			committed = true
			<-ctx.Done()
			if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return ctx.Err()
			}
			return nil
		},
		func(ctx context.Context) error {
			if !committed {
				return errors.New("ACK before committed success")
			}
			if !errors.Is(processCtx.Err(), context.DeadlineExceeded) {
				return errors.New("process child did not expire before ACK")
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return rx.Ack(ctx, mallmq.Delivery{})
		},
		timeout)
	if handleErr != nil {
		t.Fatalf("committed handler err=%v", handleErr)
	}
	if ackErr != nil || rx.acks != 1 {
		t.Fatalf("post-exhaustion success handle=%v ack=%v acks=%d", handleErr, ackErr, rx.acks)
	}
	if rx.ackCtxErr != nil || rx.ackDeadline <= 0 || rx.ackDeadline > 5*time.Second || rx.ackDeadline < 4*time.Second {
		t.Fatalf("fresh ACK budget=%v ctxErr=%v want ~5s", rx.ackDeadline, rx.ackCtxErr)
	}
	if parent.Err() != nil {
		t.Fatalf("parent unexpectedly cancelled: %v", parent.Err())
	}
}

// TestTask9b1Fix2ProcessAndAckParentCancelBetween proves that cancelling the
// parent between processing and ACK propagates to the ACK child: the fake Ack
// observes a cancelled context and returns it, so no false ACK success is
// fabricated.
func TestTask9b1Fix2ProcessAndAckParentCancelBetween(t *testing.T) {
	h := &Handler{}
	parent, cancel := context.WithCancel(context.Background())
	rx := &task9b1Fix2AckReceiver{}
	handleErr, ackErr := h.processAndAck(parent, true,
		func(context.Context) error {
			cancel() // parent cancels after processing, before ACK
			return nil
		},
		func(ctx context.Context) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return rx.Ack(ctx, mallmq.Delivery{})
		},
		context.WithTimeout)
	if handleErr != nil {
		t.Fatalf("handle=%v", handleErr)
	}
	if !errors.Is(ackErr, context.Canceled) {
		t.Fatalf("ACK after parent cancel err=%v", ackErr)
	}
	if rx.acks != 0 {
		t.Fatalf("cancelled ACK counted as success: %d", rx.acks)
	}
}

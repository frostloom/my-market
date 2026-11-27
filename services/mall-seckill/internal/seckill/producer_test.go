package seckill

import (
	"context"
	"errors"
	"net"
	"syscall"
	"testing"

	"github.com/segmentio/kafka-go"
)

func TestIsDefinitelyNotSent(t *testing.T) {
	dial := &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false}, {"raw dial after retries", dial, false},
		{"errno", syscall.ECONNREFUSED, false}, {"kafka", kafka.LeaderNotAvailable, false},
		{"timeout", context.DeadlineExceeded, false}, {"cancelled", context.Canceled, false},
		{"unknown", errors.New("unknown outcome"), false},
		{"explicit preflight", &DefinitelyNotSentError{Cause: dial}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsDefinitelyNotSent(tc.err); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestKafkaProducerPreflightAndClose(t *testing.T) {
	p := NewKafkaProducer(nil, "seckill.orders", nil)
	if err := p.Publish(context.Background(), "41", []byte("{}")); !IsDefinitelyNotSent(err) {
		t.Fatalf("invalid config: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = NewKafkaProducer([]string{"127.0.0.1:1"}, "seckill.orders", nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.Publish(ctx, "41", nil); !IsDefinitelyNotSent(err) {
		t.Fatalf("pre-cancel: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.Publish(context.Background(), "41", nil); !IsDefinitelyNotSent(err) {
		t.Fatalf("closed: %v", err)
	}
}

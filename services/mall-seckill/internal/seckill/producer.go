package seckill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	pkgkafka "github.com/frostloom/my-market/pkg/kafka"
	"github.com/segmentio/kafka-go"
)

// Producer publishes the Reserve event verbatim. An ordinary error has an
// uncertain outcome, including dial errors returned after Writer retries.
type Producer interface {
	Publish(context.Context, string, []byte) error
}

// DefinitelyNotSentError may ONLY be returned when zero writer/send calls were
// attempted. It is an explicit adapter assertion, never an errno classifier.
// Other Producer implementations must uphold the same pre-send invariant.
type DefinitelyNotSentError struct{ Cause error }

func (e *DefinitelyNotSentError) Error() string {
	if e == nil || e.Cause == nil {
		return "seckill: definitely not sent"
	}
	return "seckill: definitely not sent: " + e.Cause.Error()
}
func (e *DefinitelyNotSentError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

type attemptedSendError struct{ cause error }

func (e *attemptedSendError) Error() string {
	return "seckill: attempted send outcome uncertain: " + e.cause.Error()
}
func (e *attemptedSendError) Unwrap() error { return e.cause }

func IsDefinitelyNotSent(err error) bool {
	var attempted *attemptedSendError
	if errors.As(err, &attempted) {
		return false
	}
	var e *DefinitelyNotSentError
	return errors.As(err, &e) && e != nil
}

// KafkaProducer deliberately retains pkg/kafka's synchronous RequireAll writer:
// MaxAttempts=3, BatchSize=0 (kafka-go default), BatchTimeout=10ms, Hash balancer.
// Once the writer is invoked, no error is promoted to definitely-not-sent.
type KafkaProducer struct {
	mu        sync.RWMutex
	writer    *pkgkafka.Producer
	brokers   []string
	topic     string
	configErr error
	closed    bool
	closeOnce sync.Once
	closeErr  error
}

func NewKafkaProducer(brokers []string, topic string, log *slog.Logger) *KafkaProducer {
	p := &KafkaProducer{topic: strings.TrimSpace(topic)}
	if log == nil {
		log = slog.Default()
	}
	if p.topic == "" || len(brokers) == 0 {
		p.configErr = errors.New("Kafka brokers and topic are required")
	}
	for _, broker := range brokers {
		broker = strings.TrimSpace(broker)
		host, port, err := net.SplitHostPort(broker)
		if err != nil || host == "" || port == "" {
			p.configErr = errors.New("Kafka broker must be host:port")
		}
		p.brokers = append(p.brokers, broker)
	}
	if p.configErr == nil {
		p.writer = pkgkafka.NewProducer(p.brokers, p.topic, log)
	}
	return p
}
func (*KafkaProducer) TransportVersion() uint32 { return TransportKafka }
func (p *KafkaProducer) Publish(ctx context.Context, key string, value []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(value, &fields); err == nil {
		for _, k := range []string{"event_id", "transport_version", "policy_version", "ordinary_price_cent", "discount_deadline_ms", "allocation_id", "promotion_version"} {
			if _, ok := fields[k]; ok {
				return &DefinitelyNotSentError{Cause: errors.New("Kafka rejects versioned transport metadata")}
			}
		}
	}
	if p == nil {
		return &DefinitelyNotSentError{Cause: errors.New("nil producer")}
	}
	p.mu.RLock()
	if p.closed || p.configErr != nil || p.writer == nil {
		err := p.configErr
		if err == nil {
			err = errors.New("producer closed or uninitialized")
		}
		p.mu.RUnlock()
		return &DefinitelyNotSentError{Cause: err}
	}
	writer := p.writer
	p.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return &DefinitelyNotSentError{Cause: err}
	}
	// Close may race with this call. Any error from this invocation remains
	// uncertain, even if kafka-go reports a closed writer or a raw dial failure.
	return writer.Publish(ctx, key, value)
}
func (p *KafkaProducer) Close() error {
	if p == nil {
		return nil
	}
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		writer := p.writer
		p.mu.Unlock()
		if writer != nil {
			p.closeErr = writer.Close()
		}
	})
	return p.closeErr
}

// Ping verifies metadata and a usable leader for the configured topic without
// publishing, creating topics, or inferring anything about a prior send.
func (p *KafkaProducer) Ping(ctx context.Context) error {
	if p == nil {
		return errors.New("nil producer")
	}
	p.mu.RLock()
	closed, configErr := p.closed, p.configErr
	p.mu.RUnlock()
	if closed {
		return errors.New("producer closed")
	}
	if configErr != nil {
		return configErr
	}
	var last error
	for _, broker := range p.brokers {
		probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		conn, err := (&kafka.Dialer{Timeout: 2 * time.Second}).DialContext(probeCtx, "tcp", broker)
		if err == nil {
			deadline, _ := probeCtx.Deadline()
			err = conn.SetDeadline(deadline)
			if err == nil {
				var partitions []kafka.Partition
				partitions, err = conn.ReadPartitions(p.topic)
				if err == nil {
					if len(partitions) == 0 {
						err = errors.New("topic has no partitions")
					}
					for _, partition := range partitions {
						if partition.Leader.ID < 0 || partition.Leader.Host == "" {
							err = errors.New("topic partition has no leader")
							break
						}
					}
				}
			}
			_ = conn.Close()
		}
		cancel()
		if err == nil {
			return nil
		}
		last = err
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return fmt.Errorf("Kafka topic readiness: %w", last)
}

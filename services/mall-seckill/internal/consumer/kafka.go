package consumer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"github.com/segmentio/kafka-go"
)

// KafkaFetcher isolates synchronous offset commits from billing's async reader.
// CommitMessages returns the broker result before Run can fetch a higher offset.
type KafkaFetcher struct {
	reader  *kafka.Reader
	brokers []string
	topic   string
	closed  atomic.Bool
}

func NewKafkaFetcher(brokers []string, group, topic string) (*KafkaFetcher, error) {
	if strings.TrimSpace(group) == "" || strings.TrimSpace(topic) == "" || len(brokers) == 0 {
		return nil, errors.New("Kafka brokers/group/topic required")
	}
	clean := make([]string, 0, len(brokers))
	for _, broker := range brokers {
		broker = strings.TrimSpace(broker)
		host, port, err := net.SplitHostPort(broker)
		if err != nil || host == "" || port == "" {
			return nil, errors.New("Kafka broker must be host:port")
		}
		clean = append(clean, broker)
	}
	return &KafkaFetcher{reader: kafka.NewReader(kafka.ReaderConfig{Brokers: clean, GroupID: group, GroupTopics: []string{topic}, MinBytes: 1, MaxBytes: 10e6, CommitInterval: 0, StartOffset: kafka.FirstOffset, Dialer: &kafka.Dialer{Timeout: 2 * time.Second}}), brokers: clean, topic: topic}, nil
}
func (f *KafkaFetcher) FetchMessage(ctx context.Context) (kafka.Message, error) {
	return f.reader.FetchMessage(ctx)
}
func (f *KafkaFetcher) CommitMessages(ctx context.Context, msgs ...kafka.Message) error {
	return f.reader.CommitMessages(ctx, msgs...)
}
func (f *KafkaFetcher) Close() error {
	if f.closed.Swap(true) {
		return nil
	}
	return f.reader.Close()
}

// Ping verifies metadata and partition leaders without producing or creating topics.
func (f *KafkaFetcher) Ping(ctx context.Context) error {
	if f.closed.Load() {
		return errors.New("Kafka reader closed")
	}
	var last error
	for _, broker := range f.brokers {
		probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		conn, err := (&kafka.Dialer{Timeout: 2 * time.Second}).DialContext(probeCtx, "tcp", broker)
		if err == nil {
			deadline, _ := probeCtx.Deadline()
			err = conn.SetDeadline(deadline)
			if err == nil {
				var parts []kafka.Partition
				parts, err = conn.ReadPartitions(f.topic)
				if err == nil {
					if len(parts) == 0 {
						err = errors.New("topic has no partitions")
					}
					for _, p := range parts {
						if p.Leader.ID < 0 || p.Leader.Host == "" {
							err = errors.New("topic partition has no leader")
							break
						}
					}
				}
			}
			err = errors.Join(err, conn.Close())
		}
		cancel()
		if err == nil {
			if f.closed.Load() {
				return errors.New("Kafka reader closed")
			}
			return nil
		}
		last = err
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return fmt.Errorf("Kafka topic readiness: %w", last)
}

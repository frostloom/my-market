package seckill

import (
	"context"
	"errors"
	"github.com/frostloom/my-market/pkg/mallmq"
	"log/slog"
	"os"
	"strings"
	"time"
)

// Empty defaults to the existing Kafka path. Unknown values fail closed; no
// fallback and no env variable can declare future business-policy gates ready.
func ParseTransport(getenv func(string) string) (string, error) {
	value := getenv("SECKILL_TRANSPORT")
	switch value {
	case "", "kafka":
		return "kafka", nil
	case "rocketmq":
		return value, nil
	default:
		return "", errors.New("SECKILL_TRANSPORT must be kafka|rocketmq")
	}
}
func RocketMQConfig(getenv func(string) string) (mallmq.Config, error) {
	return rocketMQConfig(getenv, RocketMQGroup, map[string]mallmq.TopicType{RocketMQTopic: mallmq.Normal})
}

// rocketMQConfig builds one validated config for an explicit group/topic set.
// One publisher instance cannot mix topic types, so NORMAL reservation and
// DELAY promotion-deadline traffic use separate calls/instances.
func rocketMQConfig(getenv func(string) string, group string, topics map[string]mallmq.TopicType) (mallmq.Config, error) {
	c := mallmq.Config{Endpoint: getenv("MALLMQ_ENDPOINT"), ConsumerGroup: group, Topics: topics, DialTimeout: 5 * time.Second, RequestTimeout: 5 * time.Second, AwaitDuration: 5 * time.Second, MaxDelay: 24 * time.Hour, AccessKey: getenv("MALLMQ_ACCESS_KEY"), SecretKey: getenv("MALLMQ_SECRET_KEY"), TLSServerName: getenv("MALLMQ_TLS_SERVER_NAME")}
	switch getenv("MALLMQ_PLAINTEXT") {
	case "", "false":
	case "true":
		c.Plaintext = true
	default:
		return c, errors.New("MALLMQ_PLAINTEXT must be true|false")
	}
	if path := getenv("MALLMQ_TLS_CA_FILE"); path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return c, errors.New("MALLMQ TLS CA unavailable")
		}
		c.TLSRootCAPEM = b
	}
	return c, c.Validate()
}

type RuntimeProducer interface {
	Producer
	Ping(context.Context) error
	Close() error
	TransportVersion() uint32
}

func NewSelectedProducer(getenv func(string) string, log *slog.Logger) (RuntimeProducer, error) {
	transport, err := ParseTransport(getenv)
	if err != nil {
		return nil, err
	}
	if transport == "kafka" {
		topic := getenv("SECKILL_TOPIC")
		if topic == "" {
			topic = "seckill.orders"
		}
		return NewKafkaProducer(strings.Split(getenv("KAFKA_BROKERS"), ","), topic, log), nil
	}
	c, err := RocketMQConfig(getenv)
	if err != nil {
		return nil, err
	}
	publisher, err := mallmq.NewPublisher(c)
	if err != nil {
		return nil, err
	}
	return NewRocketMQProducer(publisher, func(ctx context.Context) error { return mallmq.QueryRoute(ctx, c, RocketMQTopic) }), nil
}

// CheckPromotionDeadlineRoute is the explicit, managed-only readiness probe for
// the separate DELAY topic. It is not folded into the always-on producer Ping:
// a deployment that has not enabled managed promotions must not require the new
// resource, and the enable path must prove it before listening.
func CheckPromotionDeadlineRoute(ctx context.Context, getenv func(string) string) error {
	c, err := PromotionDeadlineConfig(getenv)
	if err != nil {
		return err
	}
	return mallmq.QueryRoute(ctx, c, PromotionDeadlineTopic)
}

// behavior-collector 是浏览器行为进入 Kafka 的唯一入口。
//
// 浏览器不直连 Kafka：本服务验证 token、检查 Consent、按行为目录校验 Schema、
// 派生 actor_key、过滤 Bot 与重复，然后批量写入 commerce.behavior.v1 与
// commerce.messaging.behavior.v1。支付/退款等事实不经过这里。
//
// 环境变量（凭据类必填，不落码）：
//
//	COLLECTOR_ADDR          默认 :18110
//	KAFKA_BROKERS           必填；空则启动失败（没有 Kafka 就没有入口）
//	BEHAVIOR_TOPIC          默认 commerce.behavior.v1
//	MESSAGING_BEHAVIOR_TOPIC 默认 commerce.messaging.behavior.v1
//	BEHAVIOR_ACTOR_SALT     必填；actor_key 的 HMAC 密钥（openssl rand -hex 32）
//	MARKET_OIDC_ISSUER      必填；缺省时每个批次都被拒绝
//	MARKET_OIDC_AUDIENCE    必填；同上
//
// 健康口 /healthz 与 /metrics 匿名：探针依赖的正是 token 的签发方。
package main

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/pkg/config"
	"github.com/frostloom/my-market/pkg/kafka"
	"github.com/frostloom/my-market/pkg/metrics"
	behaviorcollector "github.com/frostloom/my-market/services/analytics/behavior-collector"
)

// collectorVerifier builds the inbound verifier from the environment.
//
// Missing issuer/audience returns nil, and the handler fails closed: behaviour
// collection has no anonymous mode. Health and /metrics stay anonymous because
// a probe that needs a token fails when the identity provider is the thing that
// is down.
func collectorVerifier() behaviorcollector.Verifier {
	issuer := strings.TrimSpace(os.Getenv("MARKET_OIDC_ISSUER"))
	audience := strings.TrimSpace(os.Getenv("MARKET_OIDC_AUDIENCE"))
	if issuer == "" || audience == "" {
		slog.Warn("OIDC issuer/audience unset: every behaviour batch will be rejected")
		return nil
	}
	jwksURL := strings.TrimSpace(os.Getenv("MARKET_OIDC_JWKS_URI"))
	if jwksURL == "" {
		jwksURL = strings.TrimSuffix(issuer, "/") + "/protocol/openid-connect/certs"
	}
	return realmVerifier{inner: authcontext.NewVerifier(issuer, audience, authcontext.NewJWKS(jwksURL))}
}

// realmVerifier adapts authcontext.Verifier to the collector's narrow Verifier.
// The handler only ever sees a subject: roles, expiry and service-account never
// reach a behaviour record.
type realmVerifier struct {
	inner *authcontext.Verifier
}

func (v realmVerifier) Verify(ctx context.Context, token string) (behaviorcollector.Principal, error) {
	principal, err := v.inner.Verify(ctx, token)
	if err != nil {
		return behaviorcollector.Principal{}, err
	}
	return behaviorcollector.Principal{SubjectID: principal.SubjectID}, nil
}

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	brokers := splitBrokers(os.Getenv("KAFKA_BROKERS"))
	if len(brokers) == 0 {
		return errors.New("KAFKA_BROKERS 未设置：行为采集没有 Kafka 就没有入口")
	}
	salt := os.Getenv("BEHAVIOR_ACTOR_SALT")
	if salt == "" {
		return errors.New("BEHAVIOR_ACTOR_SALT 未设置：actor_key 需要部署级密钥")
	}

	topic := config.Getenv("BEHAVIOR_TOPIC", "commerce.behavior.v1")
	messagingTopic := config.Getenv("MESSAGING_BEHAVIOR_TOPIC", "commerce.messaging.behavior.v1")
	producer := &routedProducer{
		trade:     kafka.NewProducer(brokers, topic, slog.Default()),
		messaging: kafka.NewProducer(brokers, messagingTopic, slog.Default()),
	}
	defer func() { _ = producer.Close() }()

	collector, err := behaviorcollector.New(behaviorcollector.Config{
		Publisher: producer,
		ActorSalt: []byte(salt),
		Buffer:    config.GetenvInt("BEHAVIOR_BUFFER", behaviorcollector.DefaultBuffer),
	})
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.Handle("/v1/events:batch", behaviorcollector.HTTPHandler(collector, behaviorcollector.HTTPConfig{
		Verifier:      collectorVerifier(),
		OpenSubjectID: authcontext.LocalSubjectID,
	}))
	mux.Handle("/healthz", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	mux.Handle("/metrics", metrics.Handler())

	addr := config.Getenv("COLLECTOR_ADDR", ":18110")
	server := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()

	slog.Info("behavior collector listening", "addr", addr, "topic", topic, "messaging_topic", messagingTopic)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// routedProducer sends messaging behaviour to its own topic and everything else
// to the commerce behaviour topic.
//
// The split is by the event's domain owner, not by the event type: a new type
// from an existing owner lands where its siblings are, and a type from an
// unknown owner can never be written because the collector rejects it first.
type routedProducer struct {
	trade     *kafka.Producer
	messaging *kafka.Producer
}

func (p *routedProducer) PublishMany(ctx context.Context, records []kafka.Record) error {
	var trade, messaging []kafka.Record
	for _, record := range records {
		if strings.Contains(string(record.Value), `"domain_owner":"commerce/messaging"`) {
			messaging = append(messaging, record)
		} else {
			trade = append(trade, record)
		}
	}
	if len(trade) > 0 {
		if err := p.trade.PublishMany(ctx, trade); err != nil {
			return err
		}
	}
	if len(messaging) > 0 {
		if err := p.messaging.PublishMany(ctx, messaging); err != nil {
			return err
		}
	}
	return nil
}

func (p *routedProducer) Close() error {
	return errors.Join(p.trade.Close(), p.messaging.Close())
}

func splitBrokers(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

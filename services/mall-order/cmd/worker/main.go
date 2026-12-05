// Independent order worker: transport + public RPC only, never order SQL.
package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/frostloom/my-market/gen/go/commerce"
	"github.com/frostloom/my-market/libs/go/servicecall"
	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/services/mall-order/internal/taskworker"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if run(ctx) != nil {
		log.Print("order worker stopped: startup/runtime failure (details withheld)")
		os.Exit(1)
	}
}
func run(parent context.Context) error {
	if os.Getenv("ORDER_TASK_TRANSPORT") != "rocketmq" {
		return errors.New("independent worker requires rocketmq mode")
	}
	cfg, err := taskworker.ConfigFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	token := os.Getenv("CONTROL_PLANE_TOKEN")
	if strings.TrimSpace(token) == "" {
		return errors.New("CONTROL_PLANE_TOKEN required")
	}
	addr := envOr("ORDER_ADDR", "127.0.0.1:9112")
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return errors.New("invalid ORDER_ADDR")
	}
	group, err := taskworker.ConsumerGroupFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	// The order service verifies every business call. Without a service token
	// the worker would be rejected as unauthenticated at the first RPC, so the
	// credential is resolved before dialing and a missing one is a startup
	// error rather than a runtime surprise.
	service, err := servicecall.FromEnv(os.Getenv)
	if err != nil {
		return err
	}
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(service.UnaryClientInterceptor()))
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	ready := func(call context.Context) error {
		reply, e := healthpb.NewHealthClient(conn).Check(call, &healthpb.HealthCheckRequest{})
		if e != nil {
			return e
		}
		if reply == nil || reply.Status != healthpb.HealthCheckResponse_SERVING {
			return errors.New("order not ready")
		}
		for _, topic := range []string{taskworker.WorkTopic, taskworker.DeadlineTopic} {
			if e := mallmq.QueryRoute(call, cfg, topic); e != nil {
				return e
			}
		}
		return nil
	}
	check, end := context.WithTimeout(ctx, 5*time.Second)
	err = ready(check)
	end()
	if err != nil {
		return err
	}
	cfg.Topics = map[string]mallmq.TopicType{taskworker.WorkTopic: mallmq.Normal, taskworker.DeadlineTopic: mallmq.Delay}
	cfg.ConsumerGroup = group
	receiver, err := mallmq.NewReceiver(cfg)
	if err != nil {
		return err
	}
	defer func() {
		done := make(chan struct{})
		go func() { _ = receiver.Close(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			log.Print("worker MQ close deadline reached")
		}
	}()
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		call, end := context.WithTimeout(r.Context(), 5*time.Second)
		defer end()
		if ctx.Err() != nil || ready(call) != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("not ready\n"))
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	ln, err := net.Listen("tcp", envOr("ORDER_WORKER_HTTP_ADDR", ":9121"))
	if err != nil {
		return err
	}
	defer ln.Close()
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 6 * time.Second}
	defer func() {
		call, end := context.WithTimeout(context.Background(), 5*time.Second)
		defer end()
		_ = srv.Shutdown(call)
	}()
	exits := make(chan error, 2)
	consumer := &taskworker.Consumer{Receiver: receiver, Orders: mallv1.NewOrderServiceClient(conn), Token: token, OnPoll: func(e error) {
		if e == nil {
			log.Print("order worker receive complete")
		} else {
			log.Print("order worker receive failed")
		}
	}, OnOutcome: func(kind string, id, generation uint64, outcome string) {
		log.Printf("order task RPC kind=%s id=%d generation=%d outcome=%s", kind, id, generation, outcome)
	}, OnAck: func(stage, kind string, id, generation uint64, brokerMessageID, eventID string) {
		// Non-secret observability only: no receipt handle, token or raw body.
		log.Printf("order task %s kind=%s id=%d generation=%d brokerMessageID=%s eventID=%s", stage, kind, id, generation, brokerMessageID, eventID)
	}}
	go func() {
		consumer.Run(ctx, func() { log.Print("order worker pass failed; no unproved ACK") })
		exits <- ctx.Err()
	}()
	go func() { exits <- srv.Serve(ln) }()
	log.Print("independent order worker ready")
	select {
	case <-ctx.Done():
		err = nil
	case err = <-exits:
	}
	cancel()
	_ = srv.Close()
	select {
	case <-exits:
	case <-time.After(6 * time.Second):
		if err == nil {
			err = errors.New("worker shutdown deadline reached")
		}
	}
	return err
}
func envOr(key, def string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return def
}

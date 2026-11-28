// mall-seckill-consumer: persistence, authority arbitration and durable recovery.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/consumer"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
func run() (result error) {
	token := strings.TrimSpace(os.Getenv(controlplane.Env))
	if token == "" {
		return errors.New("CONTROL_PLANE_TOKEN is required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	dsn, err := boundedDSN(os.Getenv("MARKET_MYSQL_DSN"))
	if err != nil {
		return err
	}
	st, err := store.OpenStore(dsn)
	if err != nil {
		return errors.New("consumer MySQL startup failed")
	}
	closers := []func() error{st.Close}
	defer func() { result = errors.Join(result, closeResources(closers...)) }()
	db, err := st.DB().DB()
	if err != nil {
		return errors.New("consumer SQL handle unavailable")
	}
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)
	rdb := redis.NewClient(&redis.Options{Addr: envOr("REDIS_ADDR", "127.0.0.1:6379"), Password: os.Getenv("REDIS_PASSWORD"), DialTimeout: 2 * time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, MaxRetries: -1, ContextTimeoutEnabled: true})
	closers = append(closers, rdb.Close)
	fetcher, err := consumer.NewKafkaFetcher(strings.Split(os.Getenv("KAFKA_BROKERS"), ","), envOr("KAFKA_CONSUMER_GROUP", "seckill-persist"), envOr("SECKILL_TOPIC", "seckill.orders"))
	if err != nil {
		return err
	}
	closers = append(closers, fetcher.Close)
	producer := seckill.NewKafkaProducer(strings.Split(os.Getenv("KAFKA_BROKERS"), ","), envOr("SECKILL_TOPIC", "seckill.orders"), slog.Default())
	closers = append(closers, producer.Close)
	conn, err := dialOrders(envOr("ORDER_ADDR", "127.0.0.1:9112"), token)
	if err != nil {
		return errors.New("consumer order client initialization failed")
	}
	closers = append(closers, conn.Close)
	checks := []func(context.Context) error{func(ctx context.Context) error {
		if err := db.PingContext(ctx); err != nil {
			return err
		}
		_, err := st.CountUnfinishedOutbox(ctx, store.OutboxCreateOrder)
		return err
	}, func(ctx context.Context) error { return rdb.Ping(ctx).Err() }, fetcher.Ping, producer.Ping, func(ctx context.Context) error {
		reply, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
		if err != nil {
			return err
		}
		if reply.GetStatus() != healthpb.HealthCheckResponse_SERVING {
			return errors.New("order authority not serving")
		}
		return nil
	}}
	if err := checkDependencies(ctx, 5*time.Second, checks...); err != nil {
		return fmt.Errorf("consumer dependency startup check: %w", err)
	}
	ln, err := net.Listen("tcp", envOr("SECKILL_CONSUMER_HTTP_ADDR", ":9115"))
	if err != nil {
		return err
	}
	defer ln.Close()
	// Structured quarantine logs are the audit sink; payloads are never silently dropped.
	handler := consumer.NewHandler(st, rdb, slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	ready := &readiness{}
	mux := http.NewServeMux()
	mux.Handle("/healthz", ready)
	mux.Handle("/status", statusHandler(st, handler, ready))
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	errs := make(chan error, 8) // seven workers plus the HTTP server can all exit together
	var wg, httpWG sync.WaitGroup
	wg.Add(7)
	start := func(work func() error) {
		go func() { defer wg.Done(); err := work(); ready.ready.Store(false); cancel(); errs <- err }()
	}
	ready.ready.Store(true)
	orders := mallv1.NewOrderServiceClient(conn)
	start(func() error { return handler.Run(ctx, fetcher) })
	start(func() error { handler.RunOutboxLoop(ctx, orders, time.Second); return ctx.Err() })
	start(func() error { handler.RunRestockLoop(ctx, orders, time.Second); return ctx.Err() })
	start(func() error { handler.RunSyncLoop(ctx, orders, 10*time.Second); return ctx.Err() })
	start(func() error { handler.RunRepublishLoop(ctx, producer, 30*time.Second); return ctx.Err() })
	start(func() error { handler.RunTimeoutLoop(ctx, orders, 60*time.Second); return ctx.Err() })
	start(func() error { handler.RunCompensateLoop(ctx, time.Second); return ctx.Err() })
	httpWG.Add(1)
	go func() { defer httpWG.Done(); err := srv.Serve(ln); ready.ready.Store(false); cancel(); errs <- err }()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	serving := true
	for serving {
		select {
		case <-ctx.Done():
			serving = false
		case err := <-errs:
			result = errors.Join(result, unexpectedExit(err))
			serving = false
		case <-ticker.C:
			ok := checkDependencies(ctx, 2*time.Second, checks...) == nil
			// A worker exit cancels the pair and cannot be overwritten by readiness checks.
			ready.ready.Store(ok && ctx.Err() == nil)
		}
	}
	ready.ready.Store(false)
	cancel()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		result = errors.Join(result, err, srv.Close())
	}
	stopped := make(chan struct{})
	go func() { wg.Wait(); httpWG.Wait(); close(stopped) }()
	select {
	case <-stopped:
	case <-shutdownCtx.Done():
		result = errors.Join(result, shutdownCtx.Err())
	}
	for {
		select {
		case err := <-errs:
			result = errors.Join(result, unexpectedExit(err))
		default:
			return result
		}
	}
}
func unexpectedExit(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	if err == nil {
		return errors.New("consumer worker exited unexpectedly")
	}
	return err
}
func boundedDSN(dsn string) (string, error) {
	if dsn == "" {
		return "", errors.New("MARKET_MYSQL_DSN is required")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return "", errors.New("MARKET_MYSQL_DSN invalid")
	}
	for _, d := range []*time.Duration{&cfg.Timeout, &cfg.ReadTimeout, &cfg.WriteTimeout} {
		if *d <= 0 || *d > 2*time.Second {
			*d = 2 * time.Second
		}
	}
	return cfg.FormatDSN(), nil
}

// All three authority calls receive exactly one value, replacing ambiguous caller
// metadata instead of AppendToOutgoingContext. Billing's shared dialer is unchanged.
func dialOrders(addr, token string) (*grpc.ClientConn, error) {
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("CONTROL_PLANE_TOKEN is required")
	}
	return grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		md, _ := metadata.FromOutgoingContext(ctx)
		md = md.Copy()
		md.Set(controlplane.MetadataKey, token)
		return invoke(metadata.NewOutgoingContext(ctx, md), method, req, reply, cc, opts...)
	}))
}

type readiness struct{ ready atomic.Bool }

func statusHandler(st *store.Store, handler *consumer.Handler, ready *readiness) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queryCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		pending, err := st.CountUnfinishedOutbox(queryCtx, store.OutboxCreateOrder)
		var compensating int64
		if err == nil {
			compensating, err = st.CountUnfinishedOutbox(queryCtx, store.OutboxCompensate)
		}
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			ready.ready.Store(false)
			w.WriteHeader(http.StatusServiceUnavailable)
			if err := json.NewEncoder(w).Encode(map[string]string{"error": "outbox SQL unavailable"}); err != nil {
				log.Printf("status write failed: %v", err)
			}
			return
		}
		// compensation_pending exposes operator-authorized conflict recoveries that
		// are not yet applied, so an unresolved End blocker is visible here too.
		snapshot := struct {
			consumer.Stats
			OutboxPending       int64 `json:"outbox_pending"`
			CompensationPending int64 `json:"compensation_pending"`
			Ready               bool  `json:"ready"`
		}{handler.Stats(), pending, compensating, ready.ready.Load()}
		if err := json.NewEncoder(w).Encode(snapshot); err != nil {
			log.Printf("status write failed: %v", err)
		}
	})
}

func (r *readiness) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if !r.ready.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("not ready\n"))
		return
	}
	_, _ = w.Write([]byte("ok\n"))
}
func checkDependencies(parent context.Context, timeout time.Duration, checks ...func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	results := make(chan error, len(checks))
	for i, check := range checks {
		go func(i int, check func(context.Context) error) {
			err := check(ctx)
			if err != nil {
				err = fmt.Errorf("dependency %d: %w", i, err)
			}
			results <- err
		}(i, check)
	}
	var result error
	for range checks {
		select {
		case err := <-results:
			result = errors.Join(result, err)
		case <-ctx.Done():
			return errors.Join(result, ctx.Err())
		}
	}
	return result
}
func closeResources(closers ...func() error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	results := make(chan error, len(closers))
	for _, close := range closers {
		go func(close func() error) { results <- close() }(close)
	}
	var result error
	for range closers {
		select {
		case err := <-results:
			result = errors.Join(result, err)
		case <-ctx.Done():
			return errors.Join(result, ctx.Err())
		}
	}
	return result
}
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

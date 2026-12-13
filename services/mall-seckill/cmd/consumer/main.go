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

	"github.com/frostloom/my-market/gen/go/commerce"
	"github.com/frostloom/my-market/libs/go/servicecall"
	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/pkg/mallmq"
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
	transport, err := seckill.ParseTransport(os.Getenv)
	if err != nil {
		return err
	}
	managedTasks, err := seckill.ParseManagedTasks(os.Getenv)
	if err != nil {
		return err
	}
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
	var fetcher *consumer.KafkaFetcher
	var receiver mallmq.Receiver
	var receivePing func(context.Context) error
	if transport == "kafka" {
		fetcher, err = consumer.NewKafkaFetcher(strings.Split(os.Getenv("KAFKA_BROKERS"), ","), envOr("KAFKA_CONSUMER_GROUP", "seckill-persist"), envOr("SECKILL_TOPIC", "seckill.orders"))
		if err != nil {
			return err
		}
		closers = append(closers, fetcher.Close)
		receivePing = fetcher.Ping
	} else {
		cfg, configErr := seckill.RocketMQConfig(os.Getenv)
		if configErr != nil {
			return configErr
		}
		receiver, err = mallmq.NewReceiver(cfg)
		if err != nil {
			return err
		}
		closers = append(closers, receiver.Close)
		receivePing = func(ctx context.Context) error { return mallmq.QueryRoute(ctx, cfg, seckill.RocketMQTopic) }
	}
	producer, err := seckill.NewSelectedProducer(os.Getenv, slog.Default())
	if err != nil {
		return err
	}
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
	}, func(ctx context.Context) error { return rdb.Ping(ctx).Err() }, receivePing, producer.Ping, func(ctx context.Context) error {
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
	// Legacy Kafka retains its log audit; RocketMQ isolates raw broker messages in SQL.
	handler := consumer.NewHandler(st, rdb, slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if releases, ok := producer.(seckill.ReleaseRequestPublisher); ok {
		handler.SetReleaseRequestPublisher(releases)
	}
	// Managed promotion lifecycle (prepare/stop/return) uses this explicit Redis
	// dependency only. It is injected for both transports so a stop/census can run
	// from the operator path; the prepare relay below starts only for RocketMQ.
	st.SetPromotionRedis(rdb)
	// The managed create-lease worker stays off unless the deployment explicitly
	// enabled it. Enabling requires RocketMQ, the injected managed Redis and the
	// complete quote+lease schema layout; a partial layout refuses to start.
	if err := seckill.ValidateManagedTasksStartup(managedTasks, transport, rdb != nil, func() error {
		if !managedTasks {
			return nil
		}
		return st.ValidateManagedSchema(ctx)
	}()); err != nil {
		return err
	}
	if managedTasks {
		st.SetManagedTasksEnabled(true)
	}
	var promotionPublisher mallmq.Publisher
	if transport == "rocketmq" {
		if selected, ok := producer.(interface{ MQPublisher() mallmq.Publisher }); ok {
			promotionPublisher = selected.MQPublisher()
		}
	}
	// The natural promotion-deadline worker is an independent DELAY topic/group.
	// It stays off unless the managed switch is on, and then it refuses to start
	// without the read-only receipt layout and a writable DELAY route.
	var deadlinePublisher mallmq.Publisher
	var deadlineReceiver mallmq.Receiver
	deadlineWorker := managedTasks && transport == "rocketmq"
	if deadlineWorker {
		if err := st.ValidatePromotionDeadlineSchema(ctx); err != nil {
			return err
		}
		deadlinePublisher, err = seckill.NewPromotionDeadlinePublisher(os.Getenv)
		if err != nil {
			return err
		}
		closers = append(closers, deadlinePublisher.Close)
		deadlineReceiver, err = seckill.NewPromotionDeadlineReceiver(os.Getenv)
		if err != nil {
			return err
		}
		closers = append(closers, deadlineReceiver.Close)
		cfg, cfgErr := seckill.PromotionDeadlineConfig(os.Getenv)
		if cfgErr != nil {
			return cfgErr
		}
		if err := mallmq.QueryRoute(ctx, cfg, seckill.PromotionDeadlineTopic); err != nil {
			return fmt.Errorf("consumer promotion deadline route check: %w", err)
		}
		// A past-due wake can arrive on the NORMAL receiver; fetch one delivery at a
		// time so its three 5s phases never share a 16-message batch lease.
		handler.SetManagedDeadlineWorker(true)
	}
	// The listener opens only after every startup capability (managed schema,
	// natural-deadline layout and DELAY route) has been proven read-only.
	ln, err := net.Listen("tcp", envOr("SECKILL_CONSUMER_HTTP_ADDR", ":9115"))
	if err != nil {
		return err
	}
	defer ln.Close()
	ready := &readiness{}
	mux := http.NewServeMux()
	mux.Handle("/healthz", ready)
	mux.Handle("/status", statusHandler(st, handler, ready))
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	errs := make(chan error, workerErrorCapacity(managedTasks, promotionPublisher != nil, deadlineWorker))
	var wg, httpWG sync.WaitGroup
	wg.Add(7)
	if promotionPublisher != nil {
		wg.Add(1)
	}
	if managedTasks {
		// The three managed loops replace the legacy authority loops for managed
		// tickets; they run alongside them because legacy tickets keep their path.
		wg.Add(3)
	}
	if deadlineWorker {
		// Independent DELAY receiver + relay + bounded recovery pass.
		wg.Add(3)
	}
	start := func(work func() error) {
		go func() { defer wg.Done(); err := work(); ready.ready.Store(false); cancel(); errs <- err }()
	}
	ready.ready.Store(true)
	orders := mallv1.NewOrderServiceClient(conn)
	start(func() error {
		if transport == "rocketmq" {
			return handler.RunRocketMQ(ctx, receiver)
		}
		return handler.Run(ctx, fetcher)
	})
	start(func() error { handler.RunOutboxLoop(ctx, orders, time.Second); return ctx.Err() })
	start(func() error { handler.RunRestockLoop(ctx, orders, time.Second); return ctx.Err() })
	start(func() error { handler.RunSyncLoop(ctx, orders, 10*time.Second); return ctx.Err() })
	start(func() error { handler.RunRepublishLoop(ctx, producer, 30*time.Second); return ctx.Err() })
	start(func() error { handler.RunTimeoutLoop(ctx, orders, 60*time.Second); return ctx.Err() })
	start(func() error { handler.RunCompensateLoop(ctx, time.Second); return ctx.Err() })
	if promotionPublisher != nil {
		start(func() error { handler.RunPromotionRelayLoop(ctx, promotionPublisher, time.Second); return ctx.Err() })
	}
	if managedTasks {
		start(func() error { handler.RunManagedOutboxLoop(ctx, orders, time.Second); return ctx.Err() })
		start(func() error { handler.RunManagedSyncLoop(ctx, orders, 10*time.Second); return ctx.Err() })
		start(func() error { handler.RunManagedTimeoutLoop(ctx, orders, 60*time.Second); return ctx.Err() })
	}
	if deadlineWorker {
		start(func() error { return handler.RunPromotionDeadlineReceiver(ctx, deadlineReceiver) })
		start(func() error {
			handler.RunPromotionDeadlineRelayLoop(ctx, deadlinePublisher, promotionPublisher, time.Second)
			return ctx.Err()
		})
		start(func() error { handler.RunPromotionDeadlineRecoveryLoop(ctx, 30*time.Second); return ctx.Err() })
	}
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

// workerErrorCapacity sizes the shutdown error channel so every sender can
// deliver without blocking wg.Wait: seven base workers + the optional promotion
// relay + three managed workers + three deadline workers + the HTTP server.
func workerErrorCapacity(managedTasks, relay, deadline bool) int {
	capacity := 7 + 1 // seven base workers + the HTTP server
	if relay {
		capacity++
	}
	if managedTasks {
		capacity += 3
	}
	if deadline {
		capacity += 3
	}
	return capacity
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
	// The order service verifies the realm token on every business call; the
	// control token is a second, separate fence. Both travel: one replaces
	// Authorization, the other is its own metadata key.
	service, err := servicecall.FromEnv(os.Getenv)
	if err != nil {
		return nil, err
	}
	return grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithChainUnaryInterceptor(service.UnaryClientInterceptor(), func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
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

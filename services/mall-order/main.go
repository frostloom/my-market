package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-order/internal/taskworker"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runOrderAPI(ctx); err != nil {
		log.Print("mall-order stopped: startup/runtime failure (details withheld)")
		os.Exit(1)
	}
}
func runOrderAPI(parent context.Context) error {
	// Parse mode/policy BEFORE external resources. Legacy never requires new DDL/MQ.
	mode, err := parseOrderTaskMode(os.Getenv("ORDER_TASK_TRANSPORT"))
	if err != nil {
		return err
	}
	// The managed-quote switch is validated before any SQL/MQ resource is opened.
	managedQuotes, err := parseManagedQuotesFlag(os.Getenv("ORDER_MANAGED_QUOTES"))
	if err != nil {
		return err
	}
	// The durable provider-refund switch is likewise validated before SQL/MQ.
	providerRefunds, err := parseProviderRefundsFlag(os.Getenv("ORDER_PROVIDER_REFUNDS"))
	if err != nil {
		return err
	}
	var mqCfg mallmq.Config
	if mode == "rocketmq" {
		mqCfg, err = taskworker.ConfigFromEnv(os.Getenv)
		if err != nil {
			return err
		}
	}
	dsn := os.Getenv("MARKET_MYSQL_DSN")
	if dsn == "" {
		return errors.New("MARKET_MYSQL_DSN required")
	}
	store, err := OpenStore(dsn)
	if err != nil {
		return err
	}
	defer store.Close()
	var publishers *taskPublishers
	if mode == "rocketmq" {
		check, cancel := context.WithTimeout(parent, 5*time.Second)
		err = store.ValidateMQSchema(check)
		cancel()
		if err != nil {
			return err
		}
		check, cancel = context.WithTimeout(parent, 5*time.Second)
		err = orderMQReady(check, mqCfg)
		cancel()
		if err != nil {
			return err
		}
		publishers, err = newTaskPublishers(mqCfg)
		if err != nil {
			return err
		}
		defer func() { closeBounded(publishers.Close) }()
		store.rocketMQTasks = true
	}
	// The on-path requires rocketmq transport plus a fully valid quote schema; the
	// off-path fails closed if managed rows already exist.
	if err := store.initializeManagedQuotes(parent, managedQuotes, mode); err != nil {
		return err
	}
	// The provider-refund gate runs after the quote/managed switch is established
	// (a managed marker with the refund core on still needs the managed prefix).
	if err := store.initializeProviderRefunds(parent, providerRefunds, mode); err != nil {
		return err
	}
	billingClient, closeBilling, err := dialBillingFromEnv()
	if err != nil {
		return err
	}
	defer closeBilling()
	store.billing = billingClient
	gs := grpc.NewServer(grpc.UnaryInterceptor(authcontext.UnaryServerInterceptor(grpcAuthConfig())))
	defer gs.Stop()
	mallv1.RegisterOrderServiceServer(gs, newOrderServer(store, os.Getenv(billingTokenEnv)))
	healthSrv := health.NewServer()
	healthpb.RegisterHealthServer(gs, healthSrv)
	reflection.Register(gs)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var wg sync.WaitGroup
	ready := func(call context.Context) error {
		db, e := store.db.DB()
		if e != nil {
			return e
		}
		if e = db.PingContext(call); e != nil {
			return e
		}
		if mode == "rocketmq" {
			return orderMQReady(call, mqCfg)
		}
		return nil
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		call, end := context.WithTimeout(r.Context(), 5*time.Second)
		defer end()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if ctx.Err() != nil || ready(call) != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("not ready\n"))
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	httpLn, err := net.Listen("tcp", envOr("ORDER_HTTP_ADDR", ":9120"))
	if err != nil {
		return err
	}
	defer httpLn.Close()
	grpcLn, err := net.Listen("tcp", envOr("ORDER_GRPC_ADDR", ":9112"))
	if err != nil {
		return err
	}
	defer grpcLn.Close()
	httpSrv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 6 * time.Second}
	defer func() {
		call, end := context.WithTimeout(context.Background(), 5*time.Second)
		defer end()
		_ = httpSrv.Shutdown(call)
	}()
	loops := taskLoops{
		legacyFulfillment: func(c context.Context) { RunFulfillmentLoop(c, store) },
		legacyTimeout:     func(c context.Context) { RunTimeoutLoop(c, store) },
		relay: func(c context.Context) {
			runOrderRelay(c, store, publishers, func() { log.Print("order relay pass failed; retained for retry") })
		},
	}
	for _, loop := range loops.forMode(mode) {
		wg.Add(1)
		go func(run func(context.Context)) { defer wg.Done(); run(ctx) }(loop)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				call, end := context.WithTimeout(ctx, 5*time.Second)
				e := ready(call)
				end()
				st := healthpb.HealthCheckResponse_SERVING
				if e != nil {
					st = healthpb.HealthCheckResponse_NOT_SERVING
				}
				healthSrv.SetServingStatus("", st)
			}
		}
	}()
	exits := make(chan error, 2)
	go func() { exits <- httpSrv.Serve(httpLn) }()
	go func() { exits <- gs.Serve(grpcLn) }()
	healthSrv.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	log.Printf("mall-order ready: transport=%s", mode)
	select {
	case <-ctx.Done():
		err = nil
	case err = <-exits:
	}
	healthSrv.SetServingStatus("", healthpb.HealthCheckResponse_NOT_SERVING)
	cancel()
	done := make(chan struct{})
	go func() { wg.Wait(); gs.GracefulStop(); close(done) }()
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		gs.Stop()
		if err == nil {
			err = errors.New("order shutdown deadline reached")
		}
	}
	return err
}
func closeBounded(closeFn func() error) {
	done := make(chan struct{})
	go func() { _ = closeFn(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		log.Print("MQ close deadline reached")
	}
}
func envOr(key, def string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return def
}

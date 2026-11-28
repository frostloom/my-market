// mall-seckill API: gRPC :9113 + HTTP :9114 (dependency readiness only).
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/app"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
func run() (result error) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	dsn, err := boundedDSN(os.Getenv("MARKET_MYSQL_DSN"))
	if err != nil {
		return err
	}
	// OpenStore's initial driver handshake is bounded by all three DSN timeouts.
	s, err := store.OpenStore(dsn)
	if err != nil {
		return errors.New("秒杀 MySQL 启动失败")
	}
	closers := []func() error{s.Close}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		result = errors.Join(result, closeResources(closeCtx, closers...))
	}()
	// Only main's infrastructure readiness obtains the SQL handle. App Buy never
	// receives this handle and uses no Store methods on the hot path.
	db, err := s.DB().DB()
	if err != nil {
		return errors.New("秒杀 SQL 连接句柄不可用")
	}
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)
	rdb := redis.NewClient(&redis.Options{Addr: envOr("REDIS_ADDR", "127.0.0.1:6379"), Password: os.Getenv("REDIS_PASSWORD"), DialTimeout: 2 * time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, MaxRetries: -1, ContextTimeoutEnabled: true})
	closers = append(closers, rdb.Close)
	prod := seckill.NewKafkaProducer(strings.Split(envOr("KAFKA_BROKERS", ""), ","), envOr("SECKILL_TOPIC", "seckill.orders"), slog.Default())
	closers = append(closers, prod.Close)
	goods, closeGoods, err := app.DialGoods(envOr("GOODS_ADDR", "127.0.0.1:9111"))
	if err != nil {
		return errors.New("秒杀商品客户端初始化失败")
	}
	closers = append(closers, func() error { closeGoods(); return nil })
	goodsPing, ok := goods.(interface{ Ping(context.Context) error })
	if !ok {
		return errors.New("秒杀商品客户端缺少 readiness")
	}
	checks := []func(context.Context) error{db.PingContext, func(ctx context.Context) error { return rdb.Ping(ctx).Err() }, prod.Ping, goodsPing.Ping}
	if err := checkDependencies(ctx, 5*time.Second, checks...); err != nil {
		return fmt.Errorf("秒杀依赖启动检查失败: %w", err)
	}
	grpcAddr, httpAddr := envOr("SECKILL_GRPC_ADDR", ":9113"), envOr("SECKILL_HTTP_ADDR", ":9114")
	grpcLn, err := net.Listen("tcp", grpcAddr)
	if err != nil {
		return fmt.Errorf("gRPC 监听失败: %w", err)
	}
	defer grpcLn.Close()
	httpLn, err := net.Listen("tcp", httpAddr)
	if err != nil {
		return fmt.Errorf("HTTP 监听失败: %w", err)
	}
	defer httpLn.Close()
	gs := grpc.NewServer()
	mallv1.RegisterSeckillServiceServer(gs, app.NewGRPCServer(app.NewService(s, s, s, rdb, prod, goods, time.Now)))
	hs := health.NewServer()
	healthpb.RegisterHealthServer(gs, hs)
	ready := newReadiness(hs)
	mux := http.NewServeMux()
	mux.Handle("/healthz", ready)
	httpSrv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	serveErr := make(chan error, 2)
	go func() { serveErr <- gs.Serve(grpcLn) }()
	go func() { serveErr <- httpSrv.Serve(httpLn) }()
	ready.set(true)
	log.Printf("mall-seckill 起服务：gRPC %s，HTTP %s（/healthz）", grpcAddr, httpAddr)
	// Run bounded checks in this control loop so shutdown cannot race a later
	// readiness=true transition from a background monitor.
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	serving := true
	for serving {
		select {
		case <-ctx.Done():
			serving = false
		case err := <-serveErr:
			if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, grpc.ErrServerStopped) {
				result = fmt.Errorf("秒杀服务提前退出: %w", err)
			}
			serving = false
		case <-ticker.C:
			ready.set(checkDependencies(ctx, 2*time.Second, checks...) == nil)
		}
	}
	ready.set(false)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return errors.Join(result, shutdownServers(shutdownCtx, gs, httpSrv))
}

// boundedDSN never returns the DSN (credentials) in an error. Clamp existing
// longer timeouts too; gorm.Open performs a synchronous first connection.
func boundedDSN(dsn string) (string, error) {
	if dsn == "" {
		return "", errors.New("MARKET_MYSQL_DSN 未设置")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return "", errors.New("MARKET_MYSQL_DSN 格式无效")
	}
	for _, duration := range []*time.Duration{&cfg.Timeout, &cfg.ReadTimeout, &cfg.WriteTimeout} {
		if *duration <= 0 || *duration > 2*time.Second {
			*duration = 2 * time.Second
		}
	}
	return cfg.FormatDSN(), nil
}

type readiness struct {
	ready  atomic.Bool
	health *health.Server
}

func newReadiness(hs *health.Server) *readiness { r := &readiness{health: hs}; r.set(false); return r }
func (r *readiness) set(ok bool) {
	r.ready.Store(ok)
	status := healthpb.HealthCheckResponse_NOT_SERVING
	if ok {
		status = healthpb.HealthCheckResponse_SERVING
	}
	r.health.SetServingStatus("", status)
	r.health.SetServingStatus("mall.v1.SeckillService", status)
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

// Parallel checks share one deadline and buffered results. A badly behaved
// checker cannot block readiness's caller past that deadline.
func checkDependencies(parent context.Context, timeout time.Duration, checks ...func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	results := make(chan error, len(checks))
	for i, check := range checks {
		go func(i int, check func(context.Context) error) {
			if check == nil {
				results <- fmt.Errorf("dependency %d missing", i)
				return
			}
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
func shutdownServers(ctx context.Context, gs *grpc.Server, httpSrv *http.Server) error {
	grpcStopped := make(chan struct{})
	httpStopped := make(chan error, 1)
	go func() { gs.GracefulStop(); close(grpcStopped) }()
	go func() { httpStopped <- httpSrv.Shutdown(ctx) }()
	var result error
	for grpcStopped != nil || httpStopped != nil {
		select {
		case <-grpcStopped:
			grpcStopped = nil
		case err := <-httpStopped:
			result = errors.Join(result, err)
			if err != nil {
				_ = httpSrv.Close()
			}
			httpStopped = nil
		case <-ctx.Done():
			gs.Stop()
			_ = httpSrv.Close()
			return errors.Join(result, ctx.Err())
		}
	}
	return result
}

// Writer.Close can flush buffered work and has no context parameter. Bound the
// caller and close independent resources concurrently even if one close hangs.
func closeResources(ctx context.Context, closers ...func() error) error {
	results := make(chan error, len(closers))
	for _, close := range closers {
		go func(close func() error) {
			if close == nil {
				results <- nil
				return
			}
			results <- close()
		}(close)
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

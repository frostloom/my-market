// Command server exposes the four benchmark scenarios over gRPC so both the Go
// and Java runtimes can be driven by the same load generator. It reads the same
// environment the compose file gives java-bench, which is what makes the two
// comparable.
package main

import (
	"context"
	"database/sql"
	"log"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"strconv"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	benchv1 "github.com/frostloom/my-market/benchmarks/polyglot/gen"
	"github.com/frostloom/my-market/benchmarks/polyglot/go/internal/admission"
	"github.com/frostloom/my-market/benchmarks/polyglot/go/internal/orderquery"
	"github.com/frostloom/my-market/benchmarks/polyglot/go/internal/stream"
)

func main() {
	addr := envOr("LISTEN_ADDR", ":9090")

	redisAddr := mustEnv("REDIS_ADDR")
	redisPool := mustInt("REDIS_POOL")
	connectTimeout := mustDuration("CONNECT_TIMEOUT_MS")

	rdb := redis.NewClient(&redis.Options{
		Addr:         redisAddr,
		PoolSize:     redisPool,
		DialTimeout:  connectTimeout,
		ReadTimeout:  mustDuration("REQUEST_TIMEOUT_MS"),
		WriteTimeout: mustDuration("REQUEST_TIMEOUT_MS"),
	})
	defer func() { _ = rdb.Close() }()

	luaPath := mustEnv("LUA_PATH")
	luaRaw, err := os.ReadFile(luaPath)
	if err != nil {
		log.Fatalf("read shared lua %s: %v", luaPath, err)
	}
	adm, err := admission.New(admission.Config{Redis: rdb, Lua: string(luaRaw), Prefix: envOr("BENCH_REDIS_PREFIX", "bench:")})
	if err != nil {
		log.Fatalf("admission: %v", err)
	}

	// MYSQL_ADDR is host:port; the benchmark schema is separate so the service can
	// assert its prefix. Build the DSN here so both runtimes share one shape.
	dsn := mustEnv("MYSQL_USER") + ":" + mustEnv("MYSQL_PASSWORD") + "@tcp(" + mustEnv("MYSQL_ADDR") + ")/" + envOr("BENCH_SCHEMA_PREFIX", "bench_") + "orders?parseTime=true"
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		log.Fatalf("mysql: %v", err)
	}
	db.SetMaxOpenConns(mustInt("MYSQL_MAX_OPEN"))
	db.SetMaxIdleConns(mustInt("MYSQL_MAX_IDLE"))
	defer func() { _ = db.Close() }()
	oq := orderquery.New(orderquery.Config{DB: db, Schema: envOr("BENCH_SCHEMA_PREFIX", "bench_") + "orders"})

	// The profile endpoint is evidence, not a product surface: run-suite.py
	// fetches a 10s CPU profile per run so a latency number can be explained.
	// It is bound to the same container and is never part of a product path.
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	go func() {
		log.Printf("go-bench pprof on :9091")
		if err := http.ListenAndServe(":9091", mux); err != nil {
			log.Printf("pprof server: %v", err)
		}
	}()

	srv := grpc.NewServer()
	benchv1.RegisterAdmissionServiceServer(srv, &admissionServer{svc: adm})
	benchv1.RegisterOrderQueryServiceServer(srv, &orderQueryServer{svc: oq})
	benchv1.RegisterStreamServiceServer(srv, &streamServer{svc: stream.New(stream.Config{})})

	healthSrv := health.NewServer()
	healthpb.RegisterHealthServer(srv, healthSrv)
	healthSrv.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("listen %s: %v", addr, err)
	}
	log.Printf("go-bench listening on %s", addr)
	if err := srv.Serve(ln); err != nil {
		log.Fatalf("serve: %v", err)
	}
}

type admissionServer struct {
	benchv1.UnimplementedAdmissionServiceServer
	svc *admission.Service
}

func (s *admissionServer) Reserve(ctx context.Context, req *benchv1.ReserveRequest) (*benchv1.ReserveReply, error) {
	return s.svc.Reserve(ctx, req)
}

type orderQueryServer struct {
	benchv1.UnimplementedOrderQueryServiceServer
	svc *orderquery.Service
}

func (s *orderQueryServer) GetOrder(ctx context.Context, req *benchv1.GetOrderRequest) (*benchv1.OrderReply, error) {
	return s.svc.GetOrder(ctx, req)
}

type streamServer struct {
	benchv1.UnimplementedStreamServiceServer
	svc *stream.Service
}

func (s *streamServer) Stream(req *benchv1.StreamRequest, srv benchv1.StreamService_StreamServer) error {
	return s.svc.Stream(srv.Context(), req, srv.Send)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("%s is required", key)
	}
	return v
}

func mustInt(key string) int {
	raw := mustEnv(key)
	n, err := strconv.Atoi(raw)
	if err != nil {
		log.Fatalf("%s=%q is not an integer", key, raw)
	}
	return n
}

func mustDuration(key string) time.Duration {
	raw := mustEnv(key)
	ms, err := strconv.Atoi(raw)
	if err != nil {
		log.Fatalf("%s=%q is not milliseconds", key, raw)
	}
	return time.Duration(ms) * time.Millisecond
}

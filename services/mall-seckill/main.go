// mall-seckill API 骨架：gRPC :9113 + HTTP :9114（仅 /healthz）。
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	// T1 仅验证注入；此骨架不打开数据库，也不连接 Redis/Kafka。
	if os.Getenv("MARKET_MYSQL_DSN") == "" {
		return fmt.Errorf("MARKET_MYSQL_DSN 未设置")
	}
	grpcAddr := envOr("SECKILL_GRPC_ADDR", ":9113")
	httpAddr := envOr("SECKILL_HTTP_ADDR", ":9114")

	grpcLn, err := net.Listen("tcp", grpcAddr)
	if err != nil {
		return fmt.Errorf("gRPC 监听 %s 失败: %w", grpcAddr, err)
	}
	defer grpcLn.Close()
	httpLn, err := net.Listen("tcp", httpAddr)
	if err != nil {
		return fmt.Errorf("HTTP 监听 %s 失败: %w", httpAddr, err)
	}
	defer httpLn.Close()

	gs := grpc.NewServer()
	mallv1.RegisterSeckillServiceServer(gs, &mallv1.UnimplementedSeckillServiceServer{})
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok\n")
	})
	httpSrv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	serveErr := make(chan error, 2)
	go func() {
		serveErr <- gs.Serve(grpcLn)
	}()
	go func() {
		serveErr <- httpSrv.Serve(httpLn)
	}()
	log.Printf("mall-seckill 骨架起服务：gRPC %s，HTTP %s（/healthz）", grpcAddr, httpAddr)

	var result error
	select {
	case <-ctx.Done():
		log.Print("收到退出信号，开始优雅停机")
	case err := <-serveErr:
		result = fmt.Errorf("服务提前退出: %w", err)
	}

	// GracefulStop 不自带期限；超时强制 Stop，避免未完成 RPC 阻塞退出。
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	grpcStopped := make(chan struct{})
	go func() {
		gs.GracefulStop()
		close(grpcStopped)
	}()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("HTTP 优雅停机超时，关闭连接: %v", err)
		_ = httpSrv.Close()
	}
	select {
	case <-grpcStopped:
	case <-shutdownCtx.Done():
		gs.Stop()
		<-grpcStopped
	}
	return result
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

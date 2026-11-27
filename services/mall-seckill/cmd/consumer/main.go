// mall-seckill-consumer 骨架：HTTP :9115（仅 /healthz），暂不消费 Kafka。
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
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	// T1 仅验证注入，不打开数据库或连接 Kafka。
	if os.Getenv("MARKET_MYSQL_DSN") == "" {
		return fmt.Errorf("MARKET_MYSQL_DSN 未设置")
	}
	httpAddr := envOr("SECKILL_CONSUMER_HTTP_ADDR", ":9115")
	httpLn, err := net.Listen("tcp", httpAddr)
	if err != nil {
		return fmt.Errorf("HTTP 监听 %s 失败: %w", httpAddr, err)
	}
	defer httpLn.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok\n")
	})
	httpSrv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- httpSrv.Serve(httpLn)
	}()
	log.Printf("mall-seckill-consumer 骨架起服务：HTTP %s（/healthz）", httpAddr)

	var result error
	select {
	case <-ctx.Done():
		log.Print("收到退出信号，开始优雅停机")
	case err := <-serveErr:
		result = fmt.Errorf("HTTP 服务提前退出: %w", err)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("HTTP 优雅停机超时，关闭连接: %v", err)
		_ = httpSrv.Close()
	}
	return result
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

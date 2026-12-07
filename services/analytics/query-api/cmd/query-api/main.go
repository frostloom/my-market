// query-api 在已批准指标目录上提供只读查询（Plan 4 Task 4）。
//
// 环境变量：
//
//	QUERY_API_ADDR      默认 :18120
//	CLICKHOUSE_URL      必填；例如 http://clickhouse:8123
//	CLICKHOUSE_USER     必填
//	CLICKHOUSE_PASSWORD 必填
//
// 它不接受任意 SQL：指标名是目录的键，时间范围是 RFC3339 常量，维度是声明
// 过的名字。ClickHouse 故障只让查询返回 503，不影响任何在线业务路径。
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

	"github.com/frostloom/my-market/pkg/config"
	queryapi "github.com/frostloom/my-market/services/analytics/query-api"
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	base := strings.TrimSuffix(os.Getenv("CLICKHOUSE_URL"), "/")
	if base == "" {
		return errors.New("CLICKHOUSE_URL 未设置")
	}
	api, err := queryapi.New(queryapi.Config{
		Runner: queryapi.NewClickHouseRunner(base, os.Getenv("CLICKHOUSE_USER"), os.Getenv("CLICKHOUSE_PASSWORD")),
	})
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.Handle("/v1/metrics/", queryapi.HTTPHandler(api))
	mux.Handle("/healthz", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))

	addr := config.Getenv("QUERY_API_ADDR", ":18120")
	server := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	slog.Info("query api listening", "addr", addr)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

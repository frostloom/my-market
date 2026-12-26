// mall-bff 服务入口：商城对外的唯一 HTTP 入口（REST :18090，R6 将在此端口
// 挂 go:embed 前端，本任务仅 API）。健康口沿用服务模式：/healthz 同端口。
//
// 环境变量（全部可缺省走 dev 默认；凭据类必填不落码）：
//
//	BFF_ADDR            默认 :18090
//	GOODS_ADDR          默认 127.0.0.1:9111
//	SECKILL_ADDR        默认 127.0.0.1:9113
//	ORDER_ADDR          默认 127.0.0.1:9112
//	SECKILL_ORDER_ADDR  empty=legacy; explicit Java Trade OrderService for S orders
//	GATEWAY_ADDR        默认 http://127.0.0.1:18080（会话链路 /auth/*，D14）
//	BILLING_ADDR        默认 127.0.0.1:9101（billing gRPC；/me/overview 余额）
//	BILLING_ADMIN_ADDR  默认 http://127.0.0.1:9103（admin HTTP；流水最近 10 条）
//	CONTROL_PLANE_TOKEN 必填——billing gRPC/admin HTTP 鉴权（compose 双侧注入）
//	REDIS_ADDR          默认 127.0.0.1:6381（dev Redis 容器映射口）
//	BFF_REDIS_POOL_SIZE 默认512，严格1..2048；同时限定idle和active上限
//	BFF_REDIS_MIN_IDLE_CONNS 默认64，允许0，必须<=pool size
//	PAY_CALLBACK_SECRET 必填——/payments/callback 验签与 mock provider 签名
//	                    共用的 HMAC 密钥（openssl rand -hex 32；.env.example 有模板）
//	PAY_CALLBACK_URL    默认 http://127.0.0.1:18090（mock 回调回打自身基址；
//	                    反代/容器部署时置对外可达地址）
package main

import (
	"context"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/frostloom/my-market/pkg/metrics"
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))

	redisPool, err := bffRedisPoolConfigFromEnv(os.LookupEnv)
	if err != nil {
		log.Fatal("invalid BFF Redis pool configuration")
	}
	secret := os.Getenv("PAY_CALLBACK_SECRET")
	if secret == "" {
		log.Fatal("PAY_CALLBACK_SECRET 未设置（回调验签与 mock 签名共用密钥，形如 openssl rand -hex 32 输出）")
	}
	commerceEntry, err := parseCommerceEntry(os.Getenv("COMMERCE_ENTRY"))
	if err != nil {
		log.Fatal(err)
	}

	cfg := Config{
		Addr:              envOr("BFF_ADDR", ":18090"),
		GatewayBase:       envOr("GATEWAY_ADDR", "http://127.0.0.1:18080"),
		CallbackSelfURL:   envOr("PAY_CALLBACK_URL", "http://127.0.0.1:18090"),
		PayCallbackSecret: []byte(secret),
		RateLimitPerMin:   envIntOr("RATE_LIMIT_PER_MIN", 120),
		AuthCacheTTL:      30 * time.Second,
		CallbackDelay:     200 * time.Millisecond,
		// 管理端三项：缺失/非法时管理接口 503，但不阻断旧 BFF 启动。
		AdminOrigin:       os.Getenv("MALL_ADMIN_ORIGIN"),
		AdminCSRFSecret:   []byte(os.Getenv("MALL_ADMIN_CSRF_SECRET")),
		BillingAdminBase:  envOr("BILLING_ADMIN_ADDR", "http://127.0.0.1:9103"),
		ControlPlaneToken: os.Getenv("CONTROL_PLANE_TOKEN"),
		// 普通商城入口：默认 Java；只有显式 go 才启用旧实现作为回滚。
		// 切换是部署决定，不是运行时探测。
		CommerceEntry: commerceEntry,
		OpenAuth:      true,
		OIDCIssuer:    strings.TrimSpace(os.Getenv("MARKET_OIDC_ISSUER")),
		OIDCAudience:  strings.TrimSpace(os.Getenv("MARKET_OIDC_AUDIENCE")),
		OIDCJWKSURI:   strings.TrimSpace(os.Getenv("MARKET_OIDC_JWKS_URI")),
	}

	// 下游要求服务身份。缺少 OIDC 配置时 BFF 仍然起服（旧 API Key 路径不受影响），
	// 但每个下游调用会带着一个明确的错误失败，而不是悄悄不带 token 发出去。
	serviceTokens, tokenErr := serviceTokenSourceFromEnv(os.Getenv)
	if tokenErr != nil {
		log.Printf("警告：服务身份未配置，下游 gRPC 调用将失败（%v）", tokenErr)
	}
	tokenFor := func(ctx context.Context) (string, error) {
		if serviceTokens == nil {
			return "", tokenErr
		}
		return serviceTokens.Token(ctx)
	}

	goodsTLS, goodsTLSErr := goodsClientTLSConfigFromEnv()
	if goodsTLSErr != nil {
		log.Fatalf("配置 mall-goods mTLS 失败: %v", goodsTLSErr)
	}
	goods, closeGoods, err := dialGoods(envOr("GOODS_ADDR", "127.0.0.1:9111"), tokenFor, goodsTLS)
	if err != nil {
		log.Fatalf("连接 mall-goods 失败: %v", err)
	}
	orders, closeOrder, err := dialOrder(envOr("ORDER_ADDR", "127.0.0.1:9112"), tokenFor)
	if err != nil {
		log.Fatalf("连接 mall-order 失败: %v", err)
	}
	if managedAddr := strings.TrimSpace(os.Getenv("SECKILL_ORDER_ADDR")); managedAddr != "" {
		cfg.SeckillOrderAuthority = true
		managedOrders, closeManagedOrders, dialErr := dialSeckillOrderAuthority(
			managedAddr, os.Getenv("CONTROL_PLANE_TOKEN"))
		if dialErr != nil {
			closeOrder()
			log.Fatalf("连接 Java Trade 秒杀订单接口失败: %v", dialErr)
		}
		orders = newRoutedOrderClient(orders, managedOrders)
		legacyClose := closeOrder
		closeOrder = func() {
			closeManagedOrders()
			legacyClose()
		}
	}
	// billing 两侧（R2 overview）：gRPC 余额 + admin HTTP 流水。
	// CONTROL_PLANE_TOKEN 未设置即退出（fail-closed，见 handler_me.go）。
	billing, closeBilling, err := dialBillingFromEnv()
	if err != nil {
		log.Fatalf("连接 billing 失败: %v", err)
	}
	topups, err := newAdminTopupsFromEnv()
	if err != nil {
		closeBilling()
		log.Fatalf("配置 billing admin 失败: %v", err)
	}
	rdb, err := newBFFRedisClientWithConfig(envOr("REDIS_ADDR", "127.0.0.1:6381"), redisPool)
	if err != nil {
		log.Fatal("invalid BFF Redis pool configuration")
	}
	if err := metrics.RegisterBFFRedisPool(rdb); err != nil {
		log.Printf("警告：BFF Redis pool metrics registration failed (%v)", err)
	}
	// Readiness is bounded across the availability check, distinct-pool warmup
	// and script preload. Redis failure remains nonfatal/fail-open.
	redisReadyCtx, cancelRedisReady := context.WithTimeout(context.Background(), 5*time.Second)
	if err := rdb.Ping(redisReadyCtx).Err(); err != nil {
		log.Printf("警告：Redis 不可达（%v）——限流 fail-open 运行", err)
	}
	if err := warmBFFRedisPool(redisReadyCtx, rdb); err != nil {
		log.Printf("警告：BFF Redis pool readiness incomplete; limiter fail-open retained")
	}
	// Warm the buy script before the first burst; failure is nonfatal and Run
	// retains its NOSCRIPT fallback after Redis restart/flush.
	if err := combinedSeckillLimiter.Load(redisReadyCtx, rdb).Err(); err != nil {
		log.Printf("警告：combined limiter script preload failed (%v); runtime fallback retained", err)
	}
	cancelRedisReady()

	seckill, closeSeckill, err := dialSeckill(envOr("SECKILL_ADDR", "127.0.0.1:9113"), os.Getenv("CONTROL_PLANE_TOKEN"))
	if err != nil {
		log.Fatalf("连接 mall-seckill 失败: %v", err)
	}
	defer closeSeckill()
	// 管理能力是独立 capability：同一控制面令牌，但接口不混入用户 client。
	seckillAdmin, _, closeSeckillAdmin, err := DialSeckillAdmin(envOr("SECKILL_ADDR", "127.0.0.1:9113"), os.Getenv("CONTROL_PLANE_TOKEN"))
	if err != nil {
		log.Fatalf("连接 mall-seckill 管理接口失败: %v", err)
	}
	defer closeSeckillAdmin()
	adminOrders, closeAdminOrders, err := DialAdminOrder(envOr("ORDER_ADDR", "127.0.0.1:9112"), os.Getenv("CONTROL_PLANE_TOKEN"))
	if err != nil {
		log.Fatalf("连接 mall-order 管理接口失败: %v", err)
	}
	defer closeAdminOrders()
	app := NewAppWithAdmin(cfg, goods, orders, billing, topups, rdb, seckill, seckillAdmin, adminOrders)

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	lnErr := make(chan error, 1)
	go func() { lnErr <- srv.ListenAndServe() }()
	log.Printf("mall-bff 起服务：%s（/api/v1 + /healthz）；gateway=%s goods=%s order=%s billing=%s admin=%s redis=%s",
		cfg.Addr, cfg.GatewayBase, envOr("GOODS_ADDR", "127.0.0.1:9111"), envOr("ORDER_ADDR", "127.0.0.1:9112"),
		envOr("BILLING_ADDR", "127.0.0.1:9101"), envOr("BILLING_ADMIN_ADDR", "http://127.0.0.1:9103"), rdb.Options().Addr)

	// 优雅退出：SIGINT/SIGTERM → 停 HTTP → 关下游连接/Redis。
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	select {
	case <-ctx.Done():
		log.Printf("收到退出信号，开始优雅停机")
	case err := <-lnErr:
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP serve 退出: %v", err)
		}
	}
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdown()
	_ = srv.Shutdown(shutdownCtx)
	_ = app.Close()
	closeGoods()
	closeOrder()
	closeBilling()
	_ = rdb.Close()
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envIntOr(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		n, err := strconv.Atoi(v)
		if err == nil && n > 0 {
			return n
		}
	}
	return def
}

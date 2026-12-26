// router.go：mall-bff 应用装配与路由表（api-contract §2-§7 一一对应）。
//
// 中间件顺序（外→内）：recoverShape（panic 统一形状）→ errShape（统一错误出口）
// → 路由组。限流挂点：注册/登录在鉴权前按 IP；鉴权路由组按租户（auth 之后）。
// R6 前不做静态托管（go:embed 前端属 R6）；健康口沿用服务模式：/healthz 同端口。
package main

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/metrics"
)

// hashSHA256 hmac 构造用（签名/验签共用）。
var hashSHA256 = sha256.New

// Config 应用配置（全部来自环境变量；见 main.go env 映射）。
type Config struct {
	Addr              string        // 监听地址（默认 :18090）
	GatewayBase       string        // gateway 基址（默认 http://127.0.0.1:18080）
	CallbackSelfURL   string        // mock provider 回调基址（默认 http://127.0.0.1:18090）
	PayCallbackSecret []byte        // 回调 HMAC 密钥（必填，凭据不落码）
	RateLimitPerMin   int           // 默认 120（契约 §8）
	AuthCacheTTL      time.Duration // 会话缓存 TTL（默认 30s）
	CallbackDelay     time.Duration // mock 异步回调延迟（默认 200ms；测试可覆写）
	// 管理端（Task8）：三项任一缺失/非法时管理接口统一 503，旧 BFF 启动不受影响。
	AdminOrigin      string // MALL_ADMIN_ORIGIN：scheme://host[:port]，无路径/凭据
	AdminCSRFSecret  []byte // MALL_ADMIN_CSRF_SECRET：≥32 字节，HMAC 会话绑定 CSRF
	BillingAdminBase string // BILLING_ADMIN_ADDR：billing admin HTTP 基址（/admin/auth/me）
	// ControlPlaneToken 是出站 /admin/auth/me 的机器凭据（X-Control-Token），
	// 与人类管理员会话（X-Admin-Token）角色独立；缺失时管理接口 503。
	ControlPlaneToken string
	// CommerceEntry 是普通商城（商品/购物车/订单/支付）的入口：空值或 "java"
	// 由 Java trade-service 提供，本服务将这些路径改为 503；只有显式 "go"
	// 才启用旧实现作为回滚。
	// 切换是显式配置，不是探测：两个实现同时服务同一组路径，就是切换要消除的
	// 双写。秒杀、充值、会话、管理端不受此开关影响。
	CommerceEntry string
	// SeckillOrderAuthority 表示 BFF 的 SECKILL_ORDER_ADDR 已指向 Java Trade：
	// S 凭证订单查询/支付/取消/退款与回调继续由 BFF 转发到 Java，其余普通商城
	// 路径在 COMMERCE_ENTRY=java 时仍返回 503。
	SeckillOrderAuthority bool
	// OpenAuth opens the browser buyer and admin routes with a local all-roles
	// identity, so the UI needs no sign-in. main.go enables it by default.
	OpenAuth bool
	// OIDC 浏览器 JWT 校验：三项任一缺失时不启用 JWT 路径，旧会话保持可用。
	OIDCIssuer   string
	OIDCAudience string
	OIDCJWKSURI  string
	// JWTVerifier 允许测试注入本地校验器；生产由 OIDC 配置构造。
	JWTVerifier jwtTokenVerifier
}

// commerceEntryIsJava 报告普通商城是否已交给 Java。
func (a *App) commerceEntryIsJava() bool {
	return a.cfg.CommerceEntry == commerceEntryJava
}

// isManagedSeckillOrderRequest reports whether the matched order route targets
// a managed S voucher whose authority is Java Trade.
func isManagedSeckillOrderRequest(c *gin.Context) bool {
	switch c.FullPath() {
	case "/api/v1/orders/:no", "/api/v1/orders/:no/pay",
		"/api/v1/orders/:no/cancel", "/api/v1/orders/:no/refund":
		return isManagedSeckillOrder(c.Param("no"))
	}
	return false
}

// switchedAway 是切换后普通商城路径的统一拒绝。
//
// 503 而不是 404：路径仍然存在，只是不由本服务提供；404 会让客户端以为
// 接口被删。消息点名新入口，部署时一眼能看出请求打错了服务。
func switchedAway(c *gin.Context) {
	respondErr(c, http.StatusServiceUnavailable, mallerr.CodeUpstreamUnavailable, false,
		"普通商城已由 Java trade-service 提供")
}

// App mall-bff 应用。
type App struct {
	cfg          Config
	engine       *gin.Engine
	sessions     *sessionCache
	goods        GoodsClient
	seckill      SeckillClient
	orders       OrderClient
	billing      BillingClient      // billing gRPC（/me/overview 余额；handler_me.go）
	topups       TopupsSource       // billing admin 流水（/me/overview 最近 10 条）
	admin        *adminAuth         // 管理端身份/CSRF（Task8；零值=管理接口 503）
	seckillAdmin SeckillAdminClient // 独立管理能力，不扩大旧 SeckillClient
	adminOrders  AdminOrderClient   // 订单失败任务恢复（Task7b RPC 复用）
	provider     PayProvider
	rdb          *redis.Client
	closeFns     []func()
}

// Handler 暴露 http.Handler（测试/托管复用）。
func (a *App) Handler() http.Handler { return a.engine }

// Close 释放下游连接与 Redis。
func (a *App) Close() error {
	for _, fn := range a.closeFns {
		fn()
	}
	return nil
}

// NewAppWithAdmin 装配含管理端能力的路由。管理客户端为独立 capability，
// 旧 NewApp 调用方（测试桩）无需实现内部管理 RPC。
func NewAppWithAdmin(cfg Config, goods GoodsClient, orders OrderClient, billing BillingClient, topups TopupsSource, rdb *redis.Client, seckill SeckillClient, seckillAdmin SeckillAdminClient, adminOrders AdminOrderClient) *App {
	a := NewApp(cfg, goods, orders, billing, topups, rdb, seckill)
	a.seckillAdmin = seckillAdmin
	a.adminOrders = adminOrders
	return a
}

// NewApp 装配路由。goods/orders/billing 为接口（gclient.go / handler_me.go）：
// 生产传 gRPC client / admin HTTP client，测试传桩。rdb 为 nil 时限流
// fail-open 全放行（无 Redis 的最小运行）。
// optionalSeckill preserves pre-R4 callers; omitted or nil returns shaped 503.
func NewApp(cfg Config, goods GoodsClient, orders OrderClient, billing BillingClient, topups TopupsSource, rdb *redis.Client, optionalSeckill ...SeckillClient) *App {
	log := slog.Default()
	cfg.CommerceEntry = normalizeCommerceEntry(cfg.CommerceEntry)
	if cfg.RateLimitPerMin <= 0 {
		cfg.RateLimitPerMin = 120
	}
	if cfg.AuthCacheTTL <= 0 {
		cfg.AuthCacheTTL = 30 * time.Second
	}
	if cfg.CallbackDelay <= 0 {
		cfg.CallbackDelay = 200 * time.Millisecond
	}
	gin.SetMode(gin.ReleaseMode)

	verifier := cfg.JWTVerifier
	if verifier == nil {
		verifier = oidcVerifier(cfg.OIDCIssuer, cfg.OIDCAudience, cfg.OIDCJWKSURI)
	}
	a := &App{
		cfg:      cfg,
		engine:   gin.New(),
		sessions: newSessionCache(cfg.AuthCacheTTL),
		goods:    goods,
		orders:   orders,
		billing:  billing,
		topups:   topups,
		rdb:      rdb,
		admin:    newAdminAuth(cfg.AdminOrigin, cfg.AdminCSRFSecret, cfg.BillingAdminBase, cfg.ControlPlaneToken),
	}
	if len(optionalSeckill) > 0 {
		a.seckill = optionalSeckill[0]
	}
	a.admin.jwtVerifier = verifier
	// 不信任任何代理头：gin 默认信任所有代理，X-Forwarded-For 可伪造——
	// IP 限流键（ClientIP）轮换 XFF 即每请求新桶，限流形同虚设。置 nil 后
	// ClientIP 回落 RemoteAddr（直连地址，不可伪造）。R3 进 K8s/Ingress 时
	// 改为信任集群网段（engine.SetTrustedProxies([]string{"10.0.0.0/8"})）。
	if err := a.engine.SetTrustedProxies(nil); err != nil {
		log.Warn("SetTrustedProxies failed", "err", err)
	}
	// mock provider 自持（回调基址经闭包动态解析——测试可先起 httptest
	// 服再改 a.cfg.CallbackSelfURL，与装配顺序解耦）。
	a.provider = newMockProvider(func() string { return a.cfg.CallbackSelfURL },
		cfg.PayCallbackSecret, cfg.CallbackDelay, log)

	gw := newGatewayClient(cfg.GatewayBase)
	a.engine.Use(recoverShape(log), errShape(log))

	// 健康口：同端口 /healthz（沿用各服务模式；R7 compose 用 HTTP 探活）。
	a.engine.GET("/healthz", func(c *gin.Context) {
		c.String(http.StatusOK, "ok\n")
	})

	// Aggregate metrics share the private-compatible health listener, not the
	// session-authenticated API group. No per-request identities are exposed.
	a.engine.GET("/metrics", gin.WrapH(metrics.Handler()))

	api := a.engine.Group("/api/v1")

	// —— 认证（§2，无需鉴权；IP 维度限流为 billing 槽位之外的第二层）——
	ipRL := rateLimitMiddleware(rdb, "ip", cfg.RateLimitPerMin, ipRateLimitKey, log)
	api.POST("/auth/register", ipRL, proxyRegister(gw))
	api.POST("/auth/login", ipRL, proxyLogin(gw))

	// —— 支付回调（§5，公开；信任边界=验签）——
	// 切换后回调由 Java 接收；这里一并拒绝，否则同一个回调会被两个实现各结算
	// 一次。
	api.POST("/payments/callback", func(c *gin.Context) {
		if a.commerceEntryIsJava() {
			if !a.cfg.SeckillOrderAuthority {
				switchedAway(c)
				return
			}
			handlePaymentCallback(orders, cfg.PayCallbackSecret, isManagedSeckillOrder)(c)
			return
		}
		handlePaymentCallback(orders, cfg.PayCallbackSecret)(c)
	})

	// —— 路由组：OpenAuth 时用本地身份，否则沿用会话鉴权 ——
	authed := api.Group("")
	if cfg.OpenAuth {
		authed.Use(openAuthMiddleware())
	} else {
		authed.Use(authMiddleware(log, gw, a.sessions, verifier))
	}
	authed.Use(authedRateLimitMiddleware(rdb, cfg.RateLimitPerMin, log))

	// logout 在鉴权组内（撤销当前会话；同时逐出本地会话缓存使登出即时生效）。
	authed.POST("/auth/logout", handleLogout(gw, a.sessions))

	// 普通商城（§3–§5）。切换后这些路径由 Java 提供，本服务明确拒绝而不是
	// 继续服务：两套实现同时写同一个订单库，就是切换要消除的双写。
	commerce := authed.Group("")
	if a.commerceEntryIsJava() {
		commerce.Use(func(c *gin.Context) {
			if a.cfg.SeckillOrderAuthority && isManagedSeckillOrderRequest(c) {
				c.Next()
				return
			}
			switchedAway(c)
			c.Abort()
		})
	}

	// 商品（§3）
	commerce.GET("/categories", handleCategories(goods))
	commerce.GET("/goods", handleListGoods(goods))
	commerce.GET("/goods/:id", handleGoodsDetail(goods))

	// 购物车（§4）
	commerce.GET("/cart", handleGetCart(orders))
	commerce.POST("/cart/items", handleAddCart(orders))
	commerce.PATCH("/cart/items/:id", handlePatchCartQty(orders))
	commerce.DELETE("/cart/items/:id", handleRemoveCart(orders))

	// 订单与支付（§5）。支付回调是渠道打进来的公开端点，不属于"买家入口"：
	// 切换后由 Java 的 /api/payments/callback 接收，Go 侧同样拒绝，避免同一个
	// 回调被两个实现各结算一次。
	commerce.POST("/orders", handleCreateOrder(orders))
	commerce.POST("/orders/:no/pay", handlePay(orders, a.provider))
	commerce.GET("/orders", handleListOrders(orders))
	commerce.GET("/orders/:no", handleGetOrder(orders))
	commerce.POST("/orders/:no/cancel", handleCancelOrder(orders))
	commerce.POST("/orders/:no/refund", handleRefundOrder(orders))

	// 我的信息（§7）：余额 + 最近 10 条流水；subscription R2.5 前恒 null。
	authed.GET("/me/overview", handleMeOverview(billing, topups))

	// 秒杀（§6）：独立租户令牌桶仅作用于 buy。
	authed.GET("/seckill/activities", a.handleSeckillActivities())
	authed.GET("/seckill/catalog", a.handleSeckillCatalog())
	authed.POST("/seckill/:id/buy", a.handleSeckillBuy())
	authed.GET("/seckill/:id/reservation", a.handleSeckillBuyerReservation())
	authed.GET("/seckill/orders/:voucher", a.handleSeckillVoucher())

	// 管理端（Task8，api-contract §9）：独立中间件组，每次请求重验 billing admin 会话。
	adminGroup := api.Group("/admin")
	if cfg.OpenAuth {
		adminGroup.Use(openAdminAuthMiddleware())
	} else {
		adminGroup.Use(adminAuthMiddleware(a.admin, log))
	}
	adminGroup.GET("/csrf", a.handleAdminCSRF())
	adminGroup.GET("/seckill/activities", a.handleAdminListPromotions())
	adminGroup.POST("/seckill/activities", a.handleAdminConfigurePromotion())
	adminGroup.POST("/seckill/activities/:id/stop", a.handleAdminStopPromotion())
	adminGroup.GET("/seckill/failed", a.handleAdminListFailedSeckill())
	adminGroup.POST("/seckill/failed/:kind/:id/requeue", a.handleAdminRequeueSeckill())
	adminGroup.GET("/order-tasks", a.handleAdminListOrderTasks())
	adminGroup.POST("/order-tasks/:kind/:id/requeue", a.handleAdminRequeueOrderTask())

	// 未注册路径：
	// 保持统一错误形状（gin 默认 404 空体会破坏契约 §0.2）。
	a.engine.NoRoute(func(c *gin.Context) {
		// 契约错误表无"路由不存在"码；取参数校验码 + 404（前端不应打到此处）。
		respondErr(c, http.StatusNotFound, mallerr.CodeInvalidParam, false, "接口不存在")
	})
	return a
}

// ---------------------------------------------------------------------------
// 共享小工具（分页写出 / 参数解析 / 随机数）

// writePage 游标分页响应（契约 §0.3）：next_cursor 空 → null 即到底。
func writePage(c *gin.Context, items any, nextCursor string, hasMore bool) {
	var next any
	if nextCursor != "" {
		next = nextCursor
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "next_cursor": next, "has_more": hasMore})
}

// parseUintStr 正整数字符串解析。
func parseUintStr(s string) (uint64, error) {
	return strconv.ParseUint(s, 10, 64)
}

// jsonDecode 宽松解码（上游/下游 JSON 响应容错）。
func jsonDecode(r io.Reader, into any) error {
	return json.NewDecoder(r).Decode(into)
}

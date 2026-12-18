// gateway 网关入口：OpenAI 兼容 HTTP 入口。
// 中间件顺序（有讲究）：
//
//	APIKey（先拒绝坏 key）→ Idempotency（生成 request_id）→ RateLimit（按租户）
//	→ AutoRoute（model:"auto" 三态路由：off 拒绝 / shadow 只记录 / on 改写）
package main

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/pkg/config"
	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/pkg/gatewayclient"
	"github.com/frostloom/my-market/pkg/jev"
	"github.com/frostloom/my-market/pkg/logger"
	"github.com/frostloom/my-market/pkg/metrics"
	"github.com/frostloom/my-market/pkg/observability"
	"github.com/frostloom/my-market/pkg/redisx"
	"github.com/frostloom/my-market/services/gateway/internal/autoroute"
	"github.com/frostloom/my-market/services/gateway/internal/handler"
	"github.com/frostloom/my-market/services/gateway/internal/middleware"
)

func main() {
	log := logger.New(config.Getenv("LOG_LEVEL", "info"))
	port := config.Getenv("GATEWAY_PORT", "8080")
	billingAddr := config.Getenv("BILLING_ADDR", "127.0.0.1:9101")
	billingAdminAddr := config.Getenv("BILLING_ADMIN_ADDR", "http://127.0.0.1:9103")
	routerAddr := config.Getenv("ROUTER_ADDR", "http://127.0.0.1:9102")
	agentAddr := config.Getenv("AGENT_ADDR", "http://127.0.0.1:9105")
	subagentsAddr := config.Getenv("SUBAGENTS_ADDR", "http://127.0.0.1:9106")
	reconcilerAddr := config.Getenv("RECONCILER_ADDR", "http://127.0.0.1:9106")
	queryAPIAddr := config.Getenv("QUERY_API_ADDR", "http://127.0.0.1:18120")
	collectorAddr := config.Getenv("COLLECTOR_ADDR", "http://127.0.0.1:18110")
	redisAddr := config.Getenv("REDIS_ADDR", "127.0.0.1:6381")
	redisPwd := config.Getenv("REDIS_PASSWORD", "")
	ratePerMin := config.GetenvInt("RATE_LIMIT_PER_MIN", 600)
	rateBurst := config.GetenvInt("RATE_LIMIT_BURST", min(ratePerMin, 100))
	// An absent or invalid setting keeps ambiguous upstream outcomes pending.
	// Explicit zero retains the legacy retry/refund behavior for controlled use.
	holdUnknown := config.GetenvInt("GATEWAY_HOLD_UNKNOWN", 1) != 0
	adminToken := config.Getenv("ADMIN_TOKEN", "")
	controlToken := controlplane.Require(log)
	handler.SetControlToken(controlToken)
	issuer := strings.TrimSpace(config.Getenv("MARKET_OIDC_ISSUER", ""))
	audience := strings.TrimSpace(config.Getenv("MARKET_OIDC_AUDIENCE", "my-market-api"))
	var verifier middleware.JWTParser
	if issuer != "" {
		jwksURL := strings.TrimSpace(config.Getenv("MARKET_OIDC_JWKS_URI", ""))
		if jwksURL == "" {
			jwksURL = strings.TrimSuffix(issuer, "/") + "/protocol/openid-connect/certs"
		}
		verifier = authcontext.NewVerifier(issuer, audience, authcontext.NewJWKS(jwksURL))
		log.Info("gateway JWT verification enabled", "issuer", issuer, "audience", audience, "jwks", jwksURL)
	} else {
		verifier = unavailableVerifier{}
		log.Warn("MARKET_OIDC_ISSUER 未配置：/api/ai/* 将拒绝所有 JWT")
	}
	log.Info("gateway billing safety mode", "hold_unknown", holdUnknown)

	rdb := redisx.New(redisAddr, redisPwd)
	if err := redisx.Ping(context.Background(), rdb); err != nil {
		log.Error("connect redis", "err", err)
		os.Exit(1)
	}
	bc, err := client.NewBilling(billingAddr, controlToken)
	if err != nil {
		log.Error("connect billing", "err", err)
		os.Exit(1)
	}
	defer bc.Close()
	rc := client.NewRouter(routerAddr, controlToken)

	// model:"auto" 路由：配置默认 off（off 时中间件照挂、selector 为 nil、不构造 JEV client，
	// auto 请求确定性 400）。shadow/on 态 ConfigFromEnv 已 fail-fast 全量校验含 JEV 配置。
	autoCfg, err := autoroute.ConfigFromEnv(os.Getenv)
	if err != nil {
		log.Error("parse auto route config", "err", err)
		os.Exit(1)
	}
	var autoSelector *autoroute.Selector
	if autoCfg.Mode != autoroute.ModeOff {
		jevClient, err := jev.NewEvaluationClient(autoCfg.JEVEndpoint, autoCfg.JEVAPIKey, autoCfg.JEVModel, jev.ProxyTransport())
		if err != nil {
			log.Error("connect jev", "err", err)
			os.Exit(1)
		}
		autoSelector = autoroute.NewSelector(autoCfg, jevClient)
	}
	// auto 决策导出 Langfuse：观测环境变量启用且 auto 非 off 时构造 observer，
	// 每次 auto 决策写 auto.route span（对话状态经既有裁剪/脱敏）；未配置则为 nil。
	var autoRecorder middleware.AutoRouteRecorder
	if lfCfg, lfErr := observability.ConfigFromEnv(os.Getenv); lfErr != nil {
		log.Error("parse langfuse config", "err", lfErr)
		os.Exit(1)
	} else if lfCfg.Enabled && autoCfg.Mode != autoroute.ModeOff {
		observer, obsErr := observability.New(context.Background(), lfCfg)
		if obsErr != nil {
			log.Error("init langfuse observer", "err", obsErr)
			os.Exit(1)
		}
		autoRecorder = observer
	}
	// route 探测与 handler 共用同一 router 客户端实例，只取 error；
	// NewAutoRouteProbe 把 router 的 (nil, nil)=无可用 provider 也映射为失败，触发降级。
	autoRouteMW := middleware.AutoRoute(autoCfg, autoSelector, middleware.NewAutoRouteProbe(rc), log, autoRecorder)

	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(middleware.BrowserSameOrigin())
	r.Use(metrics.GinMiddleware("gateway")) // M5 可观测
	r.GET("/metrics", gin.WrapH(metrics.Handler()))
	r.GET("/healthz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	v1 := r.Group("/v1")
	v1.Use(middleware.APIKey(bc))
	v1.Use(middleware.Idempotency())
	v1.Use(middleware.RateLimit(rdb, time.Minute, ratePerMin, rateBurst))
	v1.Use(autoRouteMW)
	v1.POST("/chat/completions", handler.Chat(bc, rc, log, 2*time.Minute, holdUnknown))
	v1.POST("/messages", handler.Native(bc, rc, log, "messages", holdUnknown))
	v1.POST("/responses", handler.Native(bc, rc, log, "responses", holdUnknown))
	v1.GET("/models", handler.OpenAIModels(billingAdminAddr, controlToken))
	// Codex 的 base_url 不带 /v1，直接请求 /responses。
	// Claude 的 ANTHROPIC_BASE_URL 带 /anthropic，再请求 /v1/messages。
	rootAPI := r.Group("/")
	rootAPI.Use(middleware.APIKey(bc))
	rootAPI.Use(middleware.Idempotency())
	rootAPI.Use(middleware.RateLimit(rdb, time.Minute, ratePerMin, rateBurst))
	rootAPI.Use(autoRouteMW)
	rootAPI.POST("/responses", handler.Native(bc, rc, log, "responses", holdUnknown))
	rootAPI.POST("/anthropic/v1/messages", handler.Native(bc, rc, log, "messages", holdUnknown))
	// DeepSeek 官网的 OpenAI 地址不带 /v1，客户端直接请求 /chat/completions。
	rootAPI.POST("/chat/completions", handler.Chat(bc, rc, log, 2*time.Minute, holdUnknown))
	rootAPI.GET("/models", handler.OpenAIModels(billingAdminAddr, controlToken))
	rootAPI.GET("/anthropic/v1/models", handler.OpenAIModels(billingAdminAddr, controlToken))

	// Keycloak-backed browser AI surface. Legacy /portal and /admin remain
	// separate contracts for existing API-key and admin-session clients.
	ai := r.Group("/api/ai")
	ai.Use(middleware.JWTAuth(verifier))
	ai.Use(middleware.RequireUserPrincipal())
	handler.RegisterAI(ai, billingAdminAddr, agentAddr, log)
	aiAdmin := ai.Group("/admin")
	aiAdmin.Use(middleware.RequirePlatformRole("platform-operator", "admin"))
	handler.RegisterAdmin(aiAdmin, billingAdminAddr, routerAddr, reconcilerAddr, agentAddr, log)
	handler.RegisterAdminChat(aiAdmin, agentAddr,
		config.Getenv("AGENT_INTERNAL_TOKEN", ""),
		uint64(config.GetenvInt64("ADMIN_DEFAULT_TENANT", 1)), log)
	handler.RegisterKnowledgeAdmin(aiAdmin, subagentsAddr, log)

	// Read-only analytics metrics for platform operators. query-api exposes
	// global catalogue projections, so the route requires a platform role.
	analytics := r.Group("/api/analytics")
	analytics.Use(middleware.JWTAuth(verifier))
	analytics.Use(middleware.RequireUserPrincipal())
	analytics.Use(middleware.RequirePlatformRole("platform-operator", "admin"))
	handler.RegisterAnalytics(analytics, queryAPIAddr, log)

	// Browser behavior events keep their own bearer verification in the collector.
	handler.RegisterEvents(r, collectorAddr, log)

	// Legacy portal APIs stay reachable for existing API-key and session clients.
	portal := r.Group("/portal")
	portal.Use(middleware.PortalSession(billingAdminAddr, bc, controlToken))
	handler.RegisterPortal(portal, billingAdminAddr, agentAddr, log)
	portal.POST("/completions", middleware.Idempotency(), middleware.RateLimit(rdb, time.Minute, ratePerMin, rateBurst), handler.Chat(bc, rc, log, 2*time.Minute, holdUnknown))
	portal.POST("/responses", middleware.Idempotency(), middleware.RateLimit(rdb, time.Minute, ratePerMin, rateBurst), handler.Native(bc, rc, log, "responses", holdUnknown))
	userAuth := r.Group("/auth")
	userAuth.Use(middleware.AuthRateLimit(rdb))
	handler.RegisterUserAuth(userAuth, billingAdminAddr, log)

	// /admin/auth/*：登录/初始化/登出/会话校验，不套登录中间件（登录前即可访问）。
	// billing 收尾签发 HttpOnly cookie，经 proxy 透传给浏览器。
	auth := r.Group("/admin/auth")
	auth.Use(middleware.AuthRateLimit(rdb))
	handler.RegisterAdminAuth(auth, billingAdminAddr, log)

	// /admin/*：面板数据接口，需登录态（cookie/token/admin-demo 兜底）。
	admin := r.Group("/admin")
	admin.Use(middleware.AdminSession(billingAdminAddr, adminToken, controlToken, log))
	handler.RegisterAdmin(admin, billingAdminAddr, routerAddr, reconcilerAddr, agentAddr, log)
	// 管理面板 AI 客服：管理员没有租户 key，由 gateway 换发内部凭证（含目标租户）给 agent。
	handler.RegisterAdminChat(admin, agentAddr,
		config.Getenv("AGENT_INTERNAL_TOKEN", ""),
		uint64(config.GetenvInt64("ADMIN_DEFAULT_TENANT", 1)), log)
	handler.RegisterKnowledgeAdmin(admin, subagentsAddr, log)

	log.Info("gateway listening", "port", port, "billing", billingAddr, "router", routerAddr)
	srv := &http.Server{Addr: config.ListenAddr(port), Handler: r}
	if err := srv.ListenAndServe(); err != nil {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}

type unavailableVerifier struct{}

func (unavailableVerifier) Verify(context.Context, string) (authcontext.Principal, error) {
	return authcontext.Principal{}, authcontext.ErrInvalidToken
}

// agent AI 客服第 6 服务入口：POST /chat（Bearer 租户 key）。
// 执行层不信任 LLM：tenant 只来自 billing ValidateAPIKey，工具操作走 billing admin 且租户作用域。
package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/frostloom/my-market/pkg/observability"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/pkg/a2a"
	"github.com/frostloom/my-market/pkg/config"
	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/pkg/gatewayclient"
	"github.com/frostloom/my-market/pkg/jev"
	"github.com/frostloom/my-market/pkg/logger"
	"github.com/frostloom/my-market/pkg/redisx"
	"github.com/frostloom/my-market/pkg/supportconfig"
	"github.com/frostloom/my-market/services/agent/agent"
	"github.com/frostloom/my-market/services/billing/store"
)

func main() {
	log := logger.New(config.Getenv("LOG_LEVEL", "info"))
	controlToken := controlplane.Require(log)

	port := config.Getenv("AGENT_PORT", "9105")
	llmBase := config.Getenv("AGENT_LLM_BASE_URL", "https://api.deepseek.com")
	llmKey := config.Getenv("AGENT_LLM_API_KEY", "")
	llmModel := config.Getenv("AGENT_LLM_MODEL", "deepseek-flash")
	billingAddr := config.Getenv("BILLING_ADDR", "127.0.0.1:9101")
	adminBase := config.Getenv("BILLING_ADMIN_ADDR", "http://127.0.0.1:9103")
	dsn := config.Getenv("MYSQL_DSN", "root:root@tcp(127.0.0.1:3307)/ai_gateway?charset=utf8mb4&parseTime=True&loc=Local")
	redisAddr := config.Getenv("REDIS_ADDR", "127.0.0.1:6381")
	redisPwd := config.Getenv("REDIS_PASSWORD", "")

	if llmKey == "" {
		log.Warn("AGENT_LLM_API_KEY 未配置：AI 客服可用但每次会话会返回明确错误（请在 env 填入密钥）")
	}
	// 协议可由 AGENT_LLM_PROTOCOL 显式指定（openai | anthropic）；
	// 留空则按 base URL 自动推断（含 /anthropic 即 Anthropic Messages）。
	agent.SetProtocolFromEnv(func() string { return config.Getenv("AGENT_LLM_PROTOCOL", "") })
	// 输出预算：带 thinking 的模型推理也计入 max_tokens，给小了会「只有思考、没有输出」。
	agent.SetMaxTokensFromEnv(func() int { return int(config.GetenvInt64("AGENT_LLM_MAX_TOKENS", 0)) })
	// 调试：AGENT_LLM_DEBUG=1 时把发给上游的请求体落盘（排查"卡住"用）
	if config.Getenv("AGENT_LLM_DEBUG", "") == "1" {
		agent.DebugDumpRequest = true
		dir := config.Getenv("AGENT_LLM_DEBUG_DIR", "logs/llm-dump")
		_ = os.MkdirAll(dir, 0o755)
		var seq int
		// 落**原始字节**：日志里的 %q 转义无法可靠还原（真实换行会与字符串
		// 字面量混淆），要原样重放诊断就必须存未转义的 body。
		agent.SetDebugDumpFile(func(raw []byte) {
			seq++
			p := filepath.Join(dir, fmt.Sprintf("req-%03d.json", seq))
			if err := os.WriteFile(p, raw, 0o644); err != nil {
				log.Error("dump request", "err", err)
			}
		})
		log.Warn("LLM debug dump enabled", "dir", dir)
	}
	// 预算撞顶重试的日志：区分「慢是因为多轮 loop」还是「反复撞顶重试」
	agent.SetBudgetLogger(func(attempt, budget int, spent time.Duration) {
		log.Warn("llm budget exhausted, retrying", "attempt", attempt, "budget", budget, "spent_ms", spent.Milliseconds())
	})
	// 每次 LLM 调用的日志（排查"卡住"用）
	agent.SetCallLogger(func(attempt, budget, msgs, tools int) {
		log.Info("llm call", "attempt", attempt, "budget", budget, "msgs", msgs, "tools", tools)
	})

	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Error)})
	if err != nil {
		log.Error("connect mysql", "err", err)
		os.Exit(1)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(20)
		sqlDB.SetMaxIdleConns(20)
		sqlDB.SetConnMaxLifetime(3 * time.Minute)
	}
	rdb := redisx.New(redisAddr, redisPwd)
	if err := redisx.Ping(context.Background(), rdb); err != nil {
		log.Error("connect redis", "err", err)
		os.Exit(1)
	}
	st := store.NewStore(db, rdb)

	bc, err := client.NewBilling(billingAddr, controlToken)
	if err != nil {
		log.Error("connect billing gRPC", "err", err)
		os.Exit(1)
	}
	defer bc.Close()

	tb := agent.NewToolbox(agent.NewAdminClient(adminBase))
	if err := configureKnowledge(tb, os.Getenv); err != nil {
		log.Error("invalid knowledge configuration", "err", err)
		os.Exit(1)
	}
	llm := agent.NewLLMClient(llmBase, llmKey, llmModel)
	h := agent.NewHandler(bc, tb, llm, st, rdb, log)
	h.SetOpenAuth(true)
	stopSubagents, err := configureSubagents(h, log, os.Getenv, controlToken)
	if err != nil {
		log.Error("invalid subagent configuration", "err", err)
		os.Exit(1)
	}
	defer stopSubagents()
	if issuer := strings.TrimSpace(config.Getenv("MARKET_OIDC_ISSUER", "")); issuer != "" {
		jwksURL := strings.TrimSpace(config.Getenv("MARKET_OIDC_JWKS_URI", ""))
		if jwksURL == "" {
			jwksURL = strings.TrimSuffix(issuer, "/") + "/protocol/openid-connect/certs"
		}
		audience := config.Getenv("MARKET_OIDC_AUDIENCE", "my-market-api")
		h.SetJWTAuth(authcontext.NewVerifier(issuer, audience, authcontext.NewJWKS(jwksURL)))
		log.Info("agent JWT verification enabled", "issuer", issuer, "audience", audience, "jwks", jwksURL)
	} else {
		log.Warn("MARKET_OIDC_ISSUER 未配置：agent 仅接受 API key 与内部管理路径")
	}
	if tradeURL := config.Getenv("COMMERCE_TRADE_URL", ""); tradeURL != "" {
		h.SetCommerceBaseURL(tradeURL)
		// Replicas share the confirmation secret so a preview issued by one
		// instance can be confirmed once on another. An explicit
		// AGENT_CONFIRMATION_SECRET takes precedence; otherwise derive one from
		// the control-plane token every service already shares.
		confirmationSecret := strings.TrimSpace(config.Getenv("AGENT_CONFIRMATION_SECRET", ""))
		if confirmationSecret != "" {
			h.SetCommerceConfirmationSecret([]byte(confirmationSecret))
		} else {
			derived := sha256.Sum256([]byte("agent-confirmation:" + controlToken))
			h.SetCommerceConfirmationSecret(derived[:])
		}
		log.Info("commerce tools enabled", "trade_url", tradeURL)
	} else {
		log.Info("COMMERCE_TRADE_URL 未配置：AI 客服的商城工具保持关闭")
	}
	routingMode := config.Getenv("AGENT_ROUTING_MODE", string(agent.RoutingJevSelective))
	fastPathEnabled := config.Getenv("JEV_FAST_PATH", "0") == "1"
	fastPathMin := config.GetenvFloat("JEV_FAST_PATH_MIN", 0.90)
	// Legacy flags remain available for historical runs. The primary selective
	// mode always enables read routing; model/hint never execute it.
	if err := configureRouting(h, routingMode, fastPathEnabled, fastPathMin); err != nil {
		log.Error("invalid routing configuration", "err", err)
		os.Exit(1)
	}
	log.Info("agent routing policy", "mode", h.RoutingMode(), "confidence_min", fastPathMin,
		"legacy_fast_path", fastPathEnabled)

	// JEV 只在非 model 路由模式下启用（端点/模型有默认值）。
	//
	// 以下安全/意图阈值仅用于显式 legacy；jev_hint 仅使用 intentMin。
	//	JEV_BLOCK_MIN  合法性低于此值 → 直接拦截，不调 LLM（默认 0.30）
	//	JEV_WARN_MIN   合法性低于此值 → 放行但警告 + 强制确认（默认 0.60）
	//	JEV_INTENT_MIN 意图置信度高于此值 → 注入意图预判提示（默认 0.75）
	//	JEV_GUARD_MIN  写操作执行前的二次守门阈值（默认 0.80）
	//
	// 未配置时显式记录模型回退，不把这类运行当作正常分流实验。
	jevKey := config.Getenv("JEV_API_KEY", "")
	if h.RoutingMode() == agent.RoutingModel {
		log.Info("model routing: JEV disabled regardless of configured API key")
	} else if jevKey != "" {
		jevEndpoint := config.Getenv("JEV_ENDPOINT", jev.DefaultEndpoint)
		jevModel := config.Getenv("JEV_MODEL", jev.DefaultModel)

		guardMin := config.GetenvFloat("JEV_GUARD_MIN", 0.8)
		blockMin := config.GetenvFloat("JEV_BLOCK_MIN", 0.30)
		warnMin := config.GetenvFloat("JEV_WARN_MIN", 0.60)
		intentMin := config.GetenvFloat("JEV_INTENT_MIN", 0.75)

		h.SetJev(jev.NewClient(jevEndpoint, jevKey, jevModel))
		h.SetJevThresholds(blockMin, warnMin, intentMin)
		h.SetJevGuardMin(guardMin)

		log.Info("jev engine enabled",
			"endpoint", jevEndpoint, "model", jevModel, "routing_mode", h.RoutingMode(),
			"block_min", blockMin, "warn_min", warnMin,
			"intent_min", intentMin, "guard_min", guardMin)
	} else {
		log.Warn("JEV 未配置（JEV_API_KEY）：回退模型；此运行不能作为正常 JEV 分流效果证据",
			"routing_mode", h.RoutingMode(), "fallback_reason", "judge_unconfigured")
	}

	// 管理面板代操作：gateway 校验管理员登录态后带内部共享密钥头转发；
	// 未配置 AGENT_INTERNAL_TOKEN 时该路径关闭（只有租户 key 能用客服）。
	if tok := config.Getenv("AGENT_INTERNAL_TOKEN", ""); tok != "" {
		h.SetAdminAccess(tok, uint64(config.GetenvInt64("ADMIN_DEFAULT_TENANT", 1)))
		log.Info("admin access enabled", "default_tenant", config.GetenvInt64("ADMIN_DEFAULT_TENANT", 1))
	} else {
		log.Warn("AGENT_INTERNAL_TOKEN 未配置：管理面板暂不能用 AI 客服（仅租户 key 可用）")
	}

	observer, observeErr := configureObservability(context.Background(), os.Getenv)
	if observeErr != nil {
		log.Warn("Langfuse disabled: invalid observability configuration")
	} else if observer != nil {
		h.SetObserver(observer)
		log.Info("Langfuse observability enabled", "content_capture", config.Getenv("AGENT_LANGFUSE_CAPTURE_CONTENT", "false"))
	}

	// /healthz 存活探针（网关 /admin/health 聚合用）；/metrics Prometheus（含 jev 决策指标）。
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"svc":"agent"}`))
	})
	metrics := promhttp.Handler()
	if observer != nil {
		metrics = promhttp.HandlerFor(prometheus.Gatherers{prometheus.DefaultGatherer, observer.Gatherer()}, promhttp.HandlerOpts{})
	}
	mux.Handle("/metrics", metrics)
	var settingsCipher *supportconfig.Cipher
	if raw := os.Getenv(supportconfig.MasterKeyEnv); raw != "" {
		settingsCipher, err = supportconfig.NewCipher(raw)
		if err != nil {
			log.Error("invalid customer service encryption configuration")
			os.Exit(1)
		}
	}
	mux.Handle("/", agent.NewDynamicHandler(h, st, settingsCipher))

	log.Info("agent service listening",
		"port", port, "model", llm.Model(), "protocol", llm.Protocol(),
		"llm_base", llmBase, "billing", billingAddr, "admin", adminBase)
	stopCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	server := &http.Server{Addr: config.ListenAddr(port), Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	served := make(chan error, 1)
	go func() { served <- server.ListenAndServe() }()
	var serveErr error
	select {
	case serveErr = <-served:
	case <-stopCtx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
		}
		cancel()
		serveErr = <-served
	}
	flushCtx, cancelFlush := context.WithTimeout(context.Background(), 5*time.Second)
	if err := observer.Shutdown(flushCtx); err != nil {
		log.Warn("Langfuse shutdown incomplete", "stats", observer.Stats())
	}
	cancelFlush()
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		log.Error("agent serve", "err", serveErr)
		os.Exit(1)
	}
}

func configureRouting(h *agent.Handler, mode string, fastPathEnabled bool, fastPathMin float64) error {
	// Select the requested mode before validating its threshold, because the
	// production constructor starts in selective mode, including for legacy runs.
	if err := h.SetRoutingMode(mode); err != nil {
		return err
	}
	return h.SetJevFastPath(fastPathEnabled || h.RoutingMode() == agent.RoutingJevSelective, fastPathMin)
}

func configureSubagents(h *agent.Handler, log *slog.Logger, get func(string) string, controlToken string) (stop func(), err error) {
	if log == nil {
		log = slog.Default()
	}
	enabledRaw := strings.TrimSpace(get("AGENT_A2A_ENABLED"))
	noop := func() {}
	switch enabledRaw {
	case "", "0":
		h.SetSubagents(false, nil)
		log.Info("subagents disabled", "enabled", false, "agents", 0, "skills", 0)
		return noop, nil
	case "1":
	default:
		return nil, errors.New("AGENT_A2A_ENABLED must be 0 or 1")
	}

	refreshInterval := 5 * time.Minute
	if raw := strings.TrimSpace(get("AGENT_SUBAGENTS_REFRESH_INTERVAL")); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			return nil, errors.New("AGENT_SUBAGENTS_REFRESH_INTERVAL must be a positive duration")
		}
		refreshInterval = parsed
	}
	secret := []byte(strings.TrimSpace(get("AGENT_A2A_SECRET")))
	if len(secret) == 0 {
		secret = a2a.DeriveSecret(controlToken)
	}
	registry := agent.NewSubagentRegistry(controlToken, secret)
	urls := make([]string, 0)
	for _, part := range strings.Split(get("AGENT_SUBAGENTS"), ",") {
		if baseURL := strings.TrimSpace(part); baseURL != "" {
			urls = append(urls, baseURL)
		}
	}
	syncErr := registry.Sync(context.Background(), urls)
	if syncErr != nil {
		log.Error("register subagents failed", "err", syncErr)
	}
	h.SetSubagents(true, registry)
	log.Info("subagents enabled", "enabled", true, "agents", registry.AgentCount(), "skills", registry.SkillCount())

	stopCh := make(chan struct{})
	var once sync.Once
	go func() {
		ticker := time.NewTicker(refreshInterval)
		defer ticker.Stop()
		lastSyncErr := ""
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				syncErr := registry.Sync(context.Background(), urls)
				if syncErr == nil {
					lastSyncErr = ""
					continue
				}
				if errText := syncErr.Error(); errText != lastSyncErr {
					lastSyncErr = errText
					log.Error("sync subagents failed", "err", syncErr)
				}
			}
		}
	}()
	return func() { once.Do(func() { close(stopCh) }) }, nil
}

func configureObservability(ctx context.Context, get func(string) string) (*observability.Observer, error) {
	cfg, err := observability.ConfigFromEnv(get)
	if err != nil {
		return nil, err
	}
	return observability.New(ctx, cfg)
}

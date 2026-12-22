// subagents 子 Agent 进程入口：/a2a/knowledge、/a2a/commerce（JSON-RPC 2.0）与 /healthz。
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/frostloom/my-market/pkg/a2a"
	"github.com/frostloom/my-market/pkg/config"
	"github.com/frostloom/my-market/pkg/logger"
	"github.com/frostloom/my-market/pkg/redisx"
	"github.com/frostloom/my-market/services/agent/agent"
	corpus "github.com/frostloom/my-market/services/agent/internal/knowledge"
	"github.com/frostloom/my-market/services/agent/subagents"
	"github.com/frostloom/my-market/services/agent/subagents/actionstate"
	billingagent "github.com/frostloom/my-market/services/agent/subagents/billing"
	commerceagent "github.com/frostloom/my-market/services/agent/subagents/commerce"
	"github.com/frostloom/my-market/services/agent/subagents/knowledge"
	"github.com/frostloom/my-market/services/billing/store"
)

const answerSystemPrompt = "只依据给定资料回答，不编造；资料不足说明无法核实"

type subagentsConfig struct {
	port               string
	publicURL          string
	commercePublicURL  string
	commerceTradeURL   string
	billingPublicURL   string
	billingAdminURL    string
	controlToken       string
	secret             []byte
	confirmationSecret []byte
	dsn                string
	redisAddr          string
	redisPassword      string
	knowledgeDir       string
	llmBaseURL         string
	llmAPIKey          string
	llmModel           string
	corpus             *corpus.Corpus
	knowledgeStore     knowledge.DocumentStore
	roles              map[string]bool
}

func loadConfig(get func(string) string) (subagentsConfig, error) {
	var cfg subagentsConfig
	controlToken := strings.TrimSpace(get("CONTROL_PLANE_TOKEN"))
	if controlToken == "" {
		return cfg, errors.New("CONTROL_PLANE_TOKEN is required")
	}
	enabled := strings.TrimSpace(get("AGENT_KNOWLEDGE_ENABLED"))
	if enabled != "" && enabled != "0" && enabled != "1" {
		return cfg, errors.New("AGENT_KNOWLEDGE_ENABLED must be 0 or 1")
	}
	if enabled == "0" {
		return cfg, errors.New("knowledge subagent requires AGENT_KNOWLEDGE_ENABLED=1")
	}
	dir := strings.TrimSpace(get("AGENT_KNOWLEDGE_DIR"))
	if dir == "" {
		dir = "knowledge/platform"
	}
	loaded, err := corpus.Load(os.DirFS(dir))
	if err != nil {
		return cfg, fmt.Errorf("load platform knowledge: %w", err)
	}
	secret := []byte(strings.TrimSpace(get("AGENT_A2A_SECRET")))
	if len(secret) == 0 {
		secret = a2a.DeriveSecret(controlToken)
	}
	confirmationSecret := []byte(strings.TrimSpace(get("AGENT_CONFIRMATION_SECRET")))
	if len(confirmationSecret) == 0 {
		derived := sha256.Sum256([]byte("agent-confirmation:" + controlToken))
		confirmationSecret = derived[:]
	}
	rolesRaw := valueOr(get, "SUBAGENTS_ROLES", "knowledge,commerce,billing")
	roles := map[string]bool{}
	for _, part := range strings.Split(rolesRaw, ",") {
		role := strings.TrimSpace(part)
		if role == "" {
			continue
		}
		if role != "knowledge" && role != "commerce" && role != "billing" {
			return cfg, fmt.Errorf("unsupported SUBAGENTS_ROLES entry %q", role)
		}
		roles[role] = true
	}
	if len(roles) == 0 {
		return cfg, errors.New("SUBAGENTS_ROLES must name at least one role")
	}
	return subagentsConfig{
		port:               valueOr(get, "SUBAGENTS_PORT", "9106"),
		publicURL:          valueOr(get, "SUBAGENTS_PUBLIC_URL", "http://127.0.0.1:9106/a2a/knowledge"),
		commercePublicURL:  valueOr(get, "SUBAGENTS_COMMERCE_PUBLIC_URL", "http://127.0.0.1:9106/a2a/commerce"),
		commerceTradeURL:   strings.TrimSpace(get("COMMERCE_TRADE_URL")),
		billingPublicURL:   valueOr(get, "SUBAGENTS_BILLING_PUBLIC_URL", "http://127.0.0.1:9106/a2a/billing"),
		billingAdminURL:    strings.TrimSpace(get("BILLING_ADMIN_ADDR")),
		controlToken:       controlToken,
		secret:             secret,
		confirmationSecret: confirmationSecret,
		dsn:                valueOr(get, "MYSQL_DSN", "root:root@tcp(127.0.0.1:3307)/ai_gateway?charset=utf8mb4&parseTime=True&loc=Local"),
		redisAddr:          valueOr(get, "REDIS_ADDR", "127.0.0.1:6381"),
		redisPassword:      get("REDIS_PASSWORD"),
		knowledgeDir:       dir,
		llmBaseURL:         valueOr(get, "AGENT_LLM_BASE_URL", "https://api.deepseek.com"),
		llmAPIKey:          get("AGENT_LLM_API_KEY"),
		llmModel:           valueOr(get, "AGENT_LLM_MODEL", "deepseek-flash"),
		corpus:             loaded,
		roles:              roles,
	}, nil
}

func roleEnabled(cfg subagentsConfig, role string) bool {
	if len(cfg.roles) == 0 {
		return true
	}
	return cfg.roles[role]
}

func valueOr(get func(string) string, key, def string) string {
	if v := strings.TrimSpace(get(key)); v != "" {
		return v
	}
	return def
}

func newSubagentsHandler(cfg subagentsConfig, taskStore a2a.TaskStore, answerer knowledge.Answerer, commerceOpts []commerceagent.Option, billingOpts []billingagent.Option) (http.Handler, error) {
	svc := knowledge.NewService(cfg.corpus, answerer)
	if roleEnabled(cfg, "knowledge") && cfg.knowledgeStore != nil {
		storeRef := cfg.knowledgeStore
		svc.SetRuntimeDocuments(func(ctx context.Context) ([]corpus.Document, error) {
			return knowledge.RuntimeDocuments(ctx, storeRef)
		})
	}
	server, err := a2a.NewServer(knowledge.AgentID, svc.Card(cfg.publicURL), taskStore, cfg.controlToken, cfg.secret, map[string]a2a.SkillHandler{
		knowledge.SkillAnswer: svc.Handle,
	})
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"svc":"subagents"}`))
	})
	if roleEnabled(cfg, "knowledge") && cfg.knowledgeStore != nil {
		knowledge.RegisterAdmin(mux, cfg.knowledgeStore, cfg.controlToken)
	}
	a2aHandler := server.Handler()
	if roleEnabled(cfg, "knowledge") {
		mux.Handle("/a2a/knowledge", a2aHandler)
		mux.Handle("/a2a/knowledge/", a2aHandler)
	}
	if roleEnabled(cfg, "commerce") && cfg.commerceTradeURL != "" {
		opts := append([]commerceagent.Option{commerceagent.WithConfirmationSecret(cfg.confirmationSecret)}, commerceOpts...)
		commerceSvc, err := commerceagent.NewServiceWithOptions(cfg.commerceTradeURL, opts...)
		if err != nil {
			return nil, err
		}
		commerceServer, err := a2a.NewServer(
			commerceagent.AgentID,
			commerceSvc.Card(cfg.commercePublicURL),
			taskStore,
			cfg.controlToken,
			cfg.secret,
			map[string]a2a.SkillHandler{
				commerceagent.SkillSearchProducts:   commerceSvc.HandleSearch,
				commerceagent.SkillCompareProducts:  commerceSvc.HandleCompare,
				commerceagent.SkillGetOrder:         commerceSvc.HandleOrder,
				commerceagent.SkillGetAfterSale:     commerceSvc.HandleAfterSale,
				commerceagent.SkillGetCoupons:       commerceSvc.HandleCoupons,
				commerceagent.SkillAddToCart:        commerceSvc.HandleAddToCart,
				commerceagent.SkillBatchAddToCart:   commerceSvc.HandleBatchAddToCart,
				commerceagent.SkillRequestAfterSale: commerceSvc.HandleRequestAfterSale,
			},
		)
		if err != nil {
			return nil, err
		}
		commerceServer.SetActionHandler(commerceSvc.HandleActionDecision)
		commerceHandler := commerceServer.Handler()
		mux.Handle("/a2a/commerce", commerceHandler)
		mux.Handle("/a2a/commerce/", commerceHandler)
	}
	if roleEnabled(cfg, "billing") && cfg.billingAdminURL != "" {
		opts := append([]billingagent.Option{billingagent.WithControlToken(cfg.controlToken)}, billingOpts...)
		billingSvc, err := billingagent.NewServiceWithOptions(cfg.billingAdminURL, opts...)
		if err != nil {
			return nil, err
		}
		billingServer, err := a2a.NewServer(
			billingagent.AgentID,
			billingSvc.Card(cfg.billingPublicURL),
			taskStore,
			cfg.controlToken,
			cfg.secret,
			billingSvc.SkillHandlers(),
		)
		if err != nil {
			return nil, err
		}
		billingServer.SetActionHandler(billingSvc.HandleActionDecision)
		billingHandler := billingServer.Handler()
		mux.Handle("/a2a/billing", billingHandler)
		mux.Handle("/a2a/billing/", billingHandler)
	}
	return mux, nil
}

type llmAnswerer struct {
	llm *agent.LLMClient
}

func (a *llmAnswerer) Answer(ctx context.Context, query string, hits []corpus.Hit, channel string) (string, error) {
	if a == nil || a.llm == nil {
		return "", errors.New("LLM 客户端未配置")
	}
	hitsJSON, err := json.Marshal(hits)
	if err != nil {
		return "", fmt.Errorf("encode knowledge hits: %w", err)
	}
	msg, err := a.llm.Chat(ctx, []agent.Message{
		{Role: "system", Content: answerSystemPrompt},
		{Role: "user", Content: fmt.Sprintf("问题：%s\n资料：%s", query, hitsJSON)},
	}, nil)
	if err != nil {
		return "", err
	}
	if msg == nil {
		return "", errors.New("知识回答为空")
	}
	return msg.Content, nil
}

type storeActionEventRecorder struct {
	st      *store.Store
	agentID string
}

func (r storeActionEventRecorder) RecordActionEvent(ctx context.Context, ev actionstate.Event) error {
	if r.st == nil {
		return nil
	}
	detail, err := json.Marshal(ev.Detail)
	if err != nil {
		return err
	}
	agentID := r.agentID
	if agentID == "" {
		agentID = commerceagent.AgentID
	}
	return r.st.AppendAgentActionEvent(ctx, store.AgentActionEventRecord{
		EventType:      ev.EventType,
		SessionID:      ev.SessionID,
		TaskID:         ev.TaskID,
		ActionID:       ev.ActionID,
		AgentID:        agentID,
		Skill:          ev.Skill,
		ActorSubjectID: ev.ActorSubjectID,
		WorkspaceID:    ev.WorkspaceID,
		State:          ev.State,
		DetailJSON:     string(detail),
		CreatedAt:      ev.CreatedAt,
	})
}

func main() {
	log := logger.New(config.Getenv("LOG_LEVEL", "info"))
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		log.Error("invalid configuration", "err", err)
		os.Exit(1)
	}
	if strings.TrimSpace(cfg.llmAPIKey) == "" {
		log.Warn("AGENT_LLM_API_KEY 未配置：知识子 Agent 可用但命中后无法生成回答（请在 env 填入密钥）")
	}
	agent.SetProtocolFromEnv(func() string { return config.Getenv("AGENT_LLM_PROTOCOL", "") })
	agent.SetMaxTokensFromEnv(func() int { return int(config.GetenvInt64("AGENT_LLM_MAX_TOKENS", 0)) })

	db, err := gorm.Open(mysql.Open(cfg.dsn), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Error)})
	if err != nil {
		log.Error("connect mysql", "err", err)
		os.Exit(1)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(20)
		sqlDB.SetMaxIdleConns(20)
		sqlDB.SetConnMaxLifetime(3 * time.Minute)
	}
	rdb := redisx.New(cfg.redisAddr, cfg.redisPassword)
	if err := redisx.Ping(context.Background(), rdb); err != nil {
		log.Error("connect redis", "err", err)
		os.Exit(1)
	}
	st := store.NewStore(db, rdb)
	if err := st.AutoMigrateAgentTasks(); err != nil {
		log.Error("migrate agent tasks", "err", err)
		os.Exit(1)
	}
	if err := st.AutoMigrateKnowledgeDocuments(); err != nil {
		log.Error("migrate knowledge documents", "err", err)
		os.Exit(1)
	}
	cfg.knowledgeStore = st
	llm := agent.NewLLMClient(cfg.llmBaseURL, cfg.llmAPIKey, cfg.llmModel)
	handler, err := newSubagentsHandler(cfg, subagents.NewTaskStore(st), &llmAnswerer{llm: llm},
		[]commerceagent.Option{
			commerceagent.WithTokenUsage(agent.NewRedisTokenUsage(rdb)),
			commerceagent.WithActionStore(commerceagent.NewRedisActionStore(rdb)),
			commerceagent.WithEventRecorder(storeActionEventRecorder{st: st, agentID: commerceagent.AgentID}),
		},
		[]billingagent.Option{
			billingagent.WithActionStore(billingagent.NewRedisActionStore(rdb)),
			billingagent.WithEventRecorder(storeActionEventRecorder{st: st, agentID: billingagent.AgentID}),
		},
	)
	if err != nil {
		log.Error("build subagents handler", "err", err)
		os.Exit(1)
	}

	if cfg.commerceTradeURL == "" {
		log.Warn("COMMERCE_TRADE_URL 未配置：商城子 Agent 未挂载")
	}
	if cfg.billingAdminURL == "" {
		log.Warn("BILLING_ADMIN_ADDR 未配置：计费子 Agent 未挂载")
	}
	log.Info("subagents service listening",
		"port", cfg.port, "public_url", cfg.publicURL,
		"commerce_public_url", cfg.commercePublicURL, "commerce_enabled", cfg.commerceTradeURL != "",
		"billing_public_url", cfg.billingPublicURL, "billing_enabled", cfg.billingAdminURL != "",
		"llm_base", cfg.llmBaseURL, "model", cfg.llmModel)
	stopCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	server := &http.Server{Addr: config.ListenAddr(cfg.port), Handler: handler, ReadHeaderTimeout: 5 * time.Second}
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
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		log.Error("subagents serve", "err", serveErr)
		os.Exit(1)
	}
}

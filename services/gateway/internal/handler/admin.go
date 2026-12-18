// Package handler gateway 的 OpenAI 兼容 HTTP 处理。
// admin.go：面板聚合路由（/admin/*）——把 billing/router 的观测端点聚成一个入口，
// 鉴权由 middleware.AdminToken 把关，浏览器只有一个 origin，无 CORS 问题。
package handler

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/pkg/controlplane"
)

// adminHTTP 面板聚合转发共用 client（复用连接池，别每请求新建）。
var adminHTTP = &http.Client{Timeout: 5 * time.Second}
var discoveryHTTP = &http.Client{Timeout: 20 * time.Second}

// controlToken 是 gateway 访问 billing admin 时附带的控制面令牌。
var controlToken string

// SetControlToken 由 gateway 启动时注入。proxy 转发到 billing admin 时带上。
func SetControlToken(token string) { controlToken = token }

// RegisterAdmin 注册面板聚合路由。
//
//	billingAdminBase = http://127.0.0.1:9103（billing 观测端点）
//	routerBase      = http://127.0.0.1:9102（router 观测端点）
//	reconcilerBase  = http://127.0.0.1:9106（对账观测端点）
//	agentBase       = http://127.0.0.1:9105（AI 客服观测端点）
//
// RegisterAdminAuth 注册面板管理员认证（登录/初始化/登出/会话校验）转发。
// 这些路由不套 AdminSession 中间件（登录前即可访问），由 billing 收尾签发 cookie。
func RegisterAdminAuth(g *gin.RouterGroup, billingAdminBase string, log *slog.Logger) {
	g.GET("/initialized", func(c *gin.Context) {
		proxyJSON(c, billingAdminBase+"/admin/auth/initialized", log)
	})
	g.POST("/setup", func(c *gin.Context) {
		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10))
		if err != nil {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "请求体超过 64 KiB"})
			return
		}
		proxy(c, http.MethodPost, billingAdminBase+"/admin/auth/setup", body, log)
	})
	g.POST("/login", func(c *gin.Context) {
		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10))
		if err != nil {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "请求体超过 64 KiB"})
			return
		}
		proxy(c, http.MethodPost, billingAdminBase+"/admin/auth/login", body, log)
	})
	g.POST("/logout", func(c *gin.Context) {
		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10))
		if err != nil {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "请求体超过 64 KiB"})
			return
		}
		proxy(c, http.MethodPost, billingAdminBase+"/admin/auth/logout", body, log)
	})
	g.GET("/me", func(c *gin.Context) {
		proxyJSON(c, billingAdminBase+"/admin/auth/me", log)
	})
}

func RegisterAdmin(g *gin.RouterGroup, billingAdminBase, routerBase, reconcilerBase, agentBase string, log *slog.Logger) {
	g.Use(func(c *gin.Context) { c.Header("Cache-Control", "no-store"); c.Next() })
	g.GET("/customer-service", func(c *gin.Context) {
		proxyJSON(c, billingAdminBase+"/admin/customer-service", log)
	})
	g.POST("/customer-service", func(c *gin.Context) {
		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10))
		if err != nil {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "请求内容过大"})
			return
		}
		proxy(c, http.MethodPost, billingAdminBase+"/admin/customer-service", body, log)
	})
	for path, target := range map[string]string{"/channels/discover": "/admin/providers/discover", "/models/import": "/admin/models/import"} {
		g.POST(path, func(c *gin.Context) {
			body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 128<<10))
			if err != nil {
				c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "请求内容过大"})
				return
			}
			proxyWithClient(c, http.MethodPost, billingAdminBase+target, body, log, discoveryHTTP)
		})
	}
	g.GET("/vouchers", func(c *gin.Context) { proxyJSON(c, billingAdminBase+"/admin/vouchers", log) })
	g.POST("/vouchers", func(c *gin.Context) {
		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
		if err != nil {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "请求过大"})
			return
		}
		proxy(c, http.MethodPost, billingAdminBase+"/admin/vouchers", body, log)
	})
	g.GET("/plans", func(c *gin.Context) { proxyJSON(c, billingAdminBase+"/admin/plans", log) })
	g.POST("/plans", func(c *gin.Context) {
		body, ok := readAdminBody(c, 64<<10)
		if !ok {
			return
		}
		proxy(c, http.MethodPost, billingAdminBase+"/admin/plans", body, log)
	})
	// 总览：租户余额/消耗 + 全局汇总（转 billing）
	g.GET("/overview", func(c *gin.Context) {
		proxyJSON(c, billingAdminBase+"/admin/overview", log)
	})
	// 账单列表：query 透传（tenant_id/status/limit/offset）
	g.GET("/bills", func(c *gin.Context) {
		proxyJSON(c, billingAdminBase+"/admin/bills?"+c.Request.URL.RawQuery, log)
	})
	// M7 只读观测：订阅 / 入账流水（跨租户管理视角，query 透传 tenant_id）
	g.GET("/subscription", func(c *gin.Context) {
		proxyJSON(c, billingAdminBase+"/admin/subscription?"+c.Request.URL.RawQuery, log)
	})
	g.GET("/topups", func(c *gin.Context) {
		proxyJSON(c, billingAdminBase+"/admin/topups?"+c.Request.URL.RawQuery, log)
	})
	g.GET("/recharge-orders", func(c *gin.Context) {
		proxyJSON(c, billingAdminBase+"/admin/recharge-orders?"+c.Request.URL.RawQuery, log)
	})
	// provider 全量 + 熔断状态（转 router；router 已合并 /breakers）
	g.GET("/providers", func(c *gin.Context) {
		proxyJSON(c, routerBase+"/providers", log)
	})

	// ---------- M10 渠道管理：上游接入 + 成本/毛利（转 billing /admin/providers） ----------
	// 与上面的 /providers（router 熔断视角）路径分离：GET 取渠道列表（含毛利），POST upsert 渠道。
	g.GET("/channels", func(c *gin.Context) {
		proxyJSON(c, billingAdminBase+"/admin/providers", log)
	})
	g.POST("/channels", func(c *gin.Context) {
		body, ok := readAdminBody(c, 64<<10)
		if !ok {
			return
		}
		proxy(c, http.MethodPost, billingAdminBase+"/admin/providers", body, log)
	})
	g.DELETE("/channels", func(c *gin.Context) {
		proxy(c, http.MethodDelete, billingAdminBase+"/admin/providers?"+c.Request.URL.RawQuery, nil, log)
	})

	// ---------- 商城：商品目录（卖方管理） ----------
	// GET 列表（query 透传 vendor/status）；POST 新增 SKU（body 透传）。
	g.Any("/models", func(c *gin.Context) {
		var body []byte
		if c.Request.Method == http.MethodPost {
			var ok bool
			body, ok = readAdminBody(c, 64<<10)
			if !ok {
				return
			}
		}
		target := billingAdminBase + "/admin/models"
		if c.Request.Method == http.MethodGet {
			target += "?" + c.Request.URL.RawQuery
		}
		proxy(c, c.Request.Method, target, body, log)
	})
	g.POST("/models/status", func(c *gin.Context) {
		body, ok := readAdminBody(c, 64<<10)
		if !ok {
			return
		}
		proxy(c, http.MethodPost, billingAdminBase+"/admin/models/status", body, log)
	})
	g.POST("/models/price", func(c *gin.Context) {
		body, ok := readAdminBody(c, 64<<10)
		if !ok {
			return
		}
		proxy(c, http.MethodPost, billingAdminBase+"/admin/models/price", body, log)
	})

	// ---------- 销售统计 / 对账 / 审计 / 租户观测 ----------
	g.GET("/sales", func(c *gin.Context) {
		proxyJSON(c, billingAdminBase+"/admin/sales?"+c.Request.URL.RawQuery, log)
	})
	g.GET("/audit", func(c *gin.Context) {
		proxyJSON(c, billingAdminBase+"/admin/audit?"+c.Request.URL.RawQuery, log)
	})
	g.GET("/agent-events", func(c *gin.Context) {
		proxyJSON(c, billingAdminBase+"/admin/agent-events?"+c.Request.URL.RawQuery, log)
	})
	g.GET("/agent-metrics", func(c *gin.Context) {
		proxyJSON(c, billingAdminBase+"/admin/agent-metrics?"+c.Request.URL.RawQuery, log)
	})
	g.GET("/reconcile-check", func(c *gin.Context) {
		proxyJSON(c, billingAdminBase+"/admin/reconcile-check", log)
	})
	g.GET("/me", func(c *gin.Context) {
		proxyJSON(c, billingAdminBase+"/admin/me?"+c.Request.URL.RawQuery, log)
	})
	g.GET("/consumption", func(c *gin.Context) {
		proxyJSON(c, billingAdminBase+"/admin/consumption?"+c.Request.URL.RawQuery, log)
	})

	// ---------- 服务健康聚合：billing / router / reconciler / agent ----------
	g.GET("/health", func(c *gin.Context) {
		endpoints := map[string]string{
			"billing":    billingAdminBase + "/healthz",
			"router":     routerBase + "/healthz",
			"reconciler": reconcilerBase + "/healthz",
			"agent":      agentBase + "/healthz",
		}
		results := make(map[string]any)
		allOK := true
		for name, target := range endpoints {
			resp, err := adminHTTP.Get(target)
			if err != nil || resp.StatusCode != http.StatusOK {
				results[name] = map[string]any{"ok": false, "error": "unreachable"}
				allOK = false
				continue
			}
			_ = resp.Body.Close()
			results[name] = map[string]any{"ok": true}
		}
		c.JSON(http.StatusOK, map[string]any{
			"ok": allOK, "services": results,
			"agent_model": strings.TrimSpace(os.Getenv("AGENT_LLM_MODEL")),
		})
	})
}

// RegisterAdminChat 管理面板 AI 客服代理：POST /admin/chat。
//
// 管理员没有租户 key，所以由 gateway（已过 AdminSession 中间件）把「已校验的管理员身份」
// 换成 agent 信任的内部凭证：X-Agent-Internal（共享密钥）+ X-Agent-Tenant（目标租户，
// 默认 ADMIN_DEFAULT_TENANT，可在 body 里带 tenant_id 切换视角）。
// agent 内部超时长：DeepSeek 多轮 tool loop 可能远超 5s。
func RegisterAdminChat(g *gin.RouterGroup, agentBase, internalToken string, defaultTenant uint64, log *slog.Logger) {
	g.POST("/chat", func(c *gin.Context) {
		proxyAdminAgent(c, http.MethodPost, agentBase+"/chat", internalToken, defaultTenant, log)
	})
	g.POST("/actions", func(c *gin.Context) {
		proxyAdminAgent(c, http.MethodPost, agentBase+"/actions"+querySuffix(c), internalToken, defaultTenant, log)
	})
	g.GET("/tasks", func(c *gin.Context) {
		proxyAdminAgent(c, http.MethodGet, agentBase+"/tasks"+querySuffix(c), internalToken, defaultTenant, log)
	})
}

func proxyAdminAgent(c *gin.Context, method, target, internalToken string, defaultTenant uint64, log *slog.Logger) {
	body, ok := readAdminBody(c, 64<<10)
	if !ok {
		return
	}
	// 目标租户：body.tenant_id > 查询参数 > 默认
	tenant := defaultTenant
	tenantSet := false
	if method == http.MethodPost {
		var probe struct {
			TenantID uint64 `json:"tenant_id"`
		}
		_ = json.Unmarshal(body, &probe)
		if probe.TenantID > 0 {
			tenant = probe.TenantID
			tenantSet = true
		}
	}
	if !tenantSet {
		if q := c.Query("tenant_id"); q != "" {
			if n, err := strconv.ParseUint(q, 10, 64); err == nil {
				tenant = n
			}
		}
	}

	req, err := http.NewRequestWithContext(c.Request.Context(), method, target, bytes.NewReader(body))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "build chat request failed"})
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if accept := c.GetHeader("Accept"); accept != "" {
		req.Header.Set("Accept", accept)
	}
	req.Header.Set("X-Agent-Internal", internalToken)
	req.Header.Set("X-Agent-Tenant", strconv.FormatUint(tenant, 10))
	if principal, ok := authcontext.PrincipalFrom(c.Request.Context()); ok && principal.SubjectID != "" {
		req.Header.Set("X-Agent-Subject", principal.SubjectID)
	}

	resp, err := chatHTTP.Do(req)
	if err != nil {
		log.Error("admin agent request", "target", target, "err", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "agent unreachable"})
		return
	}
	defer resp.Body.Close()
	writeAgentChatResponse(c, resp)
}

// readAdminBody bounds admin proxy request bodies and answers 413 on overflow.
func readAdminBody(c *gin.Context, max int64) ([]byte, bool) {
	if c.Request.Body == nil || c.Request.Body == http.NoBody {
		return nil, true
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, max))
	if err != nil {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request body too large"})
		return nil, false
	}
	return body, true
}

func proxyJSON(c *gin.Context, target string, log *slog.Logger) {
	proxy(c, http.MethodGet, target, nil, log)
}

func RegisterUserAuth(g *gin.RouterGroup, base string, log *slog.Logger) {
	g.GET("/me", func(c *gin.Context) { proxyJSON(c, base+"/auth/me", log) })
	for _, action := range []string{"register", "login", "unified-login", "logout"} {
		g.POST("/"+action, func(c *gin.Context) {
			body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
			if err != nil {
				c.JSON(400, gin.H{"error": "请求过大"})
				return
			}
			proxy(c, http.MethodPost, base+"/auth/"+action, body, log)
		})
	}
}

// proxy 转发到上游（billing/router 观测端点）。body 非空时为 POST + application/json。
func proxy(c *gin.Context, method, target string, body []byte, log *slog.Logger) {
	proxyWithClient(c, method, target, body, log, adminHTTP)
}

func proxyWithClient(c *gin.Context, method, target string, body []byte, log *slog.Logger, hc *http.Client) {
	if _, err := url.Parse(target); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "bad upstream url"})
		return
	}
	req, err := http.NewRequestWithContext(c.Request.Context(), method, target, bytes.NewReader(body))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "build upstream request failed"})
		return
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// 透传鉴权凭证到上游：/admin/auth/me、/logout 需要 billing 读到 HttpOnly cookie；
	// 脚本/curl 用 X-Admin-Token 头。两者都转发，避免上游误判未登录。
	if ck, err := c.Cookie("agw_admin"); err == nil && ck != "" {
		req.AddCookie(&http.Cookie{Name: "agw_admin", Value: ck})
	}
	if ck, err := c.Cookie("agw_user"); err == nil && ck != "" {
		req.AddCookie(&http.Cookie{Name: "agw_user", Value: ck})
	}
	if c.Request.TLS != nil || os.Getenv("AUTH_COOKIE_SECURE") == "1" {
		req.Header.Set("X-Forwarded-Proto", "https")
	}
	if strings.Contains(c.Request.URL.Path, "/auth/") {
		c.Header("Cache-Control", "no-store")
	}
	if h := c.GetHeader("X-Admin-Token"); h != "" {
		req.Header.Set("X-Admin-Token", h)
	}
	if controlToken != "" {
		req.Header.Set(controlplane.Header, controlToken)
	}
	resp, err := hc.Do(req)
	if err != nil {
		log.Error("admin proxy", "target", target, "err", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "upstream unreachable"})
		return
	}
	defer resp.Body.Close()
	// 透传 Set-Cookie（billing 登录/退出签发的 HttpOnly 会话 cookie 要交给浏览器）。
	for _, k := range []string{"Set-Cookie"} {
		for _, v := range resp.Header.Values(k) {
			c.Writer.Header().Add(k, v)
		}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		log.Error("admin proxy response", "target", target, "err", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "upstream unreachable"})
		return
	}
	c.Data(resp.StatusCode, "application/json", b)
}

// RegisterKnowledgeAdmin proxies runtime knowledge document management to
// the subagents process. The admin session and platform-role middleware guard
// the browser route; controlToken authenticates the gateway to subagents.
func RegisterKnowledgeAdmin(g *gin.RouterGroup, subagentsBase string, log *slog.Logger) {
	g.GET("/knowledge", func(c *gin.Context) {
		proxyJSON(c, subagentsBase+"/admin/knowledge", log)
	})
	g.POST("/knowledge", func(c *gin.Context) {
		body, ok := readAdminBody(c, 128<<10)
		if !ok {
			return
		}
		proxy(c, http.MethodPost, subagentsBase+"/admin/knowledge", body, log)
	})
	g.DELETE("/knowledge/:id", func(c *gin.Context) {
		id := c.Param("id")
		if !strings.HasPrefix(id, "KB-") {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid document id"})
			return
		}
		proxy(c, http.MethodDelete, subagentsBase+"/admin/knowledge/"+id, nil, log)
	})
}

package handler

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/pkg/controlplane"
)

// RegisterAI mounts the Keycloak-backed /api/ai/* browser surface. The route
// group has already verified the JWT and attached an authcontext.Principal.
// Billing admin receives the verified subject in X-Market-Subject, replacing
// any client-supplied header; workspace authorization stays in Billing.
func RegisterAI(g *gin.RouterGroup, billingAdminBase, agentBase string, log *slog.Logger) {
	g.Use(func(c *gin.Context) { c.Header("Cache-Control", "no-store"); c.Next() })

	g.GET("/me", func(c *gin.Context) {
		principal, ok := authcontext.PrincipalFrom(c.Request.Context())
		if !ok {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		roles := principal.PlatformRoles
		if roles == nil {
			roles = []string{}
		}
		c.JSON(http.StatusOK, gin.H{
			"subject_id":      principal.SubjectID,
			"platform_roles":  roles,
			"service_account": principal.ServiceAccount,
		})
	})

	// Workspace and billing self-service. Path and query are forwarded 1:1 to
	// Billing's /ai/* control-plane endpoints; the body never carries the actor.
	workspaceTarget := func(c *gin.Context) string {
		suffix := strings.TrimPrefix(c.Request.URL.Path, "/api/ai")
		return billingAdminBase + "/ai" + suffix
	}
	workspaceProxy := func(c *gin.Context) {
		body, err := readLimited(c, 64<<10)
		if err != nil {
			return
		}
		proxyBillingAI(c, c.Request.Method, workspaceTarget(c)+querySuffix(c), body, log, true)
	}
	g.Any("/workspaces", workspaceProxy)
	g.Any("/workspaces/:id/access", workspaceProxy)
	g.GET("/workspaces/:id/history", workspaceProxy)
	g.GET("/workspaces/:id/messages", workspaceProxy)
	g.Any("/workspaces/:id/overview", workspaceProxy)
	g.Any("/workspaces/:id/members", workspaceProxy)
	g.Any("/workspaces/:id/members/:subject", workspaceProxy)
	g.Any("/workspaces/:id/keys", workspaceProxy)
	g.Any("/workspaces/:id/keys/:keyID", workspaceProxy)
	g.Any("/workspaces/:id/keys/:keyID/status", workspaceProxy)
	g.Any("/workspaces/:id/usage", workspaceProxy)
	g.POST("/workspaces/:id/redeem", workspaceProxy)
	g.POST("/workspaces/:id/subscription/cancel", workspaceProxy)

	g.GET("/models", func(c *gin.Context) {
		proxyBillingAI(c, http.MethodGet, billingAdminBase+"/portal/models"+querySuffix(c), nil, log, false)
	})
	g.GET("/plans", func(c *gin.Context) {
		proxyBillingAI(c, http.MethodGet, billingAdminBase+"/admin/plans"+querySuffix(c), nil, log, false)
	})

	// Verified-subject chat. The original JWT is forwarded as Authorization so
	// the Agent verifies the same token locally; the workspace id is a candidate
	// selected by the URL and is confirmed against Billing membership by Agent.
	g.POST("/assistant/chat", func(c *gin.Context) {
		proxyAgentChat(c, agentBase, "", log)
	})
	g.POST("/assistant/actions", func(c *gin.Context) {
		proxyAgentRequest(c, http.MethodPost, agentBase+"/actions", "", log)
	})
	g.GET("/assistant/tasks", func(c *gin.Context) {
		proxyAgentRequest(c, http.MethodGet, agentBase+"/tasks"+querySuffix(c), "", log)
	})
	g.GET("/assistant/history", func(c *gin.Context) {
		proxyBillingAI(c, http.MethodGet, billingAdminBase+"/ai/assistant/history"+querySuffix(c), nil, log, true)
	})
	g.GET("/assistant/messages", func(c *gin.Context) {
		proxyBillingAI(c, http.MethodGet, billingAdminBase+"/ai/assistant/messages"+querySuffix(c), nil, log, true)
	})
	g.POST("/workspaces/:id/chat", func(c *gin.Context) {
		proxyAgentChat(c, agentBase, c.Param("id"), log)
	})
	g.POST("/workspaces/:id/actions", func(c *gin.Context) {
		proxyAgentRequest(c, http.MethodPost, agentBase+"/actions", c.Param("id"), log)
	})
	g.GET("/workspaces/:id/tasks", func(c *gin.Context) {
		proxyAgentRequest(c, http.MethodGet, agentBase+"/tasks"+querySuffix(c), c.Param("id"), log)
	})
}

func querySuffix(c *gin.Context) string {
	if c.Request.URL.RawQuery == "" {
		return ""
	}
	return "?" + c.Request.URL.RawQuery
}

func readLimited(c *gin.Context, max int64) ([]byte, error) {
	if c.Request.Body == nil || c.Request.Body == http.NoBody {
		return nil, nil
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, max))
	if err != nil {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request body too large"})
		return nil, err
	}
	if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodDelete || c.Request.Method == http.MethodHead {
		return nil, nil
	}
	return body, nil
}

// billingAIHTTP is a dedicated client for user-facing workspace and model
// calls, distinct from the 5s panel-aggregation adminHTTP client.
var billingAIHTTP = &http.Client{Timeout: 60 * time.Second}

func proxyBillingAI(c *gin.Context, method, target string, body []byte, log *slog.Logger, withSubject bool) {
	req, err := http.NewRequestWithContext(c.Request.Context(), method, target, bytes.NewReader(body))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "bad upstream request"})
		return
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if controlToken != "" {
		req.Header.Set(controlplane.Header, controlToken)
	}
	if withSubject {
		principal, ok := authcontext.PrincipalFrom(c.Request.Context())
		if !ok || principal.SubjectID == "" {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		req.Header.Set("X-Market-Subject", principal.SubjectID)
	}
	resp, err := billingAIHTTP.Do(req)
	if err != nil {
		log.Error("ai billing proxy", "target", target, "err", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "upstream unreachable"})
		return
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		log.Error("ai billing proxy response", "target", target, "err", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "upstream unreachable"})
		return
	}
	c.Data(resp.StatusCode, resp.Header.Get("Content-Type"), raw)
}

func proxyAgentChat(c *gin.Context, agentBase, workspaceID string, log *slog.Logger) {
	proxyAgentRequest(c, http.MethodPost, agentBase+"/chat", workspaceID, log)
}

func proxyAgentRequest(c *gin.Context, method, target, workspaceID string, log *slog.Logger) {
	body, err := readLimited(c, 64<<10)
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(c.Request.Context(), method, target, bytes.NewReader(body))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "build agent request failed"})
		return
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", c.GetHeader("Authorization"))
	if accept := c.GetHeader("Accept"); accept != "" {
		req.Header.Set("Accept", accept)
	}
	if buyer := c.GetHeader("X-Buyer-Authorization"); buyer != "" {
		req.Header.Set("X-Buyer-Authorization", buyer)
	}
	if workspaceID != "" {
		req.Header.Set("X-Agent-Workspace-ID", workspaceID)
	}
	resp, err := chatHTTP.Do(req)
	if err != nil {
		log.Error("ai agent request", "target", target, "err", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "agent unreachable"})
		return
	}
	defer resp.Body.Close()
	writeAgentChatResponse(c, resp)
}

// writeAgentChatResponse forwards SSE chunks as they arrive and keeps JSON
// responses buffered as before.
func writeAgentChatResponse(c *gin.Context, resp *http.Response) {
	contentType := resp.Header.Get("Content-Type")
	if strings.HasPrefix(strings.ToLower(contentType), "text/event-stream") {
		c.Header("Content-Type", contentType)
		c.Header("Cache-Control", "no-store")
		c.Header("X-Accel-Buffering", "no")
		c.Status(resp.StatusCode)
		c.Writer.Flush()
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			if n > 0 {
				if _, writeErr := c.Writer.Write(buf[:n]); writeErr != nil {
					return
				}
				c.Writer.Flush()
			}
			if err != nil {
				return
			}
		}
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "agent unreachable"})
		return
	}
	c.Data(resp.StatusCode, contentType, raw)
}

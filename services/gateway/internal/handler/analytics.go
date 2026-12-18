package handler

import (
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// RegisterAnalytics mounts the authenticated read-only metric surface. The
// route group has already verified the JWT and restricted the caller to a
// platform role; query-api only resolves names in its approved catalogue.
func RegisterAnalytics(g *gin.RouterGroup, queryBase string, log *slog.Logger) {
	g.Use(func(c *gin.Context) { c.Header("Cache-Control", "no-store"); c.Next() })

	g.GET("/metrics/:metric", func(c *gin.Context) {
		target := strings.TrimSuffix(queryBase, "/") + "/v1/metrics/" + url.PathEscape(c.Param("metric")) + querySuffix(c)
		proxyAnalytics(c, target, log)
	})

	// Metric definitions carry no request parameters beyond the catalogue.
	g.GET("/catalog", func(c *gin.Context) {
		target := strings.TrimSuffix(queryBase, "/") + "/v1/metrics"
		proxyAnalytics(c, target, log)
	})
}

func proxyAnalytics(c *gin.Context, target string, log *slog.Logger) {
	req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, target, nil)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "bad upstream request"})
		return
	}
	resp, err := analyticsHTTP.Do(req)
	if err != nil {
		log.Error("analytics query proxy", "target", target, "err", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "analytics unreachable"})
		return
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		log.Error("analytics query proxy response", "target", target, "err", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "analytics unreachable"})
		return
	}
	c.Data(resp.StatusCode, resp.Header.Get("Content-Type"), raw)
}

var analyticsHTTP = &http.Client{Timeout: 30 * time.Second}

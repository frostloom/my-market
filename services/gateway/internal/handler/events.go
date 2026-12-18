package handler

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// RegisterEvents exposes the behavior collector through the browser's
// same-origin gateway. The collector remains the authority on the caller's
// identity: it verifies the bearer token itself, so this proxy forwards that
// header unchanged instead of trusting a second gateway-side check.
func RegisterEvents(router *gin.Engine, collectorBase string, log *slog.Logger) {
	router.POST("/api/events", func(c *gin.Context) {
		body, err := io.ReadAll(io.LimitReader(c.Request.Body, maxBehaviorBatchBytes+1))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "unreadable behavior batch"})
			return
		}
		if len(body) > maxBehaviorBatchBytes {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "behavior batch exceeds 1 MiB"})
			return
		}
		target := strings.TrimSuffix(collectorBase, "/") + "/v1/events:batch"
		req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodPost,
			target, bytes.NewReader(body))
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "bad upstream request"})
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if auth := c.GetHeader("Authorization"); auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := eventsHTTP.Do(req)
		if err != nil {
			log.Error("behavior collector proxy", "target", target, "err", err)
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "behavior collector unreachable"})
			return
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			log.Error("behavior collector proxy response", "target", target, "err", err)
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "behavior collector unreachable"})
			return
		}
		c.Data(resp.StatusCode, resp.Header.Get("Content-Type"), raw)
	})
}

const maxBehaviorBatchBytes = 1 << 20

var eventsHTTP = &http.Client{Timeout: 15 * time.Second}

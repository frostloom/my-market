// Package middleware gateway 中间件：API Key 鉴权 · 租户限流 · 幂等键 · 面板 admin 鉴权。
package middleware

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/pkg/controlplane"
)

// AdminSession 校验面板 admin 请求的登录态（HttpOnly cookie agw_admin，newapi 式登录）。
//
// 优先级：cookie（浏览器登录后的 HttpOnly）→ X-Admin-Token 头（脚本/curl 传已拿到的 token，
// 未来可去掉）→ ADMIN_TOKEN 环境变量兜底（仅本机演示；前端不使用）。
// 有 token 时转发到 billing /admin/auth/me 校验，401 则引导前端跳登录页。
func AdminSession(billingAdminBase, svcToken, controlToken string, log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		tok := requestToken(c)
		if tok == "" {
			abortAdmin(c, http.StatusUnauthorized, "unauthorized")
			return
		}
		// 与 env 固定值相等 → 直接放行（本机 curl 演示；正式环境 svcToken 置空即关闭）。
		// 恒时比较（controlplane.Valid 同款）：逐字节 == 会向探测方泄漏匹配进度。
		if controlplane.Valid(tok, svcToken) {
			c.Next()
			return
		}
		verdict := verifySession(billingAdminBase+"/admin/auth/me", tok, controlToken)
		if verdict == sessionUnavailable {
			abortAdmin(c, http.StatusServiceUnavailable, "authentication unavailable")
			return
		}
		if verdict != sessionValid {
			abortAdmin(c, http.StatusUnauthorized, "session invalid")
			return
		}
		c.Next()
	}
}

// requestToken 从 cookie 或 X-Admin-Token 头取 token。
func requestToken(c *gin.Context) string {
	if ck, err := c.Cookie("agw_admin"); err == nil && ck != "" {
		return ck
	}
	return c.GetHeader("X-Admin-Token")
}

type sessionVerdict int

const (
	sessionRejected sessionVerdict = iota
	sessionValid
	sessionUnavailable
)

// verifySession 调 billing /admin/auth/me 校验 token。401/403 视为会话无效，
// 5xx 或网络错误视为鉴权依赖不可用，避免把暂时故障当成会话过期。
func verifySession(target, token, controlToken string) sessionVerdict {
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return sessionUnavailable
	}
	req.Header.Set("X-Admin-Token", token)
	if controlToken != "" {
		req.Header.Set(controlplane.Header, controlToken)
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return sessionUnavailable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return sessionValid
	case http.StatusUnauthorized, http.StatusForbidden:
		return sessionRejected
	default:
		return sessionUnavailable
	}
}

// abortAdmin 与 apikey.go 的 abort 格式不同：面板前端读 d.error（字符串），
// 这里保持 {error:"..."}；apikey 中间件用 {error:{message,type}}（OpenAI 风格）。
func abortAdmin(c *gin.Context, code int, msg string) {
	c.AbortWithStatusJSON(code, gin.H{"error": msg})
}

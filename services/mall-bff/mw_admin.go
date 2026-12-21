package main

// Task8 admin session + CSRF middleware.
//
// Every /api/v1/admin/* request re-validates the real admin session against
// billing GET /admin/auth/me (no permission cache, no 30s user-session cache, and
// the machine CONTROL_PLANE_TOKEN is never accepted as a human admin identity).
//
// Credentials are exactly one of:
//   - Cookie agw_admin=<session>            (browser)
//   - X-Admin-Token: <session>              (script/curl)
//
// Duplicate cookies, duplicate headers, or a mixed cookie+header are rejected
// before any upstream call. Cookie mutations additionally require a single
// Origin equal to the configured MALL_ADMIN_ORIGIN and a single X-CSRF-Token
// bound to the session: hex(HMAC-SHA256(secret, "mall-admin-csrf:"+session)).

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/pkg/mallerr"
)

const (
	adminCookieName   = "agw_admin"
	adminTokenHeader  = "X-Admin-Token"
	adminCSRFHeader   = "X-CSRF-Token"
	adminOriginHeader = "Origin"
	adminMePath       = "/admin/auth/me"
	adminCSRFPath     = "/api/v1/admin/csrf"
	adminCSRFPrefix   = "mall-admin-csrf:"
	adminHTTPTimeout  = 5 * time.Second
	adminMaxBody      = 16 << 10
	adminCSRFMinBytes = 32
)

// gin context keys for the verified admin identity.
const (
	ctxKeyAdminUser uint8 = 40 + iota
	ctxKeyAdminToken
	ctxKeyAdminMethod
)

// adminIdentity is the upstream-verified administrator. Only username is trusted;
// any body-supplied operator/tenant/admin/stop_at is rejected by the handlers.
type adminIdentity struct {
	Username string
}

// adminAuth is the admin identity + CSRF dependency bundle. A zero/invalid config
// leaves enabled=false so legacy BFF startup is unaffected and every admin route
// returns a shaped 503.
type adminAuth struct {
	enabled    bool
	base       string
	origin     string
	csrfSecret []byte
	// controlToken is the private machine credential written on every outbound
	// /admin/auth/me call. It is a service-authentication header, never a human
	// administrator identity, and is never taken from a caller or returned.
	controlToken string
	hc           *http.Client
	disabledWhy  string
	// jwtVerifier verifies Keycloak browser tokens for the /api/v1/admin
	// surface. nil keeps the legacy admin session path and rejects JWT.
	jwtVerifier jwtTokenVerifier
}

// newAdminAuth validates the admin configuration. It never includes the secret in
// an error and never infers the origin from Forwarded/Host headers.
func newAdminAuth(origin string, csrfSecret []byte, billingAdminBase, controlToken string) *adminAuth {
	a := &adminAuth{hc: &http.Client{Timeout: adminHTTPTimeout}}
	origin = strings.TrimSpace(origin)
	base := strings.TrimSpace(billingAdminBase)
	if origin == "" || len(csrfSecret) < adminCSRFMinBytes || base == "" || !validInternalToken(controlToken) {
		a.disabledWhy = "管理接口未配置（需 MALL_ADMIN_ORIGIN、≥32 字节 MALL_ADMIN_CSRF_SECRET、BILLING_ADMIN_ADDR、CONTROL_PLANE_TOKEN）"
		return a
	}
	normalized, ok := normalizeAdminOrigin(origin)
	if !ok {
		a.disabledWhy = "MALL_ADMIN_ORIGIN 须为 scheme://host[:port]（无路径/query/fragment/userinfo）"
		return a
	}
	parsedBase, err := url.Parse(base)
	if err != nil || (parsedBase.Scheme != "http" && parsedBase.Scheme != "https") || parsedBase.Host == "" || parsedBase.Path != "" || parsedBase.RawQuery != "" || parsedBase.Fragment != "" || parsedBase.User != nil {
		a.disabledWhy = "BILLING_ADMIN_ADDR 须为 scheme://host[:port] 基址"
		return a
	}
	// Never redirect (a redirect could leak the session header to another host).
	a.hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	a.enabled = true
	a.origin = normalized
	a.base = strings.TrimRight(base, "/")
	a.csrfSecret = append([]byte(nil), csrfSecret...)
	a.controlToken = controlToken
	return a
}

// normalizeAdminOrigin accepts only scheme://host[:port]. HTTP is limited to
// loopback/internal service hosts (no arbitrary public plaintext origins).
func normalizeAdminOrigin(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil || u.Opaque != "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	host := strings.ToLower(u.Host)
	if scheme == "http" {
		hostname := strings.ToLower(u.Hostname())
		if !internalAdminHost(hostname) {
			return "", false
		}
	}
	return scheme + "://" + host, true
}

// internalAdminHost allows loopback and RFC1918/ULA service hosts for plaintext
// HTTP development; a public DNS name over http is refused.
func internalAdminHost(host string) bool {
	switch host {
	case "localhost", "127.0.0.1", "::1", "host.docker.internal":
		return true
	}
	if strings.HasPrefix(host, "10.") || strings.HasPrefix(host, "192.168.") || strings.HasPrefix(host, "127.") {
		return true
	}
	if strings.HasPrefix(host, "172.") {
		// 172.16.0.0/12
		parts := strings.Split(host, ".")
		if len(parts) >= 2 {
			second, err := strconv.Atoi(parts[1])
			if err == nil && second >= 16 && second <= 31 {
				return true
			}
		}
	}
	// Docker Compose service names are single-label internal hosts.
	return !strings.Contains(host, ".") && host != ""
}

// adminSessionToken extracts exactly one credential. Any duplicate cookie,
// duplicate header, or mixed cookie+header is ambiguous and rejected.
func adminSessionToken(r *http.Request) (token, source string, ok bool) {
	cookies := r.CookiesNamed(adminCookieName)
	headers := r.Header.Values(adminTokenHeader)
	if len(cookies) > 1 || len(headers) > 1 || (len(cookies) == 1 && len(headers) == 1) {
		return "", "", false
	}
	if len(cookies) == 1 {
		v := cookies[0].Value
		if !validAdminCredential(v) {
			return "", "", false
		}
		return v, "cookie", true
	}
	if len(headers) == 1 {
		v := strings.TrimSpace(headers[0])
		if !validAdminCredential(v) {
			return "", "", false
		}
		return v, "header", true
	}
	return "", "", false
}

// validAdminCredential rejects empty/whitespace/control-character credentials.
func validAdminCredential(v string) bool {
	if v == "" || len(v) > 512 || strings.TrimSpace(v) != v {
		return false
	}
	for _, r := range v {
		if r <= ' ' || r == 0x7f {
			return false
		}
	}
	return true
}

// verifyAdminSession calls billing /admin/auth/me with BOTH credentials the real
// service requires: the private machine X-Control-Token (the billing mux is
// wrapped by controlplane.WrapHTTP) and the human session X-Admin-Token (validated
// by the endpoint). The two roles are independent; neither alone authorizes.
func (a *adminAuth) verifyAdminSession(ctx context.Context, token string) (adminIdentity, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+adminMePath, nil)
	if err != nil {
		return adminIdentity{}, mallerr.E(mallerr.CodeInternal, false, "构造管理员验证请求失败")
	}
	req.Header.Set(controlplane.Header, a.controlToken)
	req.Header.Set(adminTokenHeader, token)
	req.Header.Set("Accept", "application/json")
	resp, err := a.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
			return adminIdentity{}, mallerr.E(mallerr.CodeUpstreamTimeout, false, "管理员会话验证超时，请重试")
		}
		return adminIdentity{}, mallerr.E(mallerr.CodeUpstreamUnavailable, true, "管理员会话服务不可达，请稍后重试")
	}
	defer resp.Body.Close() //nolint:errcheck // read side discarded
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return adminIdentity{}, mallerr.E(mallerr.CodeUnauthenticated, false, "管理员会话无效或已过期")
	default:
		return adminIdentity{}, mallerr.E(mallerr.CodeUpstreamUnavailable, true, "管理员会话服务异常(%d)", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	if err != nil {
		return adminIdentity{}, mallerr.E(mallerr.CodeUpstreamUnavailable, true, "管理员会话响应读取失败")
	}
	var body struct {
		Username string `json:"username"`
		Role     string `json:"role"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return adminIdentity{}, mallerr.E(mallerr.CodeUpstreamUnavailable, true, "管理员会话响应异常")
	}
	if body.Role != "admin" {
		return adminIdentity{}, mallerr.E(mallerr.CodeAdminForbidden, false, "管理员权限不足")
	}
	if !validAdminCredential(body.Username) || len([]rune(body.Username)) > 128 {
		return adminIdentity{}, mallerr.E(mallerr.CodeUpstreamUnavailable, true, "管理员会话响应异常")
	}
	return adminIdentity{Username: body.Username}, nil
}

// csrfTokenFor derives the session-bound CSRF token.
func (a *adminAuth) csrfTokenFor(session string) string {
	mac := hmac.New(sha256.New, a.csrfSecret)
	_, _ = mac.Write([]byte(adminCSRFPrefix + session))
	return hex.EncodeToString(mac.Sum(nil))
}

func (a *adminAuth) csrfValid(session, presented string) bool {
	want := a.csrfTokenFor(session)
	return len(presented) == len(want) && subtle.ConstantTimeCompare([]byte(presented), []byte(want)) == 1
}

// sameOrigin compares the single supplied Origin against the configured one.
// Forwarded/Host headers are never consulted.
func (a *adminAuth) sameOrigin(r *http.Request) (present bool, ok bool) {
	values := r.Header.Values(adminOriginHeader)
	if len(values) == 0 {
		return false, false
	}
	if len(values) != 1 {
		return true, false
	}
	normalized, valid := normalizeAdminOrigin(strings.TrimSpace(values[0]))
	return true, valid && normalized == a.origin
}

// requestHostOrigin compares the supplied browser Origin host with the Host the
// browser used for the Keycloak-JWT admin surface. Scripts may omit Origin.
func requestHostOrigin(r *http.Request) (present bool, ok bool) {
	values := r.Header.Values(adminOriginHeader)
	if len(values) == 0 {
		return false, false
	}
	if len(values) != 1 {
		return true, false
	}
	u, err := url.Parse(strings.TrimSpace(values[0]))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return true, false
	}
	return true, strings.EqualFold(u.Host, r.Host)
}

// adminHasPlatformRole reports whether the verified principal holds one of the
// platform operator roles allowed to manage the mall.
func adminHasPlatformRole(p authcontext.Principal) bool {
	for _, role := range p.PlatformRoles {
		if role == "platform-operator" || role == "admin" {
			return true
		}
	}
	return false
}

// adminAuthMiddleware is the outer guard for every admin route. It performs the
// credential extraction, the mandatory per-request session verification, and the
// CSRF/Origin rules for cookie mutations. GET /admin/csrf runs the same identity
// check and additionally requires same-origin.
func adminAuthMiddleware(a *adminAuth, log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		if authz := c.Request.Header.Values("Authorization"); len(authz) > 0 {
			if len(authz) != 1 {
				abortWith(c, mallerr.E(mallerr.CodeUnauthenticated, false, "需要且仅需要一个管理员凭据"))
				return
			}
			jwt := bearerToken(authz[0])
			if !isJWTShaped(jwt) {
				abortWith(c, mallerr.E(mallerr.CodeUnauthenticated, false, "需要且仅需要一个管理员凭据"))
				return
			}
			if len(c.Request.CookiesNamed(adminCookieName)) > 0 || len(c.Request.Header.Values(adminTokenHeader)) > 0 {
				abortWith(c, mallerr.E(mallerr.CodeUnauthenticated, false, "需要且仅需要一个管理员凭据"))
				return
			}
			if a.jwtVerifier == nil {
				abortWith(c, mallerr.E(mallerr.CodeUnauthenticated, false, "管理员令牌校验未配置"))
				return
			}
			principal, err := a.jwtVerifier.Verify(c.Request.Context(), jwt)
			if err != nil {
				abortWith(c, mallerr.E(mallerr.CodeUnauthenticated, false, "管理员令牌无效或已过期"))
				return
			}
			if principal.IsServiceAccount() || !adminHasPlatformRole(principal) {
				abortWith(c, mallerr.E(mallerr.CodeAdminForbidden, false, "管理员权限不足"))
				return
			}
			if !validAdminCredential(principal.SubjectID) || len([]rune(principal.SubjectID)) > 128 {
				abortWith(c, mallerr.E(mallerr.CodeUnauthenticated, false, "管理员令牌缺少有效主体"))
				return
			}
			originPresent, originOK := requestHostOrigin(c.Request)
			if originPresent && !originOK {
				abortWith(c, mallerr.E(mallerr.CodeAdminForbidden, false, "管理员请求 Origin 与访问主机不一致"))
				return
			}
			c.Set(ctxKeyAdminUser, adminIdentity{Username: principal.SubjectID})
			c.Set(ctxKeyAdminToken, jwt)
			c.Set(ctxKeyAdminMethod, "jwt")
			c.Next()
			return
		}
		if !a.enabled {
			abortWith(c, mallerr.E(mallerr.CodeUpstreamUnavailable, true, "%s", a.disabledWhy))
			return
		}
		token, source, ok := adminSessionToken(c.Request)
		if !ok {
			abortWith(c, mallerr.E(mallerr.CodeUnauthenticated, false, "需要且仅需要一个管理员凭据"))
			return
		}
		// Every request re-verifies the real session; nothing is cached.
		ident, err := a.verifyAdminSession(c.Request.Context(), token)
		if err != nil {
			abortWith(c, err)
			return
		}
		method := c.Request.Method
		mutating := method == http.MethodPost || method == http.MethodPatch || method == http.MethodPut || method == http.MethodDelete
		originPresent, originOK := a.sameOrigin(c.Request)
		if source == "cookie" {
			// Browser credentials must prove the origin on every request and a
			// session-bound CSRF token on every mutation.
			if !originPresent || !originOK {
				abortWith(c, mallerr.E(mallerr.CodeAdminForbidden, false, "管理员请求 Origin 缺失或与配置不一致"))
				return
			}
			if mutating {
				values := c.Request.Header.Values(adminCSRFHeader)
				if len(values) != 1 || !a.csrfValid(token, strings.TrimSpace(values[0])) {
					abortWith(c, mallerr.E(mallerr.CodeAdminForbidden, false, "管理员 CSRF 校验失败"))
					return
				}
			}
		} else if originPresent && !originOK {
			// Script credentials may omit Origin, but a supplied Origin must match.
			abortWith(c, mallerr.E(mallerr.CodeAdminForbidden, false, "管理员请求 Origin 与配置不一致"))
			return
		}
		c.Set(ctxKeyAdminUser, ident)
		c.Set(ctxKeyAdminToken, token)
		c.Set(ctxKeyAdminMethod, source)
		c.Next()
	}
}

// adminIdentityFrom returns the verified identity set by the middleware.
func adminIdentityFrom(c *gin.Context) (adminIdentity, bool) {
	v, ok := c.Get(ctxKeyAdminUser)
	if !ok {
		return adminIdentity{}, false
	}
	id, ok := v.(adminIdentity)
	return id, ok
}

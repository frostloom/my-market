// mw_auth.go：会话中间件（D14 裁定 / ADR-006）。
//
// 链路：前端 Authorization: Bearer <会话token> → bff 验证 = 以
// Cookie: agw_user=<token> 调 gateway :18080 GET /auth/me（gateway 注入
// X-Control-Token 转发 billing），200 取 {id, username, tenant_id}；
// token 不直连 billing，gateway 也不回 Set-Cookie（bff 不代管 cookie）。
//
// 30s 进程内缓存按 token 键（task-6 裁定 1）：命中不打 gateway。
// 缓存语义：只缓存"验证通过"的租户身份；撤销/过期 token 走 gateway 实时拒绝。
//
// 10001 vs 10002 口径（task-6 实现决定，见报告）：billing /auth/me 对
// 未知/撤销/过期 token 统一 401"登录已过期，请重新登录"，无法区分；
// bff 映射——无有效凭证可验（缺头/非 Bearer/空 token）→ MALL_10001
// （未登录/会话无效）；凭证提交但网关拒绝 → MALL_10002（会话过期，重新登录），
// 与 gateway 文案及契约语义一致。
package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/metrics"
)

// sessionCache 会话验证结果缓存（按 token 键，TTL 30s）。
type sessionCache struct {
	ttl          time.Duration
	mu           sync.RWMutex
	m            map[string]sessionEntry
	now          func() time.Time
	nextCleanup  time.Time
	cleanupCount uint64 // guarded by mu; deterministic cleanup regression evidence
	generation   uint64 // global logout fence: constant-size, no token tombstones
}

type sessionEntry struct {
	ident     gatewayIdentity
	expiresAt time.Time
}

type gatewayIdentity struct {
	UserID   uint64
	Username string
	TenantID uint64
	// SubjectID is the verified Keycloak subject for browser JWT sessions.
	SubjectID string
}

// jwtTokenVerifier verifies browser Keycloak access tokens locally.
type jwtTokenVerifier interface {
	Verify(ctx context.Context, token string) (authcontext.Principal, error)
}

// oidcVerifierFromEnv builds the browser JWT verifier from MARKET_OIDC_ISSUER,
// MARKET_OIDC_AUDIENCE and optional MARKET_OIDC_JWKS_URI. Missing config keeps
// the legacy session path working and rejects JWT credentials fail-closed.
func oidcVerifierFromEnv(get func(string) string) jwtTokenVerifier {
	return oidcVerifier(get("MARKET_OIDC_ISSUER"), get("MARKET_OIDC_AUDIENCE"), get("MARKET_OIDC_JWKS_URI"))
}

func oidcVerifier(issuer, audience, jwksURL string) jwtTokenVerifier {
	issuer = strings.TrimSpace(issuer)
	audience = strings.TrimSpace(audience)
	if issuer == "" || audience == "" {
		return nil
	}
	jwksURL = strings.TrimSpace(jwksURL)
	if jwksURL == "" {
		jwksURL = strings.TrimSuffix(issuer, "/") + "/protocol/openid-connect/certs"
	}
	return authcontext.NewVerifier(issuer, audience, authcontext.NewJWKS(jwksURL))
}

// isJWTShaped reports whether token is a compact three-segment JWT.
func isJWTShaped(token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return false
	}
	return strings.HasPrefix(token, "eyJ")
}

// buyerKeyForSubject derives the stable numeric buyer id the frozen seckill
// contract and Java order tables still carry as tenant_id. The Keycloak subject
// remains the verified identity; this mapping is deterministic and positive.
func buyerKeyForSubject(subject string) uint64 {
	sum := sha256.Sum256([]byte("mall-bff:buyer:" + subject))
	key := binary.BigEndian.Uint64(sum[:8]) & ((1 << 53) - 1)
	if key == 0 {
		return 1
	}
	return key
}

func newSessionCache(ttl time.Duration) *sessionCache {
	return newSessionCacheWithClock(ttl, time.Now)
}

func newSessionCacheWithClock(ttl time.Duration, now func() time.Time) *sessionCache {
	return &sessionCache{ttl: ttl, m: map[string]sessionEntry{}, now: now}
}

func (sc *sessionCache) get(token string) (gatewayIdentity, bool) {
	sc.mu.RLock()
	e, ok := sc.m[token]
	sc.mu.RUnlock()
	if !ok || sc.now().After(e.expiresAt) {
		return gatewayIdentity{}, false
	}
	return e.ident, true
}

func (sc *sessionCache) validationGeneration() uint64 {
	sc.mu.RLock()
	defer sc.mu.RUnlock()
	return sc.generation
}

// Any successful local logout fences every older in-flight validation, including
// unrelated tokens. Those callers retry through gateway; no extra per-token map
// or tombstones are retained. Existing live entries for other tokens stay valid.
func (sc *sessionCache) setIfGeneration(token string, id gatewayIdentity, generation uint64) bool {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if generation != sc.generation {
		return false
	}
	sc.setLocked(token, id)
	return true
}

func (sc *sessionCache) set(token string, id gatewayIdentity) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.setLocked(token, id)
}

func (sc *sessionCache) setLocked(token string, id gatewayIdentity) {
	now := sc.now()
	// Keep all live tokens (not a capacity LRU), scanning at most once per
	// second only above the threshold. Gate and map share the same lock.
	if len(sc.m) > 4096 && !now.Before(sc.nextCleanup) {
		sc.nextCleanup = now.Add(time.Second)
		sc.cleanupCount++
		for k, v := range sc.m {
			if now.After(v.expiresAt) {
				delete(sc.m, k)
			}
		}
	}
	sc.m[token] = sessionEntry{ident: id, expiresAt: now.Add(sc.ttl)}
}

// invalidate 主动逐出（logout）：撤销会话后立即失效本地缓存——当前会话的
// 注销必须即时生效，否则前端登出后仍能继续调用。其他副本（同 token 多处使用）
// 最迟随 TTL（30s）失效； gateway 侧撤销后任何缓存未命中的请求都会被拒。
func (sc *sessionCache) invalidate(token string) {
	sc.mu.Lock()
	sc.generation++
	delete(sc.m, token)
	sc.mu.Unlock()
}

// authMiddleware 会话验证：Bearer token →（缓存或 gateway /auth/me）→ 租户身份
// 注入 gin context（ctxKeyTenant/ctxKeyUser/ctxKeyToken）。
func authMiddleware(log *slog.Logger, gw *gatewayClient, sc *sessionCache, verifiers ...jwtTokenVerifier) gin.HandlerFunc {
	var verifier jwtTokenVerifier
	if len(verifiers) > 0 {
		verifier = verifiers[0]
	}
	return func(c *gin.Context) {
		start := time.Now()
		token := bearerToken(c.Request.Header.Get("Authorization"))
		if token == "" {
			metrics.ObserveSeckillStage("bff", "auth", "rejected", time.Since(start))
			abortWith(c, mallerr.E(mallerr.CodeUnauthenticated, false, "未登录或会话无效"))
			return
		}
		if isJWTShaped(token) {
			if verifier == nil {
				metrics.ObserveSeckillStage("bff", "auth", "rejected", time.Since(start))
				abortWith(c, mallerr.E(mallerr.CodeUnauthenticated, false, "身份令牌校验未配置"))
				return
			}
			principal, err := verifier.Verify(c.Request.Context(), token)
			if err != nil {
				metrics.ObserveSeckillStage("bff", "auth", "rejected", time.Since(start))
				abortWith(c, mallerr.E(mallerr.CodeSessionExpired, false, "登录令牌已过期或无效，请重新登录"))
				return
			}
			if principal.IsServiceAccount() {
				metrics.ObserveSeckillStage("bff", "auth", "rejected", time.Since(start))
				abortWith(c, mallerr.E(mallerr.CodeAdminForbidden, false, "服务身份不能访问买家接口"))
				return
			}
			buyerKey := buyerKeyForSubject(principal.SubjectID)
			setIdentity(c, gatewayIdentity{
				UserID:    buyerKey,
				Username:  principal.SubjectID,
				TenantID:  buyerKey,
				SubjectID: principal.SubjectID,
			}, token)
			metrics.ObserveSeckillStage("bff", "auth", "jwt", time.Since(start))
			c.Next()
			return
		}
		if id, ok := sc.get(token); ok {
			setIdentity(c, id, token)
			metrics.ObserveSeckillStage("bff", "auth", "cache_hit", time.Since(start))
			c.Next()
			return
		}
		generation := sc.validationGeneration()
		id, err := gw.me(c.Request.Context(), token)
		if err != nil {
			metrics.ObserveSeckillStage("bff", "auth", seckillStageOutcome(err), time.Since(start))
			// 网关拒绝（401）→ 会话过期/无效（重新登录）；网关不可达/超时 → 5xxx。
			abortWith(c, err)
			return
		}
		if !sc.setIfGeneration(token, id, generation) {
			metrics.ObserveSeckillStage("bff", "auth", "rejected", time.Since(start))
			// Do not authorize or refresh TTL from a validation crossing logout.
			abortWith(c, mallerr.E(mallerr.CodeSessionExpired, false, "会话状态已变更，请重新验证"))
			return
		}
		setIdentity(c, id, token)
		metrics.ObserveSeckillStage("bff", "auth", "cache_miss", time.Since(start))
		c.Next()
	}
}

func setIdentity(c *gin.Context, id gatewayIdentity, token string) {
	c.Set(ctxKeyTenant, id.TenantID)
	c.Set(ctxKeyUser, id)
	c.Set(ctxKeyToken, token)
	if id.SubjectID != "" {
		c.Set(ctxKeySubject, id.SubjectID)
	}
}

// subjectID returns the verified Keycloak subject for JWT sessions, or "" for
// legacy sessions.
func subjectID(c *gin.Context) string {
	if v, ok := c.Get(ctxKeySubject); ok {
		if id, ok := v.(string); ok {
			return id
		}
	}
	return ""
}

// bearerToken 解析 Authorization 头；非法/缺失返回空串（→ MALL_10001）。
func bearerToken(h string) string {
	const prefix = "Bearer "
	if !strings.HasPrefix(h, prefix) {
		return ""
	}
	t := strings.TrimSpace(strings.TrimPrefix(h, prefix))
	if t == "" {
		return ""
	}
	return t
}

// tenantID 取中间件注入的租户（authed 路由组内必有）。
func tenantID(c *gin.Context) uint64 {
	if v, ok := c.Get(ctxKeyTenant); ok {
		if id, ok := v.(uint64); ok {
			return id
		}
	}
	return 0
}

// gatewayClient gateway :18080 /auth/* HTTP 客户端（会话链路代理）。
type gatewayClient struct {
	base string
	hc   *http.Client
}

func newGatewayClient(base string) *gatewayClient {
	return &gatewayClient{base: strings.TrimRight(base, "/"), hc: &http.Client{Timeout: 5 * time.Second}}
}

// me 会话验证：Cookie: agw_user=<token> → {id, username, tenant_id}。
// 401 → MALL_10002；网络错误 → MALL_50003；超时 → MALL_50002。
func (g *gatewayClient) me(ctx context.Context, token string) (gatewayIdentity, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.base+"/auth/me", nil)
	if err != nil {
		return gatewayIdentity{}, mallerr.E(mallerr.CodeInternal, false, "构造会话验证请求失败")
	}
	req.AddCookie(&http.Cookie{Name: "agw_user", Value: token})
	resp, err := g.hc.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil || strings.Contains(err.Error(), "context deadline exceeded") {
			return gatewayIdentity{}, mallerr.E(mallerr.CodeUpstreamTimeout, false, "会话验证超时，请重试")
		}
		return gatewayIdentity{}, mallerr.E(mallerr.CodeUpstreamUnavailable, false, "会话服务不可达，请稍后重试")
	}
	defer resp.Body.Close() //nolint:errcheck // 读侧丢弃
	if resp.StatusCode != http.StatusOK {
		// billing 对未知/撤销/过期统一 401（"登录已过期，请重新登录"）→ 10002。
		if resp.StatusCode == http.StatusUnauthorized {
			return gatewayIdentity{}, mallerr.E(mallerr.CodeSessionExpired, false, "会话已过期，请重新登录")
		}
		return gatewayIdentity{}, mallerr.E(mallerr.CodeUpstreamUnavailable, false, "会话服务异常(%d)，请稍后重试", resp.StatusCode)
	}
	var body struct {
		ID       uint64 `json:"id"`
		Username string `json:"username"`
		TenantID uint64 `json:"tenant_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.TenantID == 0 {
		return gatewayIdentity{}, mallerr.E(mallerr.CodeInternal, false, "会话验证响应异常")
	}
	return gatewayIdentity{UserID: body.ID, Username: body.Username, TenantID: body.TenantID}, nil
}

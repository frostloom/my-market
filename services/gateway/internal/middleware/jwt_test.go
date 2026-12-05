package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/libs/go/authcontext"
)

// ginVerifier is a stub Verifier seam: the adapter must be testable without a
// live realm, and what it decides (JWT or API key) is independent of how the
// token was verified.
type ginVerifier struct {
	principal authcontext.Principal
	err       error
	calls     int
}

func (g *ginVerifier) Verify(_ context.Context, _ string) (authcontext.Principal, error) {
	g.calls++
	return g.principal, g.err
}

// jwtShaped is a token with a JWT header segment (base64url of
// {"alg":"RS256"}) so the adapter classifies it as a JWT. The verifier is
// stubbed, so the signature does not need to be real.
const jwtShaped = "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.c2ln"

func newRouter(verifier JWTParser) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(JWTAuth(verifier))
	r.GET("/probe", func(c *gin.Context) {
		principal, ok := authcontext.PrincipalFrom(c.Request.Context())
		if !ok {
			c.JSON(http.StatusOK, gin.H{"principal": ""})
			return
		}
		c.JSON(http.StatusOK, gin.H{"principal": principal.SubjectID})
	})
	return r
}

func TestJWTAuthAttachesPrincipal(t *testing.T) {
	v := &ginVerifier{principal: authcontext.Principal{SubjectID: "customer-1"}}
	r := newRouter(v)

	req := httptest.NewRequest(http.MethodGet, "/probe", nil)
	req.Header.Set("Authorization", "Bearer "+jwtShaped)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "customer-1") {
		t.Fatalf("body = %s, want the verified subject", rec.Body.String())
	}
	if v.calls != 1 {
		t.Fatalf("verifier calls = %d, want 1", v.calls)
	}
}

// An API key is not a JWT: the adapter must leave it alone so the existing
// APIKey middleware can still authenticate it.
func TestJWTAuthIgnoresAPIKey(t *testing.T) {
	v := &ginVerifier{principal: authcontext.Principal{SubjectID: "should-not-be-used"}}
	r := newRouter(v)

	req := httptest.NewRequest(http.MethodGet, "/probe", nil)
	req.Header.Set("Authorization", "Bearer sk-live-abc123")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if v.calls != 0 {
		t.Fatalf("verifier calls = %d, want 0: an API key must not be sent to JWT verification", v.calls)
	}
	if strings.Contains(rec.Body.String(), "should-not-be-used") {
		t.Fatal("an API key produced a JWT principal")
	}
}

// A JWT-shaped token that fails verification is rejected here, not passed on
// as an API key: otherwise a revoked token would fall through to a different
// authentication path and the failure would be invisible.
func TestJWTAuthRejectsBadJWT(t *testing.T) {
	v := &ginVerifier{err: authcontext.ErrInvalidToken}
	r := newRouter(v)

	req := httptest.NewRequest(http.MethodGet, "/probe", nil)
	req.Header.Set("Authorization", "Bearer "+jwtShaped)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if v.calls != 1 {
		t.Fatalf("verifier calls = %d, want 1", v.calls)
	}
}

func TestJWTAuthLeavesUnauthenticatedRequestToLaterMiddleware(t *testing.T) {
	v := &ginVerifier{}
	r := newRouter(v)

	req := httptest.NewRequest(http.MethodGet, "/probe", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: the adapter must not decide for requests with no credential", rec.Code)
	}
	if v.calls != 0 {
		t.Fatalf("verifier calls = %d, want 0", v.calls)
	}
}

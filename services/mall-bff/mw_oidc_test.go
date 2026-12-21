package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/pkg/mallerr"
)

const testJWT = "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ1c2VyLTEifQ.c2lnbmF0dXJl"

type fakeJWTVerifier struct {
	principal authcontext.Principal
	err       error
}

func (f fakeJWTVerifier) Verify(context.Context, string) (authcontext.Principal, error) {
	return f.principal, f.err
}

func TestAuthMiddlewareKeycloakJWTBuyer(t *testing.T) {
	gin.SetMode(gin.TestMode)
	verifier := fakeJWTVerifier{principal: authcontext.Principal{
		SubjectID:     "kc-subject-1",
		PlatformRoles: []string{"customer"},
	}}
	r := gin.New()
	r.Use(errShape(slog.Default()))
	r.GET("/me", authMiddleware(slog.Default(), nil, newSessionCache(time.Minute), verifier), func(c *gin.Context) {
		if subjectID(c) != "kc-subject-1" {
			t.Errorf("subject=%q", subjectID(c))
		}
		c.JSON(http.StatusOK, gin.H{"tenant_id": tenantID(c)})
	})

	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header.Set("Authorization", "Bearer "+testJWT)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		TenantID uint64 `json:"tenant_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want := buyerKeyForSubject("kc-subject-1")
	if body.TenantID != want || want == 0 || want > 1<<53-1 {
		t.Fatalf("tenant_id=%d want=%d", body.TenantID, want)
	}

	// A rejected token returns the session-expired shape.
	bad := gin.New()
	bad.Use(errShape(slog.Default()))
	bad.GET("/me", authMiddleware(slog.Default(), nil, newSessionCache(time.Minute),
		fakeJWTVerifier{err: authcontext.ErrInvalidToken}), func(c *gin.Context) { c.Status(http.StatusOK) })
	req = httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header.Set("Authorization", "Bearer "+testJWT)
	rec = httptest.NewRecorder()
	bad.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || !jsonHasCode(rec.Body.Bytes(), string(mallerr.CodeSessionExpired)) {
		t.Fatalf("invalid token status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Service accounts are not buyers.
	svc := gin.New()
	svc.Use(errShape(slog.Default()))
	svc.GET("/me", authMiddleware(slog.Default(), nil, newSessionCache(time.Minute),
		fakeJWTVerifier{principal: authcontext.Principal{SubjectID: "service", ServiceAccount: true}}), func(c *gin.Context) { c.Status(http.StatusOK) })
	req = httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header.Set("Authorization", "Bearer "+testJWT)
	rec = httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !jsonHasCode(rec.Body.Bytes(), string(mallerr.CodeAdminForbidden)) {
		t.Fatalf("service account status=%d body=%s", rec.Code, rec.Body.String())
	}

	if _, ok := oidcVerifier("", "", "").(jwtTokenVerifier); ok {
		t.Fatal("missing issuer/audience must not build a verifier")
	}
	if got := buyerKeyForSubject("kc-subject-1"); got != want {
		t.Fatal("buyer key mapping must be deterministic")
	}
	if buyerKeyForSubject("kc-subject-2") == want {
		t.Fatal("distinct subjects should map to distinct buyer keys")
	}
	if !isJWTShaped(testJWT) || isJWTShaped("legacy-session-token") {
		t.Fatal("JWT shape detection mismatch")
	}
}

func TestAdminAuthMiddlewareKeycloakOperatorRole(t *testing.T) {
	gin.SetMode(gin.TestMode)
	secret := "0123456789abcdef0123456789abcdef"
	newRouter := func(verifier jwtTokenVerifier) *gin.Engine {
		a := newAdminAuth("http://127.0.0.1:28090", []byte(secret), "http://127.0.0.1:9103", "control-token")
		a.jwtVerifier = verifier
		r := gin.New()
		r.Use(errShape(slog.Default()))
		r.GET("/admin/check", adminAuthMiddleware(a, slog.Default()), func(c *gin.Context) {
			ident, ok := adminIdentityFrom(c)
			if !ok {
				t.Error("missing admin identity")
			}
			c.JSON(http.StatusOK, gin.H{"username": ident.Username})
		})
		return r
	}

	r := newRouter(fakeJWTVerifier{principal: authcontext.Principal{
		SubjectID:     "operator-1",
		PlatformRoles: []string{"platform-operator"},
	}})
	req := httptest.NewRequest(http.MethodGet, "/admin/check", nil)
	req.Header.Set("Authorization", "Bearer "+testJWT)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("operator status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Username != "operator-1" {
		t.Fatalf("body=%s err=%v", rec.Body.String(), err)
	}

	// A browser mutation from the operations web origin matches its Host; a
	// foreign Origin is rejected even with a valid operator JWT.
	req = httptest.NewRequest(http.MethodGet, "http://operations.example/admin/check", nil)
	req.Header.Set("Authorization", "Bearer "+testJWT)
	req.Header.Set("Origin", "http://operations.example")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("same-host origin status=%d body=%s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "http://operations.example/admin/check", nil)
	req.Header.Set("Authorization", "Bearer "+testJWT)
	req.Header.Set("Origin", "http://evil.example")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !jsonHasCode(rec.Body.Bytes(), string(mallerr.CodeAdminForbidden)) {
		t.Fatalf("foreign origin status=%d body=%s", rec.Code, rec.Body.String())
	}

	// A plain customer token is authenticated but not allowed to manage.
	r = newRouter(fakeJWTVerifier{principal: authcontext.Principal{
		SubjectID:     "customer-1",
		PlatformRoles: []string{"customer"},
	}})
	req = httptest.NewRequest(http.MethodGet, "/admin/check", nil)
	req.Header.Set("Authorization", "Bearer "+testJWT)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !jsonHasCode(rec.Body.Bytes(), string(mallerr.CodeAdminForbidden)) {
		t.Fatalf("customer status=%d body=%s", rec.Code, rec.Body.String())
	}

	// An invalid JWT is rejected as unauthenticated.
	r = newRouter(fakeJWTVerifier{err: errors.New("bad signature")})
	req = httptest.NewRequest(http.MethodGet, "/admin/check", nil)
	req.Header.Set("Authorization", "Bearer "+testJWT)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || !jsonHasCode(rec.Body.Bytes(), string(mallerr.CodeUnauthenticated)) {
		t.Fatalf("invalid jwt status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func jsonHasCode(body []byte, code string) bool {
	var shape struct {
		Code string `json:"code"`
	}
	return json.Unmarshal(body, &shape) == nil && shape.Code == code
}

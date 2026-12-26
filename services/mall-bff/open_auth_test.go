package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/libs/go/authcontext"
)

func TestOpenAuthModeServesBuyerRoutesWithoutCredential(t *testing.T) {
	fx := newTestApp(t, func(cfg *Config) { cfg.OpenAuth = true })
	rec := doReq(t, fx.app.Handler(), http.MethodGet, "/api/v1/cart", "", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/cart without credential = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestOpenAdminAuthMiddlewareAdmitsLocalIdentity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(openAdminAuthMiddleware())
	r.GET("/probe", func(c *gin.Context) {
		user, _ := c.Get(ctxKeyAdminUser)
		method, _ := c.Get(ctxKeyAdminMethod)
		if ident, ok := user.(adminIdentity); !ok || ident.Username != authcontext.LocalSubjectID {
			t.Fatalf("admin user = %#v", user)
		}
		if method != "jwt" {
			t.Fatalf("admin method = %v, want jwt", method)
		}
		c.Status(http.StatusNoContent)
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/probe", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
}

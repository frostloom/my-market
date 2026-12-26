package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/libs/go/authcontext"
)

func TestOpenAuthAttachesLocalAllRolesPrincipal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(OpenAuth())
	var got authcontext.Principal
	var ok bool
	r.GET("/probe", func(c *gin.Context) {
		got, ok = authcontext.PrincipalFrom(c.Request.Context())
		c.Status(http.StatusNoContent)
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/probe", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if !ok || got.SubjectID != authcontext.LocalSubjectID {
		t.Fatalf("principal = %+v, ok = %v", got, ok)
	}
	roles := make(map[string]bool, len(got.PlatformRoles))
	for _, role := range got.PlatformRoles {
		roles[role] = true
	}
	for _, want := range []string{"customer", "merchant-user", "platform-operator", "admin"} {
		if !roles[want] {
			t.Fatalf("missing role %q in %v", want, got.PlatformRoles)
		}
	}
}

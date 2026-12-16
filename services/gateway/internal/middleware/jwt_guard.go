package middleware

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/libs/go/authcontext"
)

// RequireUserPrincipal rejects requests without a verified human JWT. It is
// mounted after JWTAuth on browser API routes so API keys and anonymous
// requests cannot enter the Keycloak-backed surface by accident.
func RequireUserPrincipal() gin.HandlerFunc {
	return func(c *gin.Context) {
		principal, ok := authcontext.PrincipalFrom(c.Request.Context())
		if !ok || principal.SubjectID == "" {
			abort(c, http.StatusUnauthorized, "unauthorized")
			return
		}
		if principal.ServiceAccount {
			abort(c, http.StatusForbidden, "service account cannot access this route")
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Next()
	}
}

// RequirePlatformRole allows only verified humans holding one of roles.
func RequirePlatformRole(roles ...string) gin.HandlerFunc {
	allowed := make(map[string]struct{}, len(roles))
	for _, role := range roles {
		allowed[role] = struct{}{}
	}
	return func(c *gin.Context) {
		principal, ok := authcontext.PrincipalFrom(c.Request.Context())
		if !ok || principal.SubjectID == "" {
			abort(c, http.StatusUnauthorized, "unauthorized")
			return
		}
		if principal.ServiceAccount {
			abort(c, http.StatusForbidden, "service account cannot access this route")
			return
		}
		for _, role := range principal.PlatformRoles {
			if _, ok := allowed[role]; ok {
				c.Header("Cache-Control", "no-store")
				c.Next()
				return
			}
		}
		abort(c, http.StatusForbidden, "forbidden")
	}
}

package middleware

import (
	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/libs/go/authcontext"
)

// OpenAuth attaches the local all-roles principal to every request. It replaces
// the JWT and role guards on browser-facing gateway routes so the local UI can
// exercise buyer, merchant and operations modes without signing in.
func OpenAuth() gin.HandlerFunc {
	principal := authcontext.LocalPrincipal()
	return func(c *gin.Context) {
		c.Request = c.Request.WithContext(authcontext.WithPrincipal(c.Request.Context(), principal))
		c.Set("principal_subject_id", principal.SubjectID)
		c.Next()
	}
}

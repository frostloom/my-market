package main

import (
	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/libs/go/authcontext"
)

// openAuthMiddleware gives every buyer request the local all-roles identity.
// The routes keep their ownership and membership checks; they just no longer
// require a bearer token from the browser.
func openAuthMiddleware() gin.HandlerFunc {
	subject := authcontext.LocalSubjectID
	buyerKey := buyerKeyForSubject(subject)
	ident := gatewayIdentity{
		UserID:    buyerKey,
		Username:  subject,
		TenantID:  buyerKey,
		SubjectID: subject,
	}
	return func(c *gin.Context) {
		setIdentity(c, ident, "")
		c.Next()
	}
}

// openAdminAuthMiddleware admits admin requests with the local identity. The
// snapshot method is "jwt" so handlers skip the legacy cookie/CSRF branch.
func openAdminAuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(ctxKeyAdminUser, adminIdentity{Username: authcontext.LocalSubjectID})
		c.Set(ctxKeyAdminToken, authcontext.LocalSubjectID)
		c.Set(ctxKeyAdminMethod, "jwt")
		c.Next()
	}
}

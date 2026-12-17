package middleware

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/libs/go/authcontext"
)

// JWTParser is the one method this adapter needs. Depending on the interface
// rather than on *authcontext.Verifier keeps the gateway testable without a
// realm, and keeps the verifier's JWKS configuration out of the HTTP layer.
type JWTParser interface {
	Verify(ctx context.Context, token string) (authcontext.Principal, error)
}

// jwtPrefix marks a credential as a JWT rather than an API key. API keys are
// sk-…; a JWT is three dot-separated segments, so a token with exactly two
// dots is unambiguous even without the prefix.
const jwtPrefix = "eyJ"

// JWTAuth attaches a verified Principal to requests that carry a JWT.
//
// It sits in front of APIKey and never replaces it: the existing API-key path
// stays exactly as it was. This adapter only claims credentials that are
// JWTs, and leaves everything else — an sk- key, a request with no credential
// at all — untouched for the middleware behind it to decide. That split is
// what lets both credential types produce one Principal shape without either
// path learning about the other.
//
// A JWT that fails verification is rejected here rather than passed along. If
// it fell through, a revoked token could be reinterpreted as an API key and
// the rejection would vanish.
func JWTAuth(verifier JWTParser) gin.HandlerFunc {
	return func(c *gin.Context) {
		if strings.HasPrefix(c.Request.URL.Path, "/api/ai") {
			c.Header("Cache-Control", "no-store")
		}
		token, isJWT := jwtFrom(c)
		if !isJWT {
			c.Next()
			return
		}
		principal, err := verifier.Verify(c.Request.Context(), token)
		if err != nil {
			abort(c, http.StatusUnauthorized, "invalid token")
			return
		}
		c.Request = c.Request.WithContext(authcontext.WithPrincipal(c.Request.Context(), principal))
		// Mirror the subject for handlers that still read gin context keys.
		c.Set("principal_subject_id", principal.SubjectID)
		c.Next()
	}
}

// jwtFrom returns the bearer token when the Authorization header looks like a
// JWT, and false otherwise.
func jwtFrom(c *gin.Context) (string, bool) {
	header := c.GetHeader("Authorization")
	const prefix = "Bearer "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return "", false
	}
	token := strings.TrimSpace(header[len(prefix):])
	// A JWT has exactly two dots and its header segment base64-decodes to a
	// JSON object, which always starts with "eyJ".
	if strings.Count(token, ".") != 2 || !strings.HasPrefix(token, jwtPrefix) {
		return "", false
	}
	return token, true
}

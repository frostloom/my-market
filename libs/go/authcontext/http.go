package authcontext

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// ErrNoCredential is returned when a request carries no bearer token at all.
// It is distinct from ErrInvalidToken so a caller can answer 401 with a
// "please sign in" body rather than "your token is bad".
var ErrNoCredential = errors.New("authcontext: no bearer credential")

// bearerToken extracts a bearer token from an Authorization header.
//
// Exactly one Authorization header is accepted. Two headers, or a single
// header that is not a bearer token, are rejected: a request that says two
// different things about who it is has no verified identity.
func bearerToken(header []string) (string, error) {
	if len(header) == 0 {
		return "", ErrNoCredential
	}
	if len(header) > 1 {
		return "", ErrInvalidToken
	}
	value := header[0]
	const prefix = "bearer "
	if len(value) <= len(prefix) || !strings.EqualFold(value[:len(prefix)], prefix) {
		return "", ErrInvalidToken
	}
	token := strings.TrimSpace(value[len(prefix):])
	if token == "" {
		return "", ErrInvalidToken
	}
	return token, nil
}

// HTTPMiddleware verifies the bearer token on every request and attaches the
// Principal to the request context.
//
// A request that fails verification never reaches the handler. The response
// carries a bare 401: the reason is logged, not echoed, so the client cannot
// use the endpoint to probe why a forgery failed.
//
// The Principal is the only identity a handler may use. A handler that reads a
// subject id from the body or a query parameter instead is a bug this
// middleware cannot prevent, but every handler written against this package
// gets the verified value for free.
func (v *Verifier) HTTPMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, err := bearerToken(r.Header.Values("Authorization"))
		if err != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		principal, err := v.Verify(r.Context(), token)
		if err != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
	})
}

type principalKey struct{}

// WithPrincipal attaches a verified Principal to ctx.
func WithPrincipal(ctx context.Context, principal Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, principal)
}

// PrincipalFrom returns the verified Principal attached to ctx.
//
// The second return value is false when ctx carries none. Callers must treat
// that as "unauthenticated", never as "anonymous with no restrictions".
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	principal, ok := ctx.Value(principalKey{}).(Principal)
	return principal, ok
}

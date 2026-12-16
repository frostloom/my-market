package authcontext

import (
	"context"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Config configures UnaryServerInterceptor.
type Config struct {
	// Verifier checks the caller's token. A nil Verifier is a configuration
	// error, and the interceptor fails closed rather than admitting calls.
	Verifier *Verifier
	// Anonymous names methods that need no credential: health checks and
	// reflection. Exact full-method match; no prefix or pattern matching,
	// because "starts with /grpc.health" is one typo away from a business
	// method.
	Anonymous map[string]bool
	// Now is the clock, for tests. Nil means time.Now.
	Now func() time.Time
}

// UnaryServerInterceptor authenticates every inbound unary call.
//
// It is the server-side counterpart of the client-credentials flow: a caller
// presents a token from the realm, the token is verified locally, and the
// handler receives a Principal derived only from it. Health checks stay
// anonymous through Config.Anonymous — a liveness probe that needs a token
// fails exactly when the identity provider is what is down.
//
// The method form (Verifier.UnaryServerInterceptor) predates this and is kept
// for callers that need no anonymous list; both produce the same Principal.
func UnaryServerInterceptor(cfg Config) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler) (any, error) {
		if info != nil && cfg.Anonymous[info.FullMethod] {
			return handler(ctx, req)
		}
		if cfg.Verifier == nil {
			return nil, status.Error(codes.Unauthenticated, "unauthenticated")
		}
		principal, err := cfg.Verifier.principalFromMetadata(ctx)
		if err != nil {
			// One generic answer for every failure. A caller that learns
			// "expired" or "unknown kid" from the wire can use the endpoint to
			// probe tokens and keys.
			return nil, status.Error(codes.Unauthenticated, "unauthenticated")
		}
		return handler(WithPrincipal(ctx, principal), req)
	}
}

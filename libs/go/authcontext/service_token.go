package authcontext

import (
	"context"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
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

// StreamServerInterceptor is the streaming counterpart of
// UnaryServerInterceptor, with the same anonymous-method list.
func StreamServerInterceptor(cfg Config) grpc.StreamServerInterceptor {
	return func(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo,
		handler grpc.StreamHandler) error {
		if info != nil && cfg.Anonymous[info.FullMethod] {
			return handler(srv, stream)
		}
		if cfg.Verifier == nil {
			return status.Error(codes.Unauthenticated, "unauthenticated")
		}
		principal, err := cfg.Verifier.principalFromMetadata(stream.Context())
		if err != nil {
			return status.Error(codes.Unauthenticated, "unauthenticated")
		}
		return handler(srv, &principalStream{ServerStream: stream,
			ctx: WithPrincipal(stream.Context(), principal)})
	}
}

// RequireService returns the calling service's id, rejecting a call from a
// human token. A service that means to be called only by another service uses
// this in its handler; it is a separate check from authentication because a
// valid user token authenticates fine and is still the wrong caller.
func RequireService(ctx context.Context) (string, error) {
	principal, ok := PrincipalFrom(ctx)
	if !ok {
		return "", status.Error(codes.Unauthenticated, "unauthenticated")
	}
	if !principal.IsServiceAccount() || principal.ServiceSubjectID == "" {
		return "", status.Error(codes.PermissionDenied, "service identity required")
	}
	return principal.ServiceSubjectID, nil
}

// bearerTokenFromIncoming reads the single Authorization value from incoming
// metadata, for callers that need the raw token (for example to forward it).
func bearerTokenFromIncoming(ctx context.Context) (string, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return "", ErrNoCredential
	}
	return bearerToken(md.Get("authorization"))
}

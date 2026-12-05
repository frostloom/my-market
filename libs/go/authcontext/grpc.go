package authcontext

import (
	"context"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// UnaryServerInterceptor verifies the caller's bearer token and attaches the
// resulting Principal to the handler's context.
//
// The token travels in gRPC metadata rather than the message body. A field
// inside the request message is attacker-controlled by definition — it is what
// the caller chose to send — while metadata carrying a verified token is
// checked before the handler runs.
func (v *Verifier) UnaryServerInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler) (any, error) {
		principal, err := v.principalFromMetadata(ctx)
		if err != nil {
			// Unauthenticated for every failure. The reason is not returned:
			// a caller that learns "unknown kid" from the wire can enumerate
			// keys, and one that learns "expired" learns a valid token's age.
			return nil, status.Error(codes.Unauthenticated, "unauthenticated")
		}
		return handler(WithPrincipal(ctx, principal), req)
	}
}

// StreamServerInterceptor is the streaming counterpart of
// UnaryServerInterceptor.
func (v *Verifier) StreamServerInterceptor() grpc.StreamServerInterceptor {
	return func(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo,
		handler grpc.StreamHandler) error {
		principal, err := v.principalFromMetadata(stream.Context())
		if err != nil {
			return status.Error(codes.Unauthenticated, "unauthenticated")
		}
		return handler(srv, &principalStream{ServerStream: stream,
			ctx: WithPrincipal(stream.Context(), principal)})
	}
}

// principalStream overrides Context so the handler sees the Principal.
type principalStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *principalStream) Context() context.Context { return s.ctx }

// principalFromMetadata pulls exactly one bearer token out of the incoming
// metadata and verifies it.
func (v *Verifier) principalFromMetadata(ctx context.Context) (Principal, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return Principal{}, ErrNoCredential
	}
	values := md.Get("authorization")
	if len(values) == 0 {
		return Principal{}, ErrNoCredential
	}
	token, err := bearerToken(values)
	if err != nil {
		return Principal{}, err
	}
	return v.Verify(ctx, token)
}

// BearerToken extracts a bearer token from a gRPC metadata value, for clients
// that need to attach one.
func BearerToken(md metadata.MD) (string, error) {
	return bearerToken(md.Get("authorization"))
}

// AuthMetadata returns the outgoing metadata that carries token. Use it with
// metadata.AppendToOutgoingContext on a gRPC client.
func AuthMetadata(token string) metadata.MD {
	return metadata.Pairs("authorization", "Bearer "+strings.TrimSpace(token))
}

package app

import (
	"context"
	"errors"
	"strings"

	"github.com/frostloom/my-market/pkg/controlplane"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// ValidateControlToken rejects an unusable configuration before any dependency
// is opened or listener is started. Never include the secret in error text.
func ValidateControlToken(secret string) (string, error) {
	if secret == "" || strings.TrimSpace(secret) != secret {
		return "", errors.New("CONTROL_PLANE_TOKEN is required and must not contain whitespace")
	}
	for _, r := range secret {
		if r <= ' ' || r > '~' {
			return "", errors.New("CONTROL_PLANE_TOKEN must be printable non-whitespace ASCII")
		}
	}
	return secret, nil
}

// Business RPCs trust tenant IDs only from the authenticated BFF, not an exposed
// caller. Health RPCs stay open for readiness; one exact metadata value is required
// rather than accepting the first of several ambiguous values.
func SeckillControlTokenInterceptor(secret string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if strings.HasPrefix(info.FullMethod, "/mall.v1.SeckillService/") {
			md, _ := metadata.FromIncomingContext(ctx)
			values := md.Get(controlplane.MetadataKey)
			if len(values) != 1 || !controlplane.Valid(values[0], secret) {
				return nil, status.Error(codes.Unauthenticated, "control plane token required")
			}
		}
		return handler(ctx, req)
	}
}

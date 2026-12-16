package main

import (
	"log/slog"
	"os"
	"strings"

	"github.com/frostloom/my-market/libs/go/authcontext"
)

// grpcAuthConfig builds the inbound authentication config from the
// environment, or returns a config that fails closed.
//
// A service must not start wide open: if MARKET_OIDC_ISSUER or
// MARKET_OIDC_AUDIENCE is missing, Config.Verifier is nil and every business
// call is rejected. Health checks and reflection stay anonymous either way,
// because a probe that needs a token fails when the identity provider is the
// thing that is down.
func grpcAuthConfig() authcontext.Config {
	issuer := strings.TrimSpace(os.Getenv("MARKET_OIDC_ISSUER"))
	audience := strings.TrimSpace(os.Getenv("MARKET_OIDC_AUDIENCE"))
	cfg := authcontext.Config{Anonymous: AnonymousMethods()}
	if issuer == "" || audience == "" {
		slog.Warn("OIDC issuer/audience unset: inbound gRPC calls will be rejected")
		return cfg
	}
	jwksURL := strings.TrimSpace(os.Getenv("MARKET_OIDC_JWKS_URI"))
	if jwksURL == "" {
		jwksURL = strings.TrimSuffix(issuer, "/") + "/protocol/openid-connect/certs"
	}
	cfg.Verifier = authcontext.NewVerifier(issuer, audience, authcontext.NewJWKS(jwksURL))
	return cfg
}

// AnonymousMethods is the closed list of methods that need no credential.
// Exact matches only: a prefix rule is one typo away from exposing a business
// method, and this list is short enough to read.
func AnonymousMethods() map[string]bool {
	return map[string]bool{
		"/grpc.health.v1.Health/Check":                                   true,
		"/grpc.health.v1.Health/Watch":                                   true,
		"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo":      true,
		"/grpc.reflection.v1alpha.ServerReflection/ServerReflectionInfo": true,
	}
}

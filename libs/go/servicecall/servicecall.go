// Package servicecall is the client-credentials identity used by services that
// call other services over gRPC.
//
// The counterpart of libs/go/authcontext's server interceptor: a service
// presents a short-lived token from the realm instead of a shared static
// secret, so the callee can tell who called and the credential can be revoked.
//
// The package exists because there is more than one caller — mall-bff,
// mall-order's worker, mall-seckill's consumer and seckillctl all call the same
// business gRPC services, and each had its own copy of the token cache before.
package servicecall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// tokenLifetimeMargin is subtracted from the advertised lifetime so a token is
// never used in the last moments before it expires.
const tokenLifetimeMargin = 30 * time.Second

// Source exchanges client credentials for an access token and caches it.
//
// A missing or incomplete configuration is an error at construction, not a
// client that silently sends unauthenticated calls: a service that stops
// authenticating its downstream calls looks healthy while every call fails.
type Source struct {
	tokenURL     string
	clientID     string
	clientSecret string
	client       *http.Client

	mu      sync.Mutex
	token   string
	expires time.Time
}

// FromEnv builds a Source from MARKET_OIDC_ISSUER,
// MARKET_SERVICE_CLIENT_ID and MARKET_SERVICE_CLIENT_SECRET.
func FromEnv(get func(string) string) (*Source, error) {
	issuer := strings.TrimSpace(get("MARKET_OIDC_ISSUER"))
	clientID := strings.TrimSpace(get("MARKET_SERVICE_CLIENT_ID"))
	secret := strings.TrimSpace(get("MARKET_SERVICE_CLIENT_SECRET"))
	if issuer == "" || clientID == "" || secret == "" {
		return nil, errors.New(
			"servicecall: MARKET_OIDC_ISSUER, MARKET_SERVICE_CLIENT_ID and MARKET_SERVICE_CLIENT_SECRET are required")
	}
	tokenURL := strings.TrimSpace(get("MARKET_OIDC_TOKEN_URL"))
	if tokenURL == "" {
		tokenURL = strings.TrimSuffix(issuer, "/") + "/protocol/openid-connect/token"
	}
	return &Source{
		tokenURL:     tokenURL,
		clientID:     clientID,
		clientSecret: secret,
		client:       &http.Client{Timeout: 5 * time.Second},
	}, nil
}

// Token returns a cached token or fetches a new one.
func (s *Source) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" && time.Now().Before(s.expires) {
		return s.token, nil
	}

	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {s.clientID},
		"client_secret": {s.clientSecret},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.tokenURL,
		strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("servicecall: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	client := s.client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("servicecall: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return "", fmt.Errorf("servicecall: read: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		// The body may carry an error description, but never the request:
		// the request contains the client secret.
		return "", fmt.Errorf("servicecall: token endpoint HTTP %d", resp.StatusCode)
	}

	var doc struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", fmt.Errorf("servicecall: parse: %w", err)
	}
	if doc.AccessToken == "" {
		return "", errors.New("servicecall: token endpoint returned no access_token")
	}
	if doc.ExpiresIn <= 0 {
		return "", errors.New("servicecall: token endpoint returned no lifetime")
	}

	s.token = doc.AccessToken
	s.expires = time.Now().Add(time.Duration(doc.ExpiresIn)*time.Second - tokenLifetimeMargin)
	return s.token, nil
}

// UnaryClientInterceptor attaches the service token to every outbound call.
//
// It replaces any Authorization value the caller supplied instead of appending
// one: a caller must not be able to name itself, and two Authorization values
// are rejected downstream anyway. Other metadata survives.
func (s *Source) UnaryClientInterceptor() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		token, err := s.Token(ctx)
		if err != nil {
			// Abort rather than call unauthenticated. A downstream service
			// that requires a token would reject the call anyway; failing here
			// keeps the failure at the source.
			return err
		}
		return InterceptorWithToken(token)(ctx, method, req, reply, cc, invoker, opts...)
	}
}

// InterceptorWithToken attaches an already-fetched token. It exists for
// callers that hold a token function rather than a Source; the replace-not-
// append rule is the same.
func InterceptorWithToken(token string) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		md, _ := metadata.FromOutgoingContext(ctx)
		md = md.Copy()
		md.Set("authorization", "Bearer "+token)
		return invoker(metadata.NewOutgoingContext(ctx, md), method, req, reply, cc, opts...)
	}
}

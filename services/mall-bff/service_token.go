// service_token.go：BFF 调下游 gRPC 时出示的服务身份。
//
// 下游 mall-goods / mall-order 现在要求每个业务调用带一个已验证的 token
// （见 libs/go/authcontext）。BFF 用 Keycloak 的 client-credentials 换一个
// 短期 token，而不是共享一个静态密钥：token 有 audience 和过期时间，能撤销，
// 而且下游能从中读到"谁在调用"。
//
// token 缓存在进程内，提前 30 秒过期，避免临界时刻拿到一个已经过期的 token。
package main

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

var errTokenUnavailable = errors.New("mall-bff: service token unavailable")

// serviceTokenSource exchanges client credentials for an access token and
// caches it until shortly before it expires.
type serviceTokenSource struct {
	tokenURL     string
	clientID     string
	clientSecret string
	client       *http.Client

	mu      sync.Mutex
	token   string
	expires time.Time
}

// tokenLifetimeMargin is subtracted from the advertised lifetime so a token is
// never used in the last moments before it expires.
const tokenLifetimeMargin = 30 * time.Second

// Token returns a cached token or fetches a new one.
func (s *serviceTokenSource) Token(ctx context.Context) (string, error) {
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
		return "", fmt.Errorf("%w: %v", errTokenUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	client := s.client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errTokenUnavailable, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return "", fmt.Errorf("%w: read: %v", errTokenUnavailable, err)
	}
	if resp.StatusCode != http.StatusOK {
		// The body may carry an error description, but never log the request:
		// it holds the client secret.
		return "", fmt.Errorf("%w: token endpoint HTTP %d", errTokenUnavailable, resp.StatusCode)
	}

	var payload struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("%w: parse: %v", errTokenUnavailable, err)
	}
	if payload.AccessToken == "" {
		return "", fmt.Errorf("%w: empty access token", errTokenUnavailable)
	}
	lifetime := time.Duration(payload.ExpiresIn) * time.Second
	if lifetime <= tokenLifetimeMargin {
		// Do not cache something that is already about to expire.
		lifetime = tokenLifetimeMargin
	}
	s.token = payload.AccessToken
	s.expires = time.Now().Add(lifetime - tokenLifetimeMargin)
	return s.token, nil
}

// serviceTokenSourceFromEnv builds a source from MARKET_OIDC_ISSUER,
// MARKET_SERVICE_CLIENT_ID and MARKET_SERVICE_CLIENT_SECRET.
//
// An incomplete environment is an error rather than a client that sends
// unauthenticated calls: a service that silently stops authenticating its
// downstream calls looks healthy while every call fails.
func serviceTokenSourceFromEnv(get func(string) string) (*serviceTokenSource, error) {
	issuer := strings.TrimSpace(get("MARKET_OIDC_ISSUER"))
	clientID := strings.TrimSpace(get("MARKET_SERVICE_CLIENT_ID"))
	secret := strings.TrimSpace(get("MARKET_SERVICE_CLIENT_SECRET"))
	if issuer == "" || clientID == "" || secret == "" {
		return nil, errors.New("mall-bff: MARKET_OIDC_ISSUER, MARKET_SERVICE_CLIENT_ID and MARKET_SERVICE_CLIENT_SECRET are required")
	}
	return &serviceTokenSource{
		tokenURL:     strings.TrimSuffix(issuer, "/") + "/protocol/openid-connect/token",
		clientID:     clientID,
		clientSecret: secret,
		client:       &http.Client{Timeout: 5 * time.Second},
	}, nil
}

// serviceAuthUnaryClient attaches the service token to every outbound call.
//
// It replaces any Authorization value the caller supplied instead of appending
// one: a caller must not be able to name itself, and two Authorization values
// are rejected downstream anyway. Other metadata survives.
func serviceAuthUnaryClient(token func(context.Context) (string, error)) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		tokenValue, err := token(ctx)
		if err != nil {
			// Abort rather than call unauthenticated. A downstream service
			// that requires a token would reject the call anyway; failing here
			// keeps the failure at the source.
			return err
		}
		md, _ := metadata.FromOutgoingContext(ctx)
		md = md.Copy()
		md.Set("authorization", "Bearer "+tokenValue)
		return invoker(metadata.NewOutgoingContext(ctx, md), method, req, reply, cc, opts...)
	}
}

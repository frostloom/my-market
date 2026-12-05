package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// serviceTokenServer is a Keycloak-shaped client-credentials endpoint. It
// counts token requests so caching is observable.
func serviceTokenServer(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		if r.PostForm.Get("grant_type") != "client_credentials" {
			http.Error(w, "wrong grant", http.StatusBadRequest)
			return
		}
		if r.PostForm.Get("client_id") != "mall-bff" || r.PostForm.Get("client_secret") != "s3cret" {
			http.Error(w, "bad client", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "token-" + string(rune('0'+requests.Load())),
			"token_type":   "Bearer",
			"expires_in":   60,
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &requests
}

func TestServiceTokenSourceFetchesAndCaches(t *testing.T) {
	srv, requests := serviceTokenServer(t)
	source := &serviceTokenSource{
		tokenURL:     srv.URL,
		clientID:     "mall-bff",
		clientSecret: "s3cret",
		client:       srv.Client(),
	}

	first, err := source.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	second, err := source.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if first == "" || first != second {
		t.Fatalf("tokens = %q, %q; want the same cached token", first, second)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("token requests = %d, want 1 (the second call must come from cache)", got)
	}
}

func TestServiceTokenSourceRejectsFailedGrant(t *testing.T) {
	srv, _ := serviceTokenServer(t)
	source := &serviceTokenSource{
		tokenURL:     srv.URL,
		clientID:     "mall-bff",
		clientSecret: "wrong",
		client:       srv.Client(),
	}
	if _, err := source.Token(context.Background()); err == nil {
		t.Fatal("a rejected client-credentials grant produced a token")
	}
}

// The interceptor must put the token in Authorization metadata, replacing
// anything the caller supplied: a caller must not be able to name itself.
func TestServiceAuthUnaryClientReplacesAuthorization(t *testing.T) {
	ctx := metadata.NewOutgoingContext(context.Background(),
		metadata.Pairs("authorization", "Bearer attacker", "x-request-id", "r1"))
	invoked := false
	err := serviceAuthUnaryClient(func(context.Context) (string, error) {
		return "service-token", nil
	})(ctx, "/mall.v1.GoodsService/ListGoods", nil, nil, nil,
		func(call context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
			invoked = true
			md, _ := metadata.FromOutgoingContext(call)
			got := md.Get("authorization")
			if len(got) != 1 || got[0] != "Bearer service-token" {
				t.Fatalf("authorization = %v, want one service token", got)
			}
			if md.Get("x-request-id")[0] != "r1" {
				t.Fatalf("unrelated metadata was dropped: %v", md)
			}
			return nil
		})
	if err != nil || !invoked {
		t.Fatalf("err=%v invoked=%v", err, invoked)
	}
}

// If the token source fails, the call must not go out unauthenticated.
func TestServiceAuthUnaryClientFailsClosed(t *testing.T) {
	invoked := false
	err := serviceAuthUnaryClient(func(context.Context) (string, error) {
		return "", errTokenUnavailable
	})(context.Background(), "/mall.v1.GoodsService/ListGoods", nil, nil, nil,
		func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
			invoked = true
			return nil
		})
	if err == nil || invoked {
		t.Fatalf("err=%v invoked=%v; a token failure must abort the call", err, invoked)
	}
}

func TestServiceTokenSourceFromEnv(t *testing.T) {
	env := map[string]string{
		"MARKET_OIDC_ISSUER":             "http://127.0.0.1:8080/realms/my-market",
		"MARKET_SERVICE_CLIENT_ID":       "mall-bff",
		"MARKET_SERVICE_CLIENT_SECRET":   "s3cret",
	}
	source, err := serviceTokenSourceFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("serviceTokenSourceFromEnv: %v", err)
	}
	if source == nil {
		t.Fatal("no source built from a complete environment")
	}
	u, err := url.Parse(source.tokenURL)
	if err != nil || !strings.HasSuffix(u.Path, "/protocol/openid-connect/token") {
		t.Fatalf("token URL = %q", source.tokenURL)
	}

	// A missing secret must be an error, not an unauthenticated client.
	if _, err := serviceTokenSourceFromEnv(func(string) string { return "" }); err == nil {
		t.Fatal("an incomplete environment produced a token source")
	}
}

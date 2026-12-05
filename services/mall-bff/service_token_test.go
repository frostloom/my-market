package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// The token cache and the client-credentials exchange live in
// libs/go/servicecall and are tested there. What this package still owns is the
// wiring: the env names, the URL shape, and the fact that a failure aborts the
// call instead of sending it unauthenticated.

func TestServiceTokenSourceFromEnv(t *testing.T) {
	env := map[string]string{
		"MARKET_OIDC_ISSUER":           "http://127.0.0.1:8080/realms/my-market",
		"MARKET_SERVICE_CLIENT_ID":     "mall-bff",
		"MARKET_SERVICE_CLIENT_SECRET": "s3cret",
	}
	source, err := serviceTokenSourceFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("serviceTokenSourceFromEnv: %v", err)
	}
	if source == nil {
		t.Fatal("no source built from a complete environment")
	}

	// A missing secret must be an error, not an unauthenticated client.
	if _, err := serviceTokenSourceFromEnv(func(string) string { return "" }); err == nil {
		t.Fatal("an incomplete environment produced a token source")
	}
}

// A token that cannot be fetched must abort the call, not send it bare.
func TestServiceAuthUnaryClientFailsClosed(t *testing.T) {
	invoked := false
	err := serviceAuthUnaryClient(func(context.Context) (string, error) {
		return "", context.Canceled
	})(context.Background(), "/mall.v1.GoodsService/ListGoods", nil, nil, nil,
		func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
			invoked = true
			return nil
		})
	if err == nil || invoked {
		t.Fatalf("err=%v invoked=%v; a token failure must abort the call", err, invoked)
	}
}

// The interceptor must replace a caller-supplied Authorization and keep the
// rest of the metadata.
func TestServiceAuthUnaryClientReplacesAuthorization(t *testing.T) {
	ctx := metadata.NewOutgoingContext(context.Background(),
		metadata.Pairs("authorization", "Bearer attacker", "x-request-id", "r1"))
	err := serviceAuthUnaryClient(func(context.Context) (string, error) {
		return "service-token", nil
	})(ctx, "/mall.v1.GoodsService/ListGoods", nil, nil, nil,
		func(call context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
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
	if err != nil {
		t.Fatalf("interceptor: %v", err)
	}
}

// End to end through the BFF's own wiring: the source it builds from a real
// environment fetches a token from a Keycloak-shaped endpoint and the
// interceptor sends it.
func TestServiceTokenSourceEndToEnd(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if err := r.ParseForm(); err != nil || r.PostForm.Get("grant_type") != "client_credentials" {
			http.Error(w, "bad grant", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "token-1", "token_type": "Bearer", "expires_in": 60,
		})
	}))
	t.Cleanup(srv.Close)

	source, err := serviceTokenSourceFromEnv(func(k string) string {
		switch k {
		case "MARKET_OIDC_ISSUER":
			return srv.URL
		case "MARKET_SERVICE_CLIENT_ID":
			return "mall-bff"
		case "MARKET_SERVICE_CLIENT_SECRET":
			return "s3cret"
		}
		return ""
	})
	if err != nil {
		t.Fatalf("serviceTokenSourceFromEnv: %v", err)
	}

	for i := 0; i < 2; i++ {
		if err := source.UnaryClientInterceptor()(context.Background(), "/m", nil, nil, nil,
			func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
				md, _ := metadata.FromOutgoingContext(ctx)
				if got := md.Get("authorization"); len(got) != 1 || got[0] != "Bearer token-1" {
					t.Fatalf("authorization = %v", got)
				}
				return nil
			}); err != nil {
			t.Fatalf("call: %v", err)
		}
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("token requests = %d, want 1 (the second call must come from cache)", got)
	}
}

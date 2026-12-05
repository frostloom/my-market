package servicecall

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// The end-to-end property that matters: a token minted by Source is accepted by
// the server interceptor's verifier. Testing either half alone would pass while
// the pair disagreed on issuer, audience or header shape.
func TestTokenIsAcceptedByTheServerVerifier(t *testing.T) {
	const (
		issuer   = "http://127.0.0.1:8080/realms/my-market"
		audience = "my-market-api"
		kid      = "svc-key"
	)

	key := newSigningKey(t, kid)
	tokenSrv := tokenEndpoint(t, key, issuer, audience, kid)
	jwksSrv := jwksEndpoint(t, key)
	t.Cleanup(tokenSrv.Close)
	t.Cleanup(jwksSrv.Close)

	source := &Source{
		tokenURL:     tokenSrv.URL,
		clientID:     "mall-bff",
		clientSecret: "s3cret",
		client:       tokenSrv.Client(),
	}
	verifier := authcontext.NewVerifier(issuer, audience, authcontext.NewJWKS(jwksSrv.URL))

	var seen authcontext.Principal
	var called bool
	server := authcontext.UnaryServerInterceptor(authcontext.Config{Verifier: verifier})
	handler := func(ctx context.Context, _ any) (any, error) {
		called = true
		seen, _ = authcontext.PrincipalFrom(ctx)
		return "ok", nil
	}

	err := source.UnaryClientInterceptor()(context.Background(), "/mall.v1.Order/GetOrder",
		nil, nil, nil, func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn,
			_ ...grpc.CallOption) error {
			// gRPC hands the outgoing metadata to the server as incoming
			// metadata; reproduce that hop so the server reads what the
			// interceptor actually wrote.
			md, _ := metadata.FromOutgoingContext(ctx)
			incoming := metadata.NewIncomingContext(context.Background(), md)
			_, e := server(incoming, nil, &grpc.UnaryServerInfo{FullMethod: "/mall.v1.Order/GetOrder"}, handler)
			return e
		})

	if err != nil {
		t.Fatalf("call through the pair: %v", err)
	}
	if !called {
		t.Fatal("the handler was never reached")
	}
	if seen.ServiceSubjectID != "commerce-edge-service" {
		t.Fatalf("ServiceSubjectID = %q, want commerce-edge-service", seen.ServiceSubjectID)
	}
	if !seen.IsServiceAccount() {
		t.Fatal("the verified principal is not a service account")
	}
}

// A caller's own Authorization must be replaced, not forwarded: otherwise a
// caller could name itself, or send two values that downstream rejects.
func TestInterceptorReplacesCallerAuthorization(t *testing.T) {
	srv, requests := tokenServer(t)
	source := &Source{tokenURL: srv.URL, clientID: "c", clientSecret: "s", client: srv.Client()}

	var sent []string
	err := source.UnaryClientInterceptor()(metadata.NewOutgoingContext(context.Background(),
		metadata.Pairs("authorization", "Bearer caller-token")), "/m", nil, nil, nil,
		func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
			md, _ := metadata.FromOutgoingContext(ctx)
			sent = md.Get("authorization")
			return nil
		})
	if err != nil {
		t.Fatalf("interceptor: %v", err)
	}
	if len(sent) != 1 || strings.Contains(sent[0], "caller-token") {
		t.Fatalf("authorization = %v, want exactly the service token", sent)
	}
	if requests.Load() != 1 {
		t.Fatalf("token requests = %d, want 1", requests.Load())
	}
}

// A configuration that cannot mint a token must abort the call, not send it
// unauthenticated.
func TestMissingConfigFailsAtConstruction(t *testing.T) {
	for _, env := range []map[string]string{
		{},
		{"MARKET_OIDC_ISSUER": "x"},
		{"MARKET_OIDC_ISSUER": "x", "MARKET_SERVICE_CLIENT_ID": "y"},
	} {
		if _, err := FromEnv(func(k string) string { return env[k] }); err == nil {
			t.Fatalf("FromEnv(%v) = nil error, want an error", env)
		}
	}
}

func TestTokenFailureAbortsTheCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	source := &Source{tokenURL: srv.URL, clientID: "c", clientSecret: "s", client: srv.Client()}

	called := false
	err := source.UnaryClientInterceptor()(context.Background(), "/m", nil, nil, nil,
		func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
			called = true
			return nil
		})
	if err == nil {
		t.Fatal("a failed token fetch did not abort the call")
	}
	if called {
		t.Fatal("the call was sent without a token")
	}
	if errors.Is(err, context.Canceled) {
		t.Fatal("unexpected error shape")
	}
}

// --- fixtures -------------------------------------------------------------

type signingKey struct {
	kid     string
	private *rsa.PrivateKey
}

func newSigningKey(t *testing.T, kid string) signingKey {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return signingKey{kid: kid, private: priv}
}

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (k signingKey) jwksEntry() map[string]any {
	pub := k.private.PublicKey
	return map[string]any{
		"kid": k.kid, "kty": "RSA", "use": "sig", "alg": "RS256",
		"n": b64url(pub.N.Bytes()),
		"e": b64url([]byte{byte(pub.E >> 16), byte(pub.E >> 8), byte(pub.E)}),
	}
}

// tokenServer is a minimal Keycloak-shaped client-credentials endpoint.
func tokenServer(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_ = r.ParseForm()
		if r.PostForm.Get("grant_type") != "client_credentials" {
			http.Error(w, "wrong grant", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "opaque-" + time.Now().Format("150405.000000"),
			"token_type":   "Bearer",
			"expires_in":   60,
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &requests
}

// tokenEndpoint mints a real RS256 service token with the realm's key.
func tokenEndpoint(t *testing.T, key signingKey, issuer, audience, kid string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.PostForm.Get("grant_type") != "client_credentials" {
			http.Error(w, "wrong grant", http.StatusBadRequest)
			return
		}
		header := b64url([]byte(`{"alg":"RS256","typ":"JWT","kid":"` + kid + `"}`))
		claims, _ := json.Marshal(map[string]any{
			"iss": issuer,
			"sub": "a1b2c3d4-service",
			"azp": "commerce-edge-service",
			"aud": []string{audience},
			"exp": time.Now().Add(time.Hour).Unix(),
			"iat": time.Now().Unix(),
			"preferred_username": "service-account-commerce-edge-service",
		})
		input := header + "." + b64url(claims)
		digest := sha256.Sum256([]byte(input))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key.private, crypto.SHA256, digest[:])
		if err != nil {
			http.Error(w, "sign", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": input + "." + b64url(sig),
			"token_type":   "Bearer",
			"expires_in":   3600,
		})
	}))
}

func jwksEndpoint(t *testing.T, keys ...signingKey) *httptest.Server {
	t.Helper()
	entries := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		entries = append(entries, k.jwksEntry())
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": entries})
	}))
}

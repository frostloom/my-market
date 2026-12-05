package authcontext

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// serviceClaims is a client-credentials token as Keycloak mints it: `sub` is
// the service-account user's id, `azp` names the client, and the username is
// service-account-<client>.
func serviceClaims(clientID string, now time.Time) map[string]any {
	return map[string]any{
		"iss":                testIssuer,
		"sub":                "329d073a-d205-4dcf-8a3a-5c698abed180",
		"azp":                clientID,
		"preferred_username": "service-account-" + clientID,
		"aud":                []string{testAudience, "account"},
		"exp":                now.Add(5 * time.Minute).Unix(),
		"iat":                now.Unix(),
	}
}

func serverConfig(t *testing.T, v *Verifier) Config {
	t.Helper()
	return Config{Verifier: v}
}

func callServer(t *testing.T, cfg Config, md metadata.MD, body any) (any, error, *handlerSeen) {
	t.Helper()
	seen := &handlerSeen{}
	ctx := context.Background()
	if md != nil {
		ctx = metadata.NewIncomingContext(ctx, md)
	}
	resp, err := UnaryServerInterceptor(cfg)(ctx, body,
		&grpc.UnaryServerInfo{FullMethod: "/mall.v1.OrderService/GetOrder"}, unaryInvoker(seen))
	return resp, err, seen
}

// TestServerInterceptor is the task's bound RED/GREEN.
//
// The two assertions the plan names are both here: an unsigned call is
// rejected with Unauthenticated, and a valid service token yields a principal
// whose service identity is the calling client.
func TestServerInterceptor(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)
	cfg := serverConfig(t, v)

	// No token at all.
	_, err, seen := callServer(t, cfg, nil, nil)
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("no token: code = %v, want Unauthenticated", status.Code(err))
	}
	if seen.called {
		t.Fatal("no token: handler ran")
	}

	// A valid service token from mall-bff.
	_, err, seen = callServer(t, cfg,
		AuthMetadata(key.sign(t, serviceClaims("mall-bff", v.now()))), nil)
	if err != nil {
		t.Fatalf("valid service token: %v", err)
	}
	if !seen.ok || seen.principal.ServiceSubjectID != "mall-bff" {
		t.Fatalf("principal = %+v, ok=%v; want ServiceSubjectID mall-bff", seen.principal, seen.ok)
	}
	if !seen.principal.IsServiceAccount() {
		t.Fatal("a client-credentials token was not recognised as a service account")
	}
}

// Health checks and reflection must stay reachable without a credential:
// a liveness probe that needs an OAuth token is a liveness probe that fails
// exactly when the identity provider is the thing that is down.
func TestServerInterceptorAllowsAnonymousMethods(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)
	cfg := Config{Verifier: v, Anonymous: map[string]bool{
		"/grpc.health.v1.Health/Check": true,
		"/grpc.health.v1.Health/Watch": true,
	}}

	for _, method := range []string{"/grpc.health.v1.Health/Check", "/grpc.health.v1.Health/Watch"} {
		seen := &handlerSeen{}
		_, err := UnaryServerInterceptor(cfg)(context.Background(), nil,
			&grpc.UnaryServerInfo{FullMethod: method}, unaryInvoker(seen))
		if err != nil {
			t.Errorf("%s: %v, want anonymous access", method, err)
		}
		if !seen.called {
			t.Errorf("%s: handler did not run", method)
		}
	}

	// A business method is still protected.
	_, err, seen := callServer(t, cfg, nil, nil)
	if status.Code(err) != codes.Unauthenticated || seen.called {
		t.Fatalf("business method with no token: code=%v called=%v", status.Code(err), seen.called)
	}
}

func TestServerInterceptorRejectsWrongAudience(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)

	claims := serviceClaims("mall-bff", v.now())
	claims["aud"] = []string{"some-other-api"}
	_, err, seen := callServer(t, serverConfig(t, v), AuthMetadata(key.sign(t, claims)), nil)
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("code = %v, want Unauthenticated", status.Code(err))
	}
	if seen.called {
		t.Fatal("handler ran for a wrong-audience token")
	}
}

func TestServerInterceptorRejectsExpired(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)

	claims := serviceClaims("mall-bff", v.now())
	claims["exp"] = v.now().Add(-time.Minute).Unix()
	_, err, seen := callServer(t, serverConfig(t, v), AuthMetadata(key.sign(t, claims)), nil)
	if status.Code(err) != codes.Unauthenticated || seen.called {
		t.Fatalf("code=%v called=%v, want Unauthenticated and no handler", status.Code(err), seen.called)
	}
}

// A caller cannot become a different service by naming it in the token: the
// signature is what makes the claim true, and a token signed by the realm for
// mall-bff is the only thing that yields mall-bff.
func TestServerInterceptorRejectsForgedServicePrincipal(t *testing.T) {
	key := newSigningKey(t, testKID)
	rogue := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)

	// Claims say mall-bff, but the signature is not the realm's.
	forged := rogue.sign(t, serviceClaims("mall-bff", v.now()))
	_, err, seen := callServer(t, serverConfig(t, v), AuthMetadata(forged), nil)
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("forged token: code = %v, want Unauthenticated", status.Code(err))
	}
	if seen.called {
		t.Fatal("handler ran for a forged service principal")
	}

	// And a valid token's service id comes from azp, not from anything the
	// caller can set in the request body.
	_, err, seen = callServer(t, serverConfig(t, v),
		AuthMetadata(key.sign(t, serviceClaims("mall-bff", v.now()))),
		map[string]any{"service_principal": "mall-order"})
	if err != nil {
		t.Fatalf("valid token: %v", err)
	}
	if seen.principal.ServiceSubjectID != "mall-bff" {
		t.Fatalf("ServiceSubjectID = %q, want mall-bff from the token", seen.principal.ServiceSubjectID)
	}
}

// Two Authorization values in metadata means the caller named two identities.
// There is no rule that makes picking one safe, so the call is rejected.
func TestServerInterceptorRejectsDuplicateAuthorization(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)

	md := metadata.Pairs(
		"authorization", "Bearer "+key.sign(t, serviceClaims("mall-bff", v.now())),
		"authorization", "Bearer "+key.sign(t, serviceClaims("mall-order", v.now())),
	)
	_, err, seen := callServer(t, serverConfig(t, v), md, nil)
	if status.Code(err) != codes.Unauthenticated || seen.called {
		t.Fatalf("code=%v called=%v, want Unauthenticated and no handler", status.Code(err), seen.called)
	}
}

// A request body naming a subject must not become the caller's identity.
func TestServerInterceptorIgnoresBodyIdentity(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)

	type forged struct {
		BuyerSubjectID string
		WorkspaceID    string
		MerchantID     int64
		ShopID         int64
	}
	_, err, seen := callServer(t, serverConfig(t, v),
		AuthMetadata(key.sign(t, claimsFor("customer-1", v.now()))),
		forged{BuyerSubjectID: "attacker", WorkspaceID: "ws-evil", MerchantID: 9, ShopID: 9})
	if err != nil {
		t.Fatalf("valid token: %v", err)
	}
	if seen.principal.SubjectID != "customer-1" {
		t.Fatalf("SubjectID = %q, want the token's customer-1", seen.principal.SubjectID)
	}
	if seen.principal.ServiceSubjectID != "" {
		t.Fatalf("a human token reported a service identity %q", seen.principal.ServiceSubjectID)
	}
}

// A human token carries an azp too (the web client that requested it). It
// must not be mistaken for a service identity, or every customer would arrive
// looking like a service account.
func TestServerInterceptorHumanTokenHasNoServiceIdentity(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)

	claims := claimsFor("customer-1", v.now())
	claims["azp"] = "commerce-edge"
	claims["preferred_username"] = "smoke-customer"

	_, err, seen := callServer(t, serverConfig(t, v), AuthMetadata(key.sign(t, claims)), nil)
	if err != nil {
		t.Fatalf("valid human token: %v", err)
	}
	if seen.principal.ServiceAccount {
		t.Fatal("a human token was classified as a service account")
	}
	if seen.principal.ServiceSubjectID != "" {
		t.Fatalf("ServiceSubjectID = %q, want empty for a human principal",
			seen.principal.ServiceSubjectID)
	}
}

// An unconfigured interceptor must not be installable by accident: nil
// verifier means the configuration is wrong, and failing closed is the only
// safe reading.
func TestServerInterceptorNilVerifierFailsClosed(t *testing.T) {
	_, err, seen := callServer(t, Config{}, nil, nil)
	if status.Code(err) != codes.Unauthenticated || seen.called {
		t.Fatalf("code=%v called=%v, want Unauthenticated and no handler", status.Code(err), seen.called)
	}
}

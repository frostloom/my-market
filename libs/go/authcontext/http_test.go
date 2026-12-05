package authcontext

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// handlerSeen records what the downstream handler observed, so a test can
// assert on the identity the handler was given rather than on the middleware's
// return value alone.
type handlerSeen struct {
	called    bool
	principal Principal
	ok        bool
	ctx       context.Context
}

func httpMiddleware(t *testing.T, v *Verifier) (http.Handler, *handlerSeen) {
	t.Helper()
	seen := &handlerSeen{}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.called = true
		seen.principal, seen.ok = PrincipalFrom(r.Context())
		seen.ctx = r.Context()
		w.WriteHeader(http.StatusOK)
	})
	return v.HTTPMiddleware(next), seen
}

func doRequest(h http.Handler, headers map[string][]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/orders", nil)
	for k, vs := range headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHTTPMiddlewareAttachesVerifiedPrincipal(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)
	h, seen := httpMiddleware(t, v)

	rec := doRequest(h, map[string][]string{
		"Authorization": {"Bearer " + key.sign(t, claimsFor("customer-1", v.now()))},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !seen.called || !seen.ok {
		t.Fatal("handler did not receive a principal")
	}
	if seen.principal.SubjectID != "customer-1" {
		t.Fatalf("SubjectID = %q, want customer-1", seen.principal.SubjectID)
	}
}

func TestHTTPMiddlewareRejectsMissingAndMalformedCredentials(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)
	h, seen := httpMiddleware(t, v)

	cases := map[string]map[string][]string{
		"no header":            {},
		"basic auth":           {"Authorization": {"Basic dXNlcjpwYXNz"}},
		"bearer with no token": {"Authorization": {"Bearer "}},
	}
	for name, headers := range cases {
		seen.called = false
		rec := doRequest(h, headers)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", name, rec.Code)
		}
		if seen.called {
			t.Errorf("%s: handler ran for an unauthenticated request", name)
		}
	}

	// Two *valid* tokens for different subjects. A request that names two
	// identities has no verified identity; accepting the first would let a
	// caller choose which of two sessions it acts as by ordering headers.
	seen.called = false
	rec := doRequest(h, map[string][]string{
		"Authorization": {
			"Bearer " + key.sign(t, claimsFor("customer-1", v.now())),
			"Bearer " + key.sign(t, claimsFor("customer-2", v.now())),
		},
	})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("two valid tokens: status = %d, want 401", rec.Code)
	}
	if seen.called {
		t.Error("two valid tokens: handler ran")
	}
}

// A request may carry a token and also a body field naming a different
// subject. The body field is what the caller chose; only the token decides.
func TestHTTPMiddlewareIdentityComesFromTokenNotRequest(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)
	h, seen := httpMiddleware(t, v)

	req := httptest.NewRequest(http.MethodPost, "/api/orders?buyer_subject_id=attacker", nil)
	req.Header.Set("Authorization", "Bearer "+key.sign(t, claimsFor("customer-1", v.now())))
	req.Header.Set("X-Subject-Id", "attacker")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if seen.principal.SubjectID != "customer-1" {
		t.Fatalf("SubjectID = %q, want the token's customer-1, not the request's attacker",
			seen.principal.SubjectID)
	}
}

func TestPrincipalRoundTrip(t *testing.T) {
	if _, ok := PrincipalFrom(context.Background()); ok {
		t.Fatal("a bare context reported a principal")
	}
	want := Principal{SubjectID: "s", PlatformRoles: []string{"customer"}}
	got, ok := PrincipalFrom(WithPrincipal(context.Background(), want))
	if !ok || got.SubjectID != "s" {
		t.Fatalf("round trip = %+v, %v", got, ok)
	}
}

// --- gRPC ---------------------------------------------------------------

func unaryInvoker(seen *handlerSeen) grpc.UnaryHandler {
	return func(ctx context.Context, req any) (any, error) {
		seen.called = true
		seen.principal, seen.ok = PrincipalFrom(ctx)
		return "ok", nil
	}
}

func callUnary(t *testing.T, v *Verifier, md metadata.MD) (error, *handlerSeen) {
	t.Helper()
	seen := &handlerSeen{}
	ctx := context.Background()
	if md != nil {
		ctx = metadata.NewIncomingContext(ctx, md)
	}
	_, err := v.UnaryServerInterceptor()(ctx, nil,
		&grpc.UnaryServerInfo{FullMethod: "/mall.v1.OrderService/GetOrder"}, unaryInvoker(seen))
	return err, seen
}

func TestGRPCUnaryInterceptorAttachesPrincipal(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)

	err, seen := callUnary(t, v, AuthMetadata(key.sign(t, claimsFor("customer-1", v.now()))))
	if err != nil {
		t.Fatalf("interceptor: %v", err)
	}
	if !seen.ok || seen.principal.SubjectID != "customer-1" {
		t.Fatalf("handler principal = %+v, ok=%v", seen.principal, seen.ok)
	}
}

func TestGRPCUnaryInterceptorRejectsUnauthenticated(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)

	cases := map[string]metadata.MD{
		"no metadata":            nil,
		"no authorization":       metadata.Pairs("x-request-id", "r1"),
		"basic auth":             metadata.Pairs("authorization", "Basic dXNlcjpwYXNz"),
		"two authorization keys": metadata.Pairs("authorization", "Bearer a", "authorization", "Bearer b"),
		"bad token":              metadata.Pairs("authorization", "Bearer not-a-jwt"),
	}
	for name, md := range cases {
		err, seen := callUnary(t, v, md)
		if status.Code(err) != codes.Unauthenticated {
			t.Errorf("%s: code = %v, want Unauthenticated", name, status.Code(err))
		}
		if seen.called {
			t.Errorf("%s: handler ran for an unauthenticated call", name)
		}
	}
}

// The error the caller sees must not reveal why verification failed.
func TestGRPCRejectionDoesNotLeakReason(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)

	expired := claimsFor("customer-1", v.now())
	expired["exp"] = v.now().Add(-time.Hour).Unix()

	err, _ := callUnary(t, v, AuthMetadata(key.sign(t, expired)))
	msg := status.Convert(err).Message()
	if msg != "unauthenticated" {
		t.Fatalf("message = %q, want the generic %q", msg, "unauthenticated")
	}
}

// A handler receives the caller's identity only from metadata, never from the
// request message, which is what the caller controls.
func TestGRPCInterceptorIgnoresBodyIdentity(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)

	type forgedRequest struct{ BuyerSubjectID string }
	seen := &handlerSeen{}
	handler := func(ctx context.Context, req any) (any, error) {
		seen.principal, seen.ok = PrincipalFrom(ctx)
		return nil, nil
	}
	ctx := metadata.NewIncomingContext(context.Background(),
		AuthMetadata(key.sign(t, claimsFor("customer-1", v.now()))))
	if _, err := v.UnaryServerInterceptor()(ctx, forgedRequest{BuyerSubjectID: "attacker"},
		&grpc.UnaryServerInfo{FullMethod: "/mall.v1.OrderService/ListOrders"}, handler); err != nil {
		t.Fatalf("interceptor: %v", err)
	}
	if !seen.ok || seen.principal.SubjectID != "customer-1" {
		t.Fatalf("principal = %+v, ok=%v; want the token's subject", seen.principal, seen.ok)
	}
}

func TestBearerTokenParsing(t *testing.T) {
	good := []string{"Bearer abc"}
	if got, err := bearerToken(good); err != nil || got != "abc" {
		t.Fatalf("bearerToken(%v) = %q, %v", good, got, err)
	}
	// Case-insensitive scheme, as RFC 6750 requires.
	if got, err := bearerToken([]string{"bearer abc"}); err != nil || got != "abc" {
		t.Fatalf("lowercase scheme: %q, %v", got, err)
	}
	for _, bad := range [][]string{nil, {}, {""}, {"Bearer"}, {"Bearer "}, {"Token abc"}, {"a", "b"}} {
		if _, err := bearerToken(bad); err == nil {
			t.Errorf("bearerToken(%v) accepted a malformed header", bad)
		}
	}
}

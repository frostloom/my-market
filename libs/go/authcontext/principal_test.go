package authcontext

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testIssuer   = "http://127.0.0.1:8080/realms/my-market"
	testAudience = "my-market-api"
	testKID      = "test-key-1"
)

// signingKey is a keypair plus the JWKS entry that publishes its public half.
type signingKey struct {
	kid     string
	private *rsa.PrivateKey
}

func newSigningKey(t *testing.T, kid string) signingKey {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	return signingKey{kid: kid, private: priv}
}

func b64url(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

// jwksEntry publishes the public half in the shape Keycloak emits.
func (k signingKey) jwksEntry() map[string]any {
	pub := k.private.PublicKey
	return map[string]any{
		"kid": k.kid,
		"kty": "RSA",
		"use": "sig",
		"alg": "RS256",
		"n":   b64url(pub.N.Bytes()),
		"e":   b64url(bigEndian(pub.E)),
	}
}

func bigEndian(v int) []byte {
	// RSA public exponents are small; the standard encoding is the minimal
	// big-endian bytes, and 65537 is the only value Keycloak uses.
	return []byte{byte(v >> 16), byte(v >> 8), byte(v)}
}

// sign builds an RS256 JWT. The claims map is encoded as-is.
func (k signingKey) sign(t *testing.T, claims map[string]any) string {
	t.Helper()
	header, err := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": k.kid})
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	signingInput := b64url(header) + "." + b64url(payload)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k.private, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return signingInput + "." + b64url(sig)
}

// jwksServer serves the given keys and counts requests, so caching is
// observable rather than assumed.
func jwksServer(t *testing.T, keys ...signingKey) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var fetches atomic.Int64
	entries := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		entries = append(entries, k.jwksEntry())
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": entries})
	}))
	t.Cleanup(srv.Close)
	return srv, &fetches
}

// claimsFor is a valid end-user token's claim set.
func claimsFor(subject string, now time.Time) map[string]any {
	return map[string]any{
		"iss": testIssuer,
		"sub": subject,
		"aud": []string{testAudience, "account"},
		"exp": now.Add(5 * time.Minute).Unix(),
		"iat": now.Unix(),
		"realm_access": map[string]any{
			"roles": []string{"customer", "merchant-user"},
		},
	}
}

func newTestVerifier(t *testing.T, srv *httptest.Server) *Verifier {
	t.Helper()
	v := NewVerifier(testIssuer, testAudience, NewJWKS(srv.URL))
	v.now = func() time.Time { return time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC) }
	return v
}

// TestVerify is the task's bound RED/GREEN: a token signed by the realm's key,
// with the realm's issuer and audience, yields a verified principal.
func TestVerify(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)
	now := v.now()

	token := key.sign(t, claimsFor("customer-1", now))

	principal, err := v.Verify(context.Background(), token)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if principal.SubjectID != "customer-1" {
		t.Fatalf("SubjectID = %q, want customer-1", principal.SubjectID)
	}
}

func TestVerifyMapsOnlyPlatformRoles(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)
	now := v.now()

	claims := claimsFor("customer-1", now)
	claims["realm_access"] = map[string]any{
		"roles": []string{"customer", "merchant-user", "offline_access", "uma_authorization", "OWNER", "mfa-required"},
	}
	principal, err := v.Verify(context.Background(), key.sign(t, claims))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	// Only the four realm roles survive; a shop role smuggled into the token
	// must not become a platform role, and mfa-required is the browser flow's
	// marker — it authorizes nothing.
	want := []string{"customer", "merchant-user"}
	if strings.Join(principal.PlatformRoles, ",") != strings.Join(want, ",") {
		t.Fatalf("PlatformRoles = %v, want %v", principal.PlatformRoles, want)
	}
}

func TestVerifyRejectsBadSignature(t *testing.T) {
	key := newSigningKey(t, testKID)
	other := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)

	// Signed by a key the JWKS does not publish, under the published kid.
	token := other.sign(t, claimsFor("customer-1", v.now()))
	if _, err := v.Verify(context.Background(), token); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("err = %v, want ErrInvalidToken", err)
	}
}

func TestVerifyRejectsWrongIssuer(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)
	claims := claimsFor("customer-1", v.now())
	claims["iss"] = "http://evil.example/realms/my-market"

	if _, err := v.Verify(context.Background(), key.sign(t, claims)); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("err = %v, want ErrInvalidToken", err)
	}
}

func TestVerifyRejectsWrongAudience(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)
	claims := claimsFor("customer-1", v.now())
	claims["aud"] = []string{"some-other-api"}

	if _, err := v.Verify(context.Background(), key.sign(t, claims)); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("err = %v, want ErrInvalidToken", err)
	}
}

func TestVerifyRejectsExpired(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)
	claims := claimsFor("customer-1", v.now())
	claims["exp"] = v.now().Add(-time.Minute).Unix()

	if _, err := v.Verify(context.Background(), key.sign(t, claims)); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("err = %v, want ErrInvalidToken", err)
	}
}

// The algorithm pin is defense in depth: RSA verification rejects an HMAC
// signature anyway, so the token is refused either way. What the pin changes
// is *when*: a token whose header names an algorithm this verifier does not
// implement must be refused before any key is looked up, so a flood of such
// tokens cannot be turned into JWKS fetches against the realm.
func TestVerifyRejectsNonRS256BeforeLookingUpKeys(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, fetches := jwksServer(t, key)
	v := newTestVerifier(t, srv)

	claims, _ := json.Marshal(claimsFor("customer-1", v.now()))
	for _, alg := range []string{"none", "HS256", "ES256", "RS512"} {
		header := b64url([]byte(`{"alg":"` + alg + `","typ":"JWT","kid":"` + testKID + `"}`))
		token := header + "." + b64url(claims) + "." + b64url([]byte("signature"))
		if _, err := v.Verify(context.Background(), token); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("alg=%s: err = %v, want ErrInvalidToken", alg, err)
		}
	}
	if got := fetches.Load(); got != 0 {
		t.Fatalf("JWKS fetches = %d, want 0: a rejected algorithm must not reach the key source", got)
	}
}

// The verifier implements RS256 and nothing else. This guards against a future
// change that adds HMAC support keyed on the public key — the shape of the
// classic key-confusion attack.
func TestVerifyRejectsHMACSignature(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)

	claims, _ := json.Marshal(claimsFor("customer-1", v.now()))
	pubDER, err := x509.MarshalPKIXPublicKey(&key.private.PublicKey)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	header := b64url([]byte(`{"alg":"HS256","typ":"JWT","kid":"` + testKID + `"}`))
	input := header + "." + b64url(claims)
	mac := hmac.New(sha256.New, pubDER)
	mac.Write([]byte(input))
	hmacToken := input + "." + b64url(mac.Sum(nil))
	if _, err := v.Verify(context.Background(), hmacToken); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("alg=HS256: err = %v, want ErrInvalidToken", err)
	}
	// And the forgery must be a valid HMAC, or the check above proves nothing.
	check := hmac.New(sha256.New, pubDER)
	check.Write([]byte(input))
	if !hmac.Equal(check.Sum(nil), mac.Sum(nil)) {
		t.Fatal("the HMAC forgery is malformed; the alg-confusion check is vacuous")
	}
}

func TestVerifyRejectsMalformedTokens(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)

	for _, token := range []string{"", "not-a-jwt", "a.b", "a.b.c.d"} {
		if _, err := v.Verify(context.Background(), token); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("token %q: err = %v, want ErrInvalidToken", token, err)
		}
	}
}

// An unknown kid must fail closed: a token claiming a key the realm does not
// publish is not "probably fine", it is unverifiable.
func TestJWKSUnknownKidFailsClosed(t *testing.T) {
	key := newSigningKey(t, testKID)
	rogue := newSigningKey(t, "rogue-key")
	srv, _ := jwksServer(t, key)
	v := newTestVerifier(t, srv)

	if _, err := v.Verify(context.Background(), rogue.sign(t, claimsFor("customer-1", v.now()))); err == nil {
		t.Fatal("a token signed by an unpublished kid was accepted")
	}
}

// An unknown kid must not turn the verifier into an amplifier against the
// realm. A burst of tokens with random kids would otherwise cause one JWKS
// fetch per request — a 5s network call under the cache lock — which is a
// denial of service that any unauthenticated client can trigger. The refresh
// attempt itself is rate-limited: within the cooldown an unknown kid fails
// closed without a fetch, and a warm cache still serves.
func TestJWKSUnknownKidRefreshesAtMostOncePerCooldown(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, fetches := jwksServer(t, key)
	v := newTestVerifier(t, srv)
	jwks := v.keys.(*JWKS)
	jwks.now = v.now

	now := v.now()
	if _, err := v.Verify(context.Background(), key.sign(t, claimsFor("customer-1", now))); err != nil {
		t.Fatalf("warm-up Verify: %v", err)
	}
	if got := fetches.Load(); got != 1 {
		t.Fatalf("fetches after warm-up = %d, want 1", got)
	}

	// Ten forged kids in the same second. The first may attempt one refresh;
	// the rest must be refused from the cooldown, not by hitting the network.
	rogue := newSigningKey(t, "rogue-key")
	for i := 0; i < 10; i++ {
		if _, err := v.Verify(context.Background(), rogue.sign(t, claimsFor("customer-1", now))); err == nil {
			t.Fatal("an unknown kid was accepted")
		}
	}
	if got := fetches.Load(); got > 2 {
		t.Fatalf("fetches after 10 unknown-kid verifies = %d, want at most 2 (warm-up + one refresh)", got)
	}

	// A known key still verifies from cache while the cooldown is active.
	if _, err := v.Verify(context.Background(), key.sign(t, claimsFor("customer-1", now))); err != nil {
		t.Fatalf("known key during cooldown: %v", err)
	}
}

// Keycloak being unreachable must not take the service down: a key already
// fetched and still inside the cache window keeps working, and an unknown kid
// still fails closed.
func TestJWKSCachesAndSurvivesProviderOutage(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, fetches := jwksServer(t, key)
	v := newTestVerifier(t, srv)
	now := v.now()

	good := key.sign(t, claimsFor("customer-1", now))
	if _, err := v.Verify(context.Background(), good); err != nil {
		t.Fatalf("first Verify: %v", err)
	}
	if got := fetches.Load(); got != 1 {
		t.Fatalf("JWKS fetches after first Verify = %d, want 1", got)
	}

	// Second call must come from cache, not the network.
	if _, err := v.Verify(context.Background(), good); err != nil {
		t.Fatalf("second Verify: %v", err)
	}
	if got := fetches.Load(); got != 1 {
		t.Fatalf("JWKS fetches after cached Verify = %d, want 1", got)
	}

	srv.Close()

	if _, err := v.Verify(context.Background(), good); err != nil {
		t.Fatalf("Verify with provider down and a cached key: %v", err)
	}

	rogue := newSigningKey(t, "rogue-key")
	if _, err := v.Verify(context.Background(), rogue.sign(t, claimsFor("customer-1", now))); err == nil {
		t.Fatal("an unknown kid was accepted while the provider was down")
	}
}

// A JWKS cache entry is only good for its max age: once stale, an unknown kid
// triggers one refresh, and if the provider is gone the call fails closed.
func TestJWKSRefreshesStaleCacheOnce(t *testing.T) {
	key := newSigningKey(t, testKID)
	srv, fetches := jwksServer(t, key)
	v := newTestVerifier(t, srv)
	now := v.now()
	jwks := v.keys.(*JWKS)
	jwks.now = v.now
	jwks.maxAge = time.Minute

	if _, err := v.Verify(context.Background(), key.sign(t, claimsFor("customer-1", now))); err != nil {
		t.Fatalf("first Verify: %v", err)
	}
	if got := fetches.Load(); got != 1 {
		t.Fatalf("fetches = %d, want 1", got)
	}

	// Move past the cache window and introduce a key the cache lacks.
	newKey := newSigningKey(t, "rotated-key")
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{key.jwksEntry(), newKey.jwksEntry()}})
	})
	jwks.now = func() time.Time { return now.Add(2 * time.Minute) }
	v.now = jwks.now

	if _, err := v.Verify(context.Background(), newKey.sign(t, claimsFor("customer-1", jwks.now()))); err != nil {
		t.Fatalf("Verify after rotation: %v", err)
	}
	if got := fetches.Load(); got != 2 {
		t.Fatalf("fetches after rotation = %d, want 2 (one refresh)", got)
	}
}

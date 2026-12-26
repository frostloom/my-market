// Package authcontext turns a verified credential into a Principal.
//
// The one rule this package exists to enforce: identity comes from a verified
// token and nowhere else. Request bodies, query parameters, headers and
// model output may carry ids, but those are lookups, never authority. Callers
// hold a Principal and use its fields; they must not read a subject id out of
// the request next to it.
//
// Verification is local: the realm's JWKS is fetched and cached, and a token
// is checked against it without a network round trip. Keycloak is never on the
// per-request path — if it goes down, tokens signed by keys already cached
// keep verifying until the cache window ends, and anything the cache cannot
// answer fails closed.
//
// Only RS256 is accepted. The algorithm comes from the token header, which is
// attacker-controlled, so accepting the header's choice is how key-confusion
// attacks work: an attacker signs with HS256 using the public key as the HMAC
// secret, and a verifier that honors "alg" accepts it. Pinning RS256 and
// rejecting everything else removes that whole class.
package authcontext

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrInvalidToken is returned for every rejection. The reason is deliberately
// not part of the error: a caller that can tell "expired" from "bad signature"
// from "unknown kid" and forwards that distinction to the client hands an
// attacker a signing oracle for probing.
var ErrInvalidToken = errors.New("authcontext: invalid token")

// platformRoles is the closed set of realm roles. Anything else in the token's
// realm_access is dropped: offline_access and uma_authorization are Keycloak
// bookkeeping, shop roles (OWNER, STAFF, ...) are domain data that must be
// resolved per request, never trusted from a token, and mfa-required is a
// marker the browser flow's role condition reads — it authorizes nothing, so
// it must not reach an authorization check.
var platformRoles = map[string]struct{}{
	"customer":          {},
	"merchant-user":     {},
	"platform-operator": {},
	"admin":             {},
}

// Principal is a verified identity. Every field comes from a token this
// package validated; none of them may be overwritten from a request.
type Principal struct {
	// SubjectID is the realm's `sub`. It is unique within the issuer.
	SubjectID string
	// Issuer is the realm that issued the token.
	Issuer string
	// Audience is the audience this verifier required.
	Audience string
	// PlatformRoles is the intersection of the token's realm roles and the
	// four platform roles. It never contains shop roles.
	PlatformRoles []string
	// ExpiresAt is the token's expiry, already enforced.
	ExpiresAt time.Time
	// ServiceAccount reports whether this is a service identity rather than
	// a person. Keycloak names these service-account-<client>.
	ServiceAccount bool
	// ServiceSubjectID is the calling service's client id, taken from the
	// token's azp. It is empty for a human principal. The value is derived
	// from a signed claim, so a caller cannot name another service by putting
	// one in a request body.
	ServiceSubjectID string
}

// IsServiceAccount reports whether the principal is a service identity.
func (p Principal) IsServiceAccount() bool { return p.ServiceAccount }

// LocalSubjectID is the stable subject used when no credential is presented.
const LocalSubjectID = "local-user"

// LocalPrincipal is the open local identity used when a request carries no
// credential. It holds every platform role so buyer, merchant and operations
// surfaces all work locally without signing in.
func LocalPrincipal() Principal {
	return Principal{
		SubjectID:     LocalSubjectID,
		Issuer:        "local",
		Audience:      "my-market-api",
		PlatformRoles: []string{"customer", "merchant-user", "platform-operator", "admin"},
		ExpiresAt:     time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
	}
}

// Verifier checks tokens from one issuer for one audience.
type Verifier struct {
	issuer   string
	audience string
	keys     KeySource
	// now is a field so tests can move the clock without sleeping.
	now func() time.Time
}

// KeySource supplies verification keys by kid.
type KeySource interface {
	// Key returns the RSA public key for kid, or an error if it cannot.
	Key(ctx context.Context, kid string) (*rsa.PublicKey, error)
}

// NewVerifier builds a verifier for issuer and audience, reading keys from
// source.
func NewVerifier(issuer, audience string, source KeySource) *Verifier {
	return &Verifier{
		issuer:   strings.TrimSuffix(issuer, "/"),
		audience: audience,
		keys:     source,
		now:      time.Now,
	}
}

// Verify validates token and returns its Principal.
//
// Every rejection returns ErrInvalidToken; the underlying reason is wrapped
// for the logs but must not be surfaced to a client.
func (v *Verifier) Verify(ctx context.Context, token string) (Principal, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Principal{}, fmt.Errorf("%w: not three segments", ErrInvalidToken)
	}

	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
		Typ string `json:"typ"`
	}
	if err := decodeSegment(parts[0], &header); err != nil {
		return Principal{}, fmt.Errorf("%w: header: %v", ErrInvalidToken, err)
	}
	// Pinned algorithm. See the package comment for why the header does not
	// get to choose.
	if header.Alg != "RS256" {
		return Principal{}, fmt.Errorf("%w: algorithm %q not accepted", ErrInvalidToken, header.Alg)
	}
	if header.Kid == "" {
		return Principal{}, fmt.Errorf("%w: no kid", ErrInvalidToken)
	}

	key, err := v.keys.Key(ctx, header.Kid)
	if err != nil {
		return Principal{}, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}

	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return Principal{}, fmt.Errorf("%w: signature encoding: %v", ErrInvalidToken, err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature); err != nil {
		return Principal{}, fmt.Errorf("%w: signature", ErrInvalidToken)
	}

	var claims struct {
		Issuer          string          `json:"iss"`
		Subject         string          `json:"sub"`
		AuthorizedParty string          `json:"azp"`
		Audience        json.RawMessage `json:"aud"`
		Expiry          int64           `json:"exp"`
		RealmAccess     struct {
			Roles []string `json:"roles"`
		} `json:"realm_access"`
		PreferredUsername string `json:"preferred_username"`
	}
	if err := decodeSegment(parts[1], &claims); err != nil {
		return Principal{}, fmt.Errorf("%w: claims: %v", ErrInvalidToken, err)
	}

	if strings.TrimSuffix(claims.Issuer, "/") != v.issuer {
		return Principal{}, fmt.Errorf("%w: issuer", ErrInvalidToken)
	}
	if claims.Subject == "" {
		return Principal{}, fmt.Errorf("%w: no subject", ErrInvalidToken)
	}
	if !audienceContains(claims.Audience, v.audience) {
		return Principal{}, fmt.Errorf("%w: audience", ErrInvalidToken)
	}
	// exp is mandatory: a token without one never expires, and "never
	// expires" is not a property any credential should have.
	if claims.Expiry == 0 {
		return Principal{}, fmt.Errorf("%w: no exp", ErrInvalidToken)
	}
	expiresAt := time.Unix(claims.Expiry, 0)
	if !v.now().Before(expiresAt) {
		return Principal{}, fmt.Errorf("%w: expired", ErrInvalidToken)
	}

	serviceAccount := strings.HasPrefix(claims.PreferredUsername, "service-account-")
	return Principal{
		SubjectID:      claims.Subject,
		Issuer:         v.issuer,
		Audience:       v.audience,
		PlatformRoles:  filterPlatformRoles(claims.RealmAccess.Roles),
		ExpiresAt:      expiresAt,
		ServiceAccount: serviceAccount,
		// azp is the client that requested the token. It is a signed claim, so
		// it names the caller reliably; a human token has an azp too (the web
		// client), so it only becomes a service identity when the username
		// says service-account-.
		ServiceSubjectID: serviceSubject(serviceAccount, claims.AuthorizedParty),
	}, nil
}

// serviceSubject returns azp for a service account and "" for a person.
func serviceSubject(isServiceAccount bool, azp string) string {
	if !isServiceAccount {
		return ""
	}
	return azp
}

func decodeSegment(segment string, into any) error {
	raw, err := base64.RawURLEncoding.DecodeString(segment)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, into)
}

// audienceContains handles both shapes the spec allows: a string, or an array
// of strings.
func audienceContains(raw json.RawMessage, want string) bool {
	if len(raw) == 0 {
		return false
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return single == want
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err != nil {
		return false
	}
	for _, a := range many {
		if a == want {
			return true
		}
	}
	return false
}

func filterPlatformRoles(roles []string) []string {
	out := make([]string, 0, len(roles))
	for _, r := range roles {
		if _, ok := platformRoles[r]; ok {
			out = append(out, r)
		}
	}
	return out
}

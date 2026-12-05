package authcontext

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ErrUnknownKey is returned when the realm does not publish the kid a token
// names. It is distinct from a transport error because the two mean different
// things: an unknown kid is a token this realm never signed, while a transport
// error means the answer is not known yet.
var ErrUnknownKey = errors.New("authcontext: unknown signing key")

// JWKS fetches and caches a realm's signing keys.
//
// The cache is the reason Keycloak is not on the request path. A key fetched
// once is good for maxAge; within that window a token signed by it verifies
// with no network call, and the service survives the realm being down. Once
// stale, the next lookup for a key the cache lacks triggers exactly one
// refresh — not one per request, which would turn a burst of unknown kids into
// a denial of service against the realm.
type JWKS struct {
	url    string
	client *http.Client

	maxAge time.Duration
	// minRefresh is the cooldown between refresh *attempts*. maxAge says how
	// long a fetched key is trusted; minRefresh says how often a miss may cost
	// a network call. Without it, every token with an unknown kid causes a
	// fetch — an unauthenticated client can drive one Keycloak request per
	// request it sends, and the fetch runs under the cache lock, so the same
	// client also serializes every legitimate verification behind it.
	minRefresh time.Duration
	now        func() time.Time

	mu        sync.Mutex
	keys      map[string]*rsa.PublicKey
	fetchedAt time.Time
	// lastAttempt is the time of the most recent refresh attempt, successful
	// or not. A failed attempt must also start the cooldown: otherwise a
	// realm outage turns into one dial per request.
	lastAttempt time.Time
}

// NewJWKS builds a key source backed by the JWKS endpoint at url.
func NewJWKS(url string) *JWKS {
	return &JWKS{
		url:        url,
		client:     &http.Client{Timeout: 5 * time.Second},
		maxAge:     5 * time.Minute,
		minRefresh: 30 * time.Second,
		now:        time.Now,
		keys:       map[string]*rsa.PublicKey{},
	}
}

// Key returns the public key for kid.
func (j *JWKS) Key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	j.mu.Lock()
	defer j.mu.Unlock()

	if key, ok := j.keys[kid]; ok && j.now().Sub(j.fetchedAt) < j.maxAge {
		return key, nil
	}

	// A miss may cost a network call, but only one per cooldown. An unknown
	// kid is indistinguishable from a rotated one until the realm answers, so
	// the first miss refreshes; the next ones within minRefresh fail closed
	// from the cache instead of dialing. Without this, a client that mints
	// tokens with random kids drives one Keycloak fetch per request, each
	// holding the lock every other verification needs.
	if !j.lastAttempt.IsZero() && j.now().Sub(j.lastAttempt) < j.minRefresh {
		if key, ok := j.keys[kid]; ok {
			return key, nil
		}
		return nil, fmt.Errorf("%w: kid %q (refresh cooldown)", ErrUnknownKey, kid)
	}

	// One refresh per call, holding the lock. Concurrent callers wait for the
	// in-flight fetch rather than each issuing their own.
	j.lastAttempt = j.now()
	if err := j.refreshLocked(ctx); err != nil {
		// A known key that is merely stale still works while the realm is
		// unreachable: the alternative is that a realm restart takes every
		// service down with it.
		if key, ok := j.keys[kid]; ok {
			return key, nil
		}
		return nil, err
	}

	if key, ok := j.keys[kid]; ok {
		return key, nil
	}
	return nil, fmt.Errorf("%w: kid %q", ErrUnknownKey, kid)
}

func (j *JWKS) refreshLocked(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, j.url, nil)
	if err != nil {
		return err
	}
	resp, err := j.client.Do(req)
	if err != nil {
		return fmt.Errorf("authcontext: fetch JWKS: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("authcontext: fetch JWKS: HTTP %d", resp.StatusCode)
	}
	// Cap the body: a JWKS is a few kilobytes, and an unbounded read from a
	// misconfigured or hostile endpoint is a memory exhaustion path.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("authcontext: read JWKS: %w", err)
	}

	var doc struct {
		Keys []struct {
			Kid string `json:"kid"`
			Kty string `json:"kty"`
			Use string `json:"use"`
			Alg string `json:"alg"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("authcontext: parse JWKS: %w", err)
	}

	parsed := make(map[string]*rsa.PublicKey, len(doc.Keys))
	for _, k := range doc.Keys {
		// Skip anything that is not an RS256 signing key: encryption keys and
		// other key types are published on the same endpoint.
		if k.Kid == "" || k.Kty != "RSA" {
			continue
		}
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		if k.Alg != "" && k.Alg != "RS256" {
			continue
		}
		key, err := parseRSA(k.N, k.E)
		if err != nil {
			continue
		}
		parsed[k.Kid] = key
	}
	if len(parsed) == 0 {
		return errors.New("authcontext: JWKS has no usable RS256 signing keys")
	}
	j.keys = parsed
	j.fetchedAt = j.now()
	return nil
}

func parseRSA(n, e string) (*rsa.PublicKey, error) {
	modulus, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(n, "="))
	if err != nil {
		return nil, err
	}
	exponent, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(e, "="))
	if err != nil {
		return nil, err
	}
	if len(modulus) == 0 || len(exponent) == 0 || len(exponent) > 4 {
		return nil, errors.New("authcontext: malformed RSA key")
	}
	eInt := 0
	for _, b := range exponent {
		eInt = eInt<<8 | int(b)
	}
	if eInt < 3 || eInt%2 == 0 {
		return nil, errors.New("authcontext: RSA exponent must be odd and at least 3")
	}
	return &rsa.PublicKey{N: new(big.Int).SetBytes(modulus), E: eInt}, nil
}

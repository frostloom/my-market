package a2a

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const (
	// HeaderControlToken is the shared internal service credential header.
	HeaderControlToken = "X-Control-Token"
	// HeaderCallerContext carries the base64url-encoded signed caller context.
	HeaderCallerContext = "X-Agent-Caller-Context"
	// HeaderCallerSignature carries the HMAC-SHA256 hex signature.
	HeaderCallerSignature = "X-Agent-Caller-Signature"
	// HeaderBuyerAuthorization carries the buyer's bearer only on internal
	// server-to-subagent calls that need to act for that buyer. It never enters
	// task inputs, metadata or events.
	HeaderBuyerAuthorization = "X-Buyer-Authorization"

	maxCallerContextLifetime = 15 * time.Minute
	callerContextClockSkew   = 60 * time.Second
)

type buyerTokenKey struct{}

// WithBuyerToken attaches the buyer bearer that a subagent may forward to the
// commerce service. The value is request-scoped and is never persisted.
func WithBuyerToken(ctx context.Context, token string) context.Context {
	token = strings.TrimSpace(token)
	if token == "" {
		return ctx
	}
	return context.WithValue(ctx, buyerTokenKey{}, token)
}

// BuyerTokenFromContext returns the request-scoped buyer bearer, if any.
func BuyerTokenFromContext(ctx context.Context) (string, bool) {
	token, ok := ctx.Value(buyerTokenKey{}).(string)
	if !ok || strings.TrimSpace(token) == "" {
		return "", false
	}
	return token, true
}

// bearerTokenFromHeader extracts a non-empty Bearer credential from an
// internal request header. Missing or malformed values are treated as absent.
func bearerTokenFromHeader(value string) (string, bool) {
	value = strings.TrimSpace(value)
	const prefix = "Bearer "
	if len(value) <= len(prefix) || !strings.EqualFold(value[:len(prefix)], prefix) {
		return "", false
	}
	token := strings.TrimSpace(value[len(prefix):])
	if token == "" {
		return "", false
	}
	return token, true
}

// SignCallerContext encodes c as base64url(JSON) and signs that payload with
// HMAC-SHA256, returning the hex signature.
func SignCallerContext(secret []byte, c CallerContext) (payload, signature string, err error) {
	if len(secret) == 0 {
		return "", "", errors.New("a2a: signing secret is required")
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return "", "", err
	}
	payload = base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(payload))
	signature = hex.EncodeToString(mac.Sum(nil))
	return payload, signature, nil
}

// VerifyCallerContext checks the payload signature and expiration at now.
func VerifyCallerContext(secret []byte, payload, signature string, now time.Time) (CallerContext, error) {
	var zero CallerContext
	if len(secret) == 0 {
		return zero, errors.New("a2a: signing secret is required")
	}
	if payload == "" || signature == "" {
		return zero, errors.New("a2a: caller context headers are required")
	}
	provided, err := hex.DecodeString(signature)
	if err != nil {
		return zero, errors.New("a2a: invalid caller signature")
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(payload))
	expected := mac.Sum(nil)
	if len(provided) != len(expected) || subtle.ConstantTimeCompare(provided, expected) != 1 {
		return zero, errors.New("a2a: invalid caller signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		raw, err = base64.URLEncoding.DecodeString(payload)
	}
	if err != nil {
		return zero, errors.New("a2a: invalid caller context payload")
	}
	var c CallerContext
	if err := decodeStrictJSON(raw, &c); err != nil {
		return zero, errors.New("a2a: invalid caller context payload")
	}
	if c.ExpiresAt < now.Unix() {
		return zero, errors.New("a2a: caller context expired")
	}
	if c.IssuedAt > now.Add(callerContextClockSkew).Unix() {
		return zero, errors.New("a2a: caller context issued in the future")
	}
	if c.ExpiresAt < c.IssuedAt || time.Duration(c.ExpiresAt-c.IssuedAt)*time.Second > maxCallerContextLifetime {
		return zero, errors.New("a2a: caller context lifetime invalid")
	}
	return c, nil
}

// DeriveSecret derives a signing secret from the control plane token when
// AGENT_A2A_SECRET is not explicitly configured.
func DeriveSecret(controlToken string) []byte {
	mac := hmac.New(sha256.New, []byte(controlToken))
	_, _ = mac.Write([]byte("my-market/agent-a2a/caller-context/v1"))
	return mac.Sum(nil)
}

func validControlToken(presented, expected string) bool {
	if presented == "" || expected == "" || len(presented) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(presented), []byte(expected)) == 1
}

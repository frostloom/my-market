package behaviorcollector

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/frostloom/my-market/pkg/analytics"
)

// Principal is the verified identity the handler needs: the realm subject.
//
// It is a narrow copy of authcontext.Principal on purpose. The handler must not
// be able to read anything else out of a token, and the collector must be
// testable without a realm.
type Principal struct {
	SubjectID string
}

// Verifier checks a bearer token and returns the verified principal.
//
// It mirrors authcontext.Verifier so a deployment wires the real one and a test
// wires a fixed one; an implementation that trusts anything else is a bug the
// handler cannot see.
type Verifier interface {
	Verify(ctx context.Context, token string) (Principal, error)
}

// HTTPConfig wires the handler.
type HTTPConfig struct {
	// Verifier is required. A handler built without one fails closed: there is
	// no verified subject, so there is nobody to attribute an event to.
	Verifier Verifier
	// OpenSubjectID, when non-empty, attributes every batch to that subject
	// without requiring a bearer token. main sets the local user in open mode.
	OpenSubjectID string
	Now           func() time.Time
}

// maxBodyBytes bounds the request body. A batch of MaxEvents with declared
// fields fits well under this; anything larger is not a legitimate batch.
const maxBodyBytes = 1 << 20

// batchRequest is the wire shape of POST /v1/events:batch.
//
// There is no subject field: the subject comes from the token and nowhere else.
// server_received_at is accepted only so a client that sends one is not failed
// for it; the value is ignored and replaced with the server clock.
type batchRequest struct {
	Events           []analytics.Envelope `json:"events"`
	ServerReceivedAt string               `json:"server_received_at,omitempty"`
}

// batchResponse reports what happened, including what was lost to an outage.
type batchResponse struct {
	Accepted         int    `json:"accepted"`
	Duplicates       int    `json:"duplicates"`
	BotFiltered      int    `json:"bot_filtered"`
	Buffered         int    `json:"buffered"`
	Dropped          int    `json:"dropped"`
	ServerReceivedAt string `json:"server_received_at"`
	Error            string `json:"error,omitempty"`
}

// HTTPHandler returns POST /v1/events:batch.
//
// Every outcome is a status the client can act on: 401 no verified identity,
// 403 a forged subject, 400 a contract violation, 413 too large, 200 accepted
// (or 202 accepted-but-buffered). A Kafka outage is never one of them: the
// browser does not need to know, and must not retry a batch that was buffered.
func HTTPHandler(collector *Collector, cfg HTTPConfig) http.Handler {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		principal, ok := verifyRequest(r, cfg.Verifier)
		if cfg.OpenSubjectID != "" {
			principal, ok = Principal{SubjectID: cfg.OpenSubjectID}, true
		}
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		var request batchRequest
		decoder := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			writeError(w, http.StatusBadRequest, "the batch is not valid JSON")
			return
		}
		if _, err := decoder.Token(); err != io.EOF {
			writeError(w, http.StatusBadRequest, "trailing data after the batch")
			return
		}

		accepted, err := collector.Collect(r.Context(), principal.SubjectID, request.Events)
		if err != nil {
			writeCollectorError(w, err)
			return
		}

		status := http.StatusOK
		if accepted.Buffered > 0 {
			// The batch was accepted but not yet durable in Kafka. 202 says so
			// without turning an analytics outage into a client error.
			status = http.StatusAccepted
		}
		writeJSON(w, status, batchResponse{
			Accepted:         accepted.Accepted,
			Duplicates:       accepted.Duplicates,
			BotFiltered:      accepted.BotFiltered,
			Buffered:         accepted.Buffered,
			Dropped:          accepted.Dropped,
			ServerReceivedAt: now().UTC().Format(time.RFC3339),
		})
	})
}

// verifyRequest returns the verified principal, or false.
//
// A request with no verifier configured is unauthenticated, not anonymous:
// behaviour collection has no anonymous mode, because an event with no subject
// could never be attributed or consented.
func verifyRequest(r *http.Request, verifier Verifier) (Principal, bool) {
	if verifier == nil {
		return Principal{}, false
	}
	token, ok := bearerToken(r.Header.Values("Authorization"))
	if !ok {
		return Principal{}, false
	}
	principal, err := verifier.Verify(r.Context(), token)
	if err != nil || principal.SubjectID == "" {
		return Principal{}, false
	}
	return principal, true
}

// bearerToken accepts exactly one bearer Authorization header, matching
// authcontext's rule: two headers or a non-bearer header has no verified
// identity.
func bearerToken(values []string) (string, bool) {
	if len(values) != 1 {
		return "", false
	}
	const prefix = "bearer "
	value := values[0]
	if len(value) <= len(prefix) || !equalFoldASCII(value[:len(prefix)], prefix) {
		return "", false
	}
	token := trimSpaceASCII(value[len(prefix):])
	if token == "" {
		return "", false
	}
	return token, true
}

func writeCollectorError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrForeignSubject):
		writeError(w, http.StatusForbidden, "the batch names a subject other than the verified one")
	case errors.Is(err, ErrBatchTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "the batch exceeds the contract maximum")
	default:
		// Every other rejection is a contract violation the client can fix.
		writeError(w, http.StatusBadRequest, err.Error())
	}
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, batchResponse{Error: message})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func trimSpaceASCII(s string) string {
	start, end := 0, len(s)
	for start < end && (s[start] == ' ' || s[start] == '\t' || s[start] == '\r' || s[start] == '\n') {
		start++
	}
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t' || s[end-1] == '\r' || s[end-1] == '\n') {
		end--
	}
	return s[start:end]
}

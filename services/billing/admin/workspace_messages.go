package admin

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/frostloom/my-market/services/billing/store"
)

// RegisterMessageHistory installs the long-term conversation archive read API.
// Subject identity comes only from X-Market-Subject injected by Gateway.
func RegisterMessageHistory(mux *http.ServeMux, st *store.Store, log *slog.Logger) {
	mux.HandleFunc("/ai/assistant/messages", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "GET required")
			return
		}
		subject := workspaceSubject(r)
		if subject == "" {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		q, ok := parseMessageHistoryQuery(w, r)
		if !ok {
			return
		}
		page, err := st.ListSubjectMessageHistory(r.Context(), subject, q)
		if err != nil {
			if errors.Is(err, store.ErrMessageHistoryQuery) || errors.Is(err, store.ErrWorkspaceInvalid) {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			log.Error("assistant messages", "err", err)
			writeErr(w, http.StatusInternalServerError, "messages failed")
			return
		}
		writeJSON(w, http.StatusOK, page)
	})

	mux.HandleFunc("/ai/workspaces/{id}/messages", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "GET required")
			return
		}
		id, ok := parseWorkspaceID(r)
		if !ok {
			writeErr(w, http.StatusBadRequest, "invalid workspace id")
			return
		}
		subject := workspaceSubject(r)
		if subject == "" {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		q, ok := parseMessageHistoryQuery(w, r)
		if !ok {
			return
		}
		page, err := st.ListWorkspaceMessageHistory(r.Context(), id, subject, q)
		if err != nil {
			if errors.Is(err, store.ErrMessageHistoryQuery) {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			workspaceError(w, log, err)
			return
		}
		writeJSON(w, http.StatusOK, page)
	})
}

func parseMessageHistoryQuery(w http.ResponseWriter, r *http.Request) (store.MessageHistoryQuery, bool) {
	values := r.URL.Query()
	q := store.MessageHistoryQuery{
		SessionID: strings.TrimSpace(values.Get("session_id")),
		Role:      strings.TrimSpace(values.Get("role")),
	}
	if utf8.RuneCountInString(q.SessionID) > 64 {
		writeErr(w, http.StatusBadRequest, "session_id is too long")
		return q, false
	}
	if q.Role != "" && q.Role != store.MessageRoleUser && q.Role != store.MessageRoleAssistant {
		writeErr(w, http.StatusBadRequest, "role must be user or assistant")
		return q, false
	}
	if raw := strings.TrimSpace(values.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > store.MessageHistoryMaxLimit {
			writeErr(w, http.StatusBadRequest, "limit must be between 1 and 100")
			return q, false
		}
		q.Limit = n
	}
	if raw := strings.TrimSpace(values.Get("before_id")); raw != "" {
		id, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || id == 0 {
			writeErr(w, http.StatusBadRequest, "invalid before_id")
			return q, false
		}
		q.BeforeID = id
	}
	return q, true
}

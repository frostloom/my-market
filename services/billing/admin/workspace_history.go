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

// RegisterAuditHistory installs the workspace/buyer execution-history read
// API behind Gateway's verified-subject boundary. The subject comes only from
// X-Market-Subject; query parameters narrow results within the authorized scope.
func RegisterAuditHistory(mux *http.ServeMux, st *store.Store, log *slog.Logger) {
	mux.HandleFunc("/ai/assistant/history", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "GET required")
			return
		}
		subject := workspaceSubject(r)
		if subject == "" {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		q, ok := parseAuditHistoryQuery(w, r)
		if !ok {
			return
		}
		page, err := st.ListSubjectAuditHistory(r.Context(), subject, q)
		if err != nil {
			if errors.Is(err, store.ErrAuditHistoryQuery) || errors.Is(err, store.ErrWorkspaceInvalid) {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			log.Error("assistant history", "err", err)
			writeErr(w, http.StatusInternalServerError, "history failed")
			return
		}
		writeJSON(w, http.StatusOK, page)
	})

	mux.HandleFunc("/ai/workspaces/{id}/history", func(w http.ResponseWriter, r *http.Request) {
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
		q, ok := parseAuditHistoryQuery(w, r)
		if !ok {
			return
		}
		page, err := st.ListWorkspaceAuditHistory(r.Context(), id, subject, q)
		if err != nil {
			if errors.Is(err, store.ErrAuditHistoryQuery) {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			workspaceError(w, log, err)
			return
		}
		writeJSON(w, http.StatusOK, page)
	})
}

func parseAuditHistoryQuery(w http.ResponseWriter, r *http.Request) (store.AuditHistoryQuery, bool) {
	values := r.URL.Query()
	q := store.AuditHistoryQuery{
		SessionID: strings.TrimSpace(values.Get("session_id")),
		Tool:      strings.TrimSpace(values.Get("tool")),
	}
	if utf8.RuneCountInString(q.SessionID) > 64 {
		writeErr(w, http.StatusBadRequest, "session_id is too long")
		return q, false
	}
	if utf8.RuneCountInString(q.Tool) > store.AuditHistoryMaxTool {
		writeErr(w, http.StatusBadRequest, "tool is too long")
		return q, false
	}
	if raw := strings.TrimSpace(values.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > store.AuditHistoryMaxLimit {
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

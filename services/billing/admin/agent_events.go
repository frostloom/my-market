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

// RegisterAgentEvents installs the admin read API for A2A task audit events.
// Auth is enforced by Handler's control-plane token wrapper.
func RegisterAgentEvents(mux *http.ServeMux, st *store.Store, log *slog.Logger) {
	mux.HandleFunc("/admin/agent-events", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "GET required")
			return
		}
		q, ok := parseAgentEventsQuery(w, r)
		if !ok {
			return
		}
		page, err := st.ListAgentActionEvents(r.Context(), q)
		if err != nil {
			if errors.Is(err, store.ErrAgentActionEventQuery) {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			log.Error("agent events", "err", err)
			writeErr(w, http.StatusInternalServerError, "agent events failed")
			return
		}
		writeJSON(w, http.StatusOK, page)
	})
}

func parseAgentEventsQuery(w http.ResponseWriter, r *http.Request) (store.AgentActionEventQuery, bool) {
	values := r.URL.Query()
	q := store.AgentActionEventQuery{
		SessionID: strings.TrimSpace(values.Get("session_id")),
		TaskID:    strings.TrimSpace(values.Get("task_id")),
		ActionID:  strings.TrimSpace(values.Get("action_id")),
		AgentID:   strings.TrimSpace(values.Get("agent_id")),
		EventType: strings.TrimSpace(values.Get("event_type")),
	}
	for name, value := range map[string]string{
		"session_id": q.SessionID,
		"task_id":    q.TaskID,
		"action_id":  q.ActionID,
		"agent_id":   q.AgentID,
		"event_type": q.EventType,
	} {
		if utf8.RuneCountInString(value) > 64 {
			writeErr(w, http.StatusBadRequest, name+" is too long")
			return q, false
		}
	}
	if raw := strings.TrimSpace(values.Get("workspace_id")); raw != "" {
		id, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || id == 0 {
			writeErr(w, http.StatusBadRequest, "invalid workspace_id")
			return q, false
		}
		q.WorkspaceID = id
	}
	if raw := strings.TrimSpace(values.Get("before_id")); raw != "" {
		id, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || id == 0 {
			writeErr(w, http.StatusBadRequest, "invalid before_id")
			return q, false
		}
		q.BeforeID = id
	}
	if raw := strings.TrimSpace(values.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > store.AgentActionEventMaxLimit {
			writeErr(w, http.StatusBadRequest, "limit must be between 1 and 200")
			return q, false
		}
		q.Limit = n
	}
	return q, true
}

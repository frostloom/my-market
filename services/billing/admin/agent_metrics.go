package admin

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/frostloom/my-market/services/billing/store"
)

// RegisterAgentMetrics exposes rollout comparison metrics for A2A tasks and
// action lifecycle events. Auth is enforced by Handler's control-plane token
// wrapper; callers pass the window and optional workspace/source filters.
func RegisterAgentMetrics(mux *http.ServeMux, st *store.Store, log *slog.Logger) {
	mux.HandleFunc("/admin/agent-metrics", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "GET required")
			return
		}
		q := r.URL.Query()
		until := time.Now().UTC()
		since := until.Add(-7 * 24 * time.Hour)
		if raw := strings.TrimSpace(q.Get("until")); raw != "" {
			parsed, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "invalid until")
				return
			}
			until = parsed.UTC()
		}
		if raw := strings.TrimSpace(q.Get("since")); raw != "" {
			parsed, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "invalid since")
				return
			}
			since = parsed.UTC()
		}
		if !since.Before(until) {
			writeErr(w, http.StatusBadRequest, "since must be before until")
			return
		}
		var workspaceID uint64
		if raw := strings.TrimSpace(q.Get("workspace_id")); raw != "" {
			id, err := strconv.ParseUint(raw, 10, 64)
			if err != nil || id == 0 {
				writeErr(w, http.StatusBadRequest, "invalid workspace_id")
				return
			}
			workspaceID = id
		}
		source := strings.TrimSpace(q.Get("source"))
		if len(source) > 32 {
			writeErr(w, http.StatusBadRequest, "source is too long")
			return
		}
		metrics, err := st.AgentTaskMetrics(r.Context(), since, until, workspaceID, source)
		if err != nil {
			log.Error("agent metrics", "err", err)
			writeErr(w, http.StatusInternalServerError, "agent metrics failed")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"since":  since.Format(time.RFC3339),
			"until":  until.Format(time.RFC3339),
			"tasks":  metrics.Tasks,
			"events": metrics.Events,
		})
	})
}

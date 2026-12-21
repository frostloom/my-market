package admin

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/frostloom/my-market/services/billing/store"
)

// MarketSubjectHeader is set by the Gateway after it verifies a Keycloak JWT.
// The client cannot supply this header because the Gateway strips and replaces
// it before proxying to the Billing admin control plane.
const MarketSubjectHeader = "X-Market-Subject"

func workspaceSubject(r *http.Request) string {
	return strings.TrimSpace(r.Header.Get(MarketSubjectHeader))
}

func parseWorkspaceID(r *http.Request) (uint64, bool) {
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func workspaceActor(w http.ResponseWriter, r *http.Request) (string, bool) {
	subject := workspaceSubject(r)
	if subject == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return "", false
	}
	return subject, true
}

// workspaceBillingError maps workspace authorization refusals to their HTTP
// status and business validation refusals (an expired voucher, no subscription)
// to 400, matching the existing portal endpoints.
func workspaceBillingError(w http.ResponseWriter, log *slog.Logger, err error) {
	if errors.Is(err, store.ErrWorkspaceInvalid) || errors.Is(err, store.ErrWorkspaceForbidden) ||
		errors.Is(err, store.ErrWorkspaceNotFound) {
		workspaceError(w, log, err)
		return
	}
	writeErr(w, http.StatusBadRequest, err.Error())
}

func workspaceError(w http.ResponseWriter, log *slog.Logger, err error) {
	switch {
	case errors.Is(err, store.ErrWorkspaceInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrWorkspaceForbidden):
		writeErr(w, http.StatusForbidden, err.Error())
	case errors.Is(err, store.ErrWorkspaceNotFound), errors.Is(err, store.ErrWorkspaceKeyMissing):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrWorkspaceConflict), errors.Is(err, store.ErrAccountNameTaken),
		errors.Is(err, store.ErrWorkspaceKeyNameUsed):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, store.ErrWorkspaceKeyLimit):
		writeErr(w, http.StatusBadRequest, err.Error())
	default:
		if log != nil {
			log.Error("workspace request failed", "err", err)
		}
		writeErr(w, http.StatusInternalServerError, "workspace request failed")
	}
}

// RegisterWorkspaces installs the verified-subject workspace API behind the
// Gateway's /api/ai/* JWT boundary. The actor is always MarketSubjectHeader;
// request bodies carry only target objects (workspace name, member subject,
// key name) and never replace the actor identity.
func RegisterWorkspaces(mux *http.ServeMux, st *store.Store, log *slog.Logger) {
	mux.HandleFunc("/ai/workspaces", func(w http.ResponseWriter, r *http.Request) {
		subject, ok := workspaceActor(w, r)
		if !ok {
			return
		}
		switch r.Method {
		case http.MethodGet:
			if _, err := st.EnsurePersonalWorkspace(r.Context(), subject); err != nil {
				workspaceError(w, log, err)
				return
			}
			rows, err := st.ListWorkspaces(r.Context(), subject)
			if err != nil {
				workspaceError(w, log, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"items": rows})
		case http.MethodPost:
			var in struct {
				Name string `json:"name"`
			}
			if !parseBody(w, r, &in) {
				return
			}
			row, err := st.CreateOrganizationWorkspace(r.Context(), subject, in.Name)
			if err != nil {
				workspaceError(w, log, err)
				return
			}
			writeJSON(w, http.StatusOK, row)
		default:
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	})

	mux.HandleFunc("/ai/workspaces/{id}/access", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "GET required")
			return
		}
		id, ok := parseWorkspaceID(r)
		if !ok {
			writeErr(w, http.StatusBadRequest, "invalid workspace id")
			return
		}
		subject, ok := workspaceActor(w, r)
		if !ok {
			return
		}
		access, err := st.WorkspaceAccessFor(r.Context(), id, subject)
		if err != nil {
			workspaceError(w, log, err)
			return
		}
		writeJSON(w, http.StatusOK, access)
	})

	mux.HandleFunc("/ai/workspaces/{id}/overview", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "GET required")
			return
		}
		id, ok := parseWorkspaceID(r)
		if !ok {
			writeErr(w, http.StatusBadRequest, "invalid workspace id")
			return
		}
		subject, ok := workspaceActor(w, r)
		if !ok {
			return
		}
		access, err := st.WorkspaceAccessFor(r.Context(), id, subject)
		if err != nil {
			workspaceError(w, log, err)
			return
		}
		view, err := st.MeOverview(r.Context(), id)
		if err != nil {
			log.Error("workspace overview", "workspace", id, "err", err)
			writeErr(w, http.StatusInternalServerError, "workspace overview failed")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"access": access, "overview": view})
	})

	mux.HandleFunc("/ai/workspaces/{id}/members", func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseWorkspaceID(r)
		if !ok {
			writeErr(w, http.StatusBadRequest, "invalid workspace id")
			return
		}
		actor, ok := workspaceActor(w, r)
		if !ok {
			return
		}
		switch r.Method {
		case http.MethodGet:
			rows, err := st.ListWorkspaceMembers(r.Context(), id, actor)
			if err != nil {
				workspaceError(w, log, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"items": rows})
		case http.MethodPost:
			var in struct {
				SubjectID string `json:"subject_id"`
				Role      string `json:"role"`
			}
			if !parseBody(w, r, &in) {
				return
			}
			if err := st.AddWorkspaceMember(r.Context(), id, actor, strings.TrimSpace(in.SubjectID), in.Role); err != nil {
				workspaceError(w, log, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	})

	mux.HandleFunc("/ai/workspaces/{id}/members/{subject}", func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseWorkspaceID(r)
		if !ok {
			writeErr(w, http.StatusBadRequest, "invalid workspace id")
			return
		}
		actor, ok := workspaceActor(w, r)
		if !ok {
			return
		}
		member := strings.TrimSpace(r.PathValue("subject"))
		switch r.Method {
		case http.MethodPatch:
			var in struct {
				Role string `json:"role"`
			}
			if !parseBody(w, r, &in) {
				return
			}
			if err := st.UpdateWorkspaceMemberRole(r.Context(), id, actor, member, in.Role); err != nil {
				workspaceError(w, log, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		case http.MethodDelete:
			if err := st.RemoveWorkspaceMember(r.Context(), id, actor, member); err != nil {
				workspaceError(w, log, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	})

	mux.HandleFunc("/ai/workspaces/{id}/keys", func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseWorkspaceID(r)
		if !ok {
			writeErr(w, http.StatusBadRequest, "invalid workspace id")
			return
		}
		actor, ok := workspaceActor(w, r)
		if !ok {
			return
		}
		switch r.Method {
		case http.MethodGet:
			rows, err := st.ListWorkspaceAPIKeys(r.Context(), id, actor)
			if err != nil {
				workspaceError(w, log, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"items": rows})
		case http.MethodPost:
			var in struct {
				Name string `json:"name"`
			}
			if !parseBody(w, r, &in) {
				return
			}
			plain, row, err := st.CreateWorkspaceAPIKey(r.Context(), id, actor, in.Name)
			if err != nil {
				workspaceError(w, log, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"key": plain, "item": row})
		default:
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	})

	mux.HandleFunc("/ai/workspaces/{id}/keys/{keyID}", func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseWorkspaceID(r)
		if !ok {
			writeErr(w, http.StatusBadRequest, "invalid workspace id")
			return
		}
		keyID, err := strconv.ParseUint(r.PathValue("keyID"), 10, 64)
		if err != nil || keyID == 0 {
			writeErr(w, http.StatusBadRequest, "invalid key id")
			return
		}
		actor, ok := workspaceActor(w, r)
		if !ok {
			return
		}
		switch r.Method {
		case http.MethodDelete:
			if err := st.DeleteWorkspaceAPIKey(r.Context(), id, actor, keyID); err != nil {
				workspaceError(w, log, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	})

	mux.HandleFunc("/ai/workspaces/{id}/keys/{keyID}/status", func(w http.ResponseWriter, r *http.Request) {
		if !requirePOST(w, r) {
			return
		}
		id, ok := parseWorkspaceID(r)
		if !ok {
			writeErr(w, http.StatusBadRequest, "invalid workspace id")
			return
		}
		keyID, err := strconv.ParseUint(r.PathValue("keyID"), 10, 64)
		if err != nil || keyID == 0 {
			writeErr(w, http.StatusBadRequest, "invalid key id")
			return
		}
		actor, ok := workspaceActor(w, r)
		if !ok {
			return
		}
		var in struct {
			Status *int8 `json:"status"`
		}
		if !parseBody(w, r, &in) {
			return
		}
		if in.Status == nil {
			writeErr(w, http.StatusBadRequest, "status is required")
			return
		}
		if err := st.SetWorkspaceAPIKeyStatus(r.Context(), id, actor, keyID, *in.Status); err != nil {
			workspaceError(w, log, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/ai/workspaces/{id}/redeem", func(w http.ResponseWriter, r *http.Request) {
		if !requirePOST(w, r) {
			return
		}
		id, ok := parseWorkspaceID(r)
		if !ok {
			writeErr(w, http.StatusBadRequest, "invalid workspace id")
			return
		}
		actor, ok := workspaceActor(w, r)
		if !ok {
			return
		}
		var in struct {
			Code string `json:"code"`
		}
		if !parseBody(w, r, &in) {
			return
		}
		if strings.TrimSpace(in.Code) == "" {
			writeErr(w, http.StatusBadRequest, "code is required")
			return
		}
		result, err := st.RedeemWorkspaceVoucher(r.Context(), id, actor, in.Code)
		if err != nil {
			workspaceBillingError(w, log, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})

	mux.HandleFunc("/ai/workspaces/{id}/subscription/cancel", func(w http.ResponseWriter, r *http.Request) {
		if !requirePOST(w, r) {
			return
		}
		id, ok := parseWorkspaceID(r)
		if !ok {
			writeErr(w, http.StatusBadRequest, "invalid workspace id")
			return
		}
		actor, ok := workspaceActor(w, r)
		if !ok {
			return
		}
		var in struct{}
		if !parseBody(w, r, &in) {
			return
		}
		result, err := st.CancelWorkspaceSubscription(r.Context(), id, actor)
		if err != nil {
			workspaceBillingError(w, log, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})

	mux.HandleFunc("/ai/workspaces/{id}/usage", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "GET required")
			return
		}
		id, ok := parseWorkspaceID(r)
		if !ok {
			writeErr(w, http.StatusBadRequest, "invalid workspace id")
			return
		}
		days := 0
		if raw := strings.TrimSpace(r.URL.Query().Get("days")); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 || parsed > 90 {
				writeErr(w, http.StatusBadRequest, "days must be between 1 and 90")
				return
			}
			days = parsed
		}
		actor, ok := workspaceActor(w, r)
		if !ok {
			return
		}
		byActor, err := st.WorkspaceUsageByActor(r.Context(), id, actor, days)
		if err != nil {
			workspaceError(w, log, err)
			return
		}
		byKey, err := st.WorkspaceUsageByKey(r.Context(), id, actor, days)
		if err != nil {
			workspaceError(w, log, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"by_actor": byActor, "by_key": byKey})
	})
}

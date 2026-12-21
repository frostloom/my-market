package admin

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/frostloom/my-market/services/billing/store"
)

func TestWorkspaceErrorsAndBodyLimits(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	t.Run("missing subject is unauthorized", func(t *testing.T) {
		w := httptest.NewRecorder()
		if _, ok := workspaceActor(w, httptest.NewRequest(http.MethodGet, "/ai/workspaces", nil)); ok {
			t.Fatal("missing subject accepted")
		}
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", w.Code)
		}
	})
	t.Run("oversized body is 413", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/ai/workspaces", strings.NewReader(`{"name":"`+strings.Repeat("x", 64<<10)+`"}`))
		var body map[string]any
		if parseBody(w, r, &body) {
			t.Fatal("oversized body accepted")
		}
		if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), "request body too large") {
			t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
		}
	})
	t.Run("malformed json returns generic 400", func(t *testing.T) {
		w := httptest.NewRecorder()
		var body struct {
			Name string `json:"name"`
		}
		r := httptest.NewRequest(http.MethodPost, "/ai/workspaces", strings.NewReader(`{"name":123}`))
		if parseBody(w, r, &body) {
			t.Fatal("type mismatch accepted")
		}
		if w.Code != http.StatusBadRequest || strings.TrimSpace(w.Body.String()) != `{"error":"bad json body"}` {
			t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
		}
	})
	t.Run("trailing json is rejected", func(t *testing.T) {
		w := httptest.NewRecorder()
		var body map[string]any
		r := httptest.NewRequest(http.MethodPost, "/ai/workspaces", strings.NewReader(`{"name":"x"}{"name":"y"}`))
		if parseBody(w, r, &body) {
			t.Fatal("trailing json accepted")
		}
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", w.Code)
		}
	})
	t.Run("trailing oversized body is 413", func(t *testing.T) {
		w := httptest.NewRecorder()
		var body map[string]any
		r := httptest.NewRequest(http.MethodPost, "/ai/workspaces", strings.NewReader(`{"name":"x"}`+strings.Repeat(" ", 64<<10)))
		if parseBody(w, r, &body) {
			t.Fatal("trailing oversized body accepted")
		}
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", w.Code)
		}
	})
	t.Run("usage days rejects invalid values", func(t *testing.T) {
		h := Handler(nil, log, "test")
		for _, raw := range []string{"abc", "0", "-1", "91"} {
			r := httptest.NewRequest(http.MethodGet, "/ai/workspaces/7/usage?days="+raw, nil)
			r.Header.Set("X-Control-Token", "test")
			r.Header.Set("X-Market-Subject", "owner")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "days must be between 1 and 90") {
				t.Fatalf("days=%s status=%d body=%s", raw, w.Code, w.Body.String())
			}
		}
	})
	t.Run("duplicate key name is 409", func(t *testing.T) {
		w := httptest.NewRecorder()
		workspaceError(w, log, store.ErrWorkspaceKeyNameUsed)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "密钥名称已存在") {
			t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
		}
	})
	t.Run("internal error is 500 without raw detail", func(t *testing.T) {
		w := httptest.NewRecorder()
		workspaceError(w, log, errors.New("dial tcp secret.internal:3306 refused"))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", w.Code)
		}
		if strings.Contains(w.Body.String(), "secret.internal") {
			t.Fatalf("internal detail leaked: %s", w.Body.String())
		}
	})
	t.Run("workspace billing maps authorization and business refusals", func(t *testing.T) {
		forbidden := httptest.NewRecorder()
		workspaceBillingError(forbidden, log, store.ErrWorkspaceForbidden)
		if forbidden.Code != http.StatusForbidden {
			t.Fatalf("forbidden status = %d, want 403", forbidden.Code)
		}
		missing := httptest.NewRecorder()
		workspaceBillingError(missing, log, store.ErrWorkspaceNotFound)
		if missing.Code != http.StatusNotFound {
			t.Fatalf("missing status = %d, want 404", missing.Code)
		}
		business := httptest.NewRecorder()
		workspaceBillingError(business, log, errors.New("无生效中的订阅"))
		if business.Code != http.StatusBadRequest || !strings.Contains(business.Body.String(), "无生效中的订阅") {
			t.Fatalf("business status = %d body = %s", business.Code, business.Body.String())
		}
	})
}

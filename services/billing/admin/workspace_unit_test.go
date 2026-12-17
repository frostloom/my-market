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
}

package handler

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func newEventsTestRouter(collectorBase string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	RegisterEvents(router, collectorBase, slog.Default())
	return router
}

func TestEventsProxyForwardsBatchAndBearer(t *testing.T) {
	var gotMethod, gotPath, gotAuth, gotContentType, gotBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotContentType = r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"accepted":0,"buffered":1,"dropped":0}`))
	}))
	defer upstream.Close()

	router := newEventsTestRouter(upstream.URL + "/")
	req := httptest.NewRequest(http.MethodPost, "/api/events", strings.NewReader(`{"events":[]}`))
	req.Header.Set("Authorization", "Bearer buyer-token")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if gotMethod != http.MethodPost || gotPath != "/v1/events:batch" {
		t.Fatalf("upstream = %s %s", gotMethod, gotPath)
	}
	if gotAuth != "Bearer buyer-token" || gotContentType != "application/json" {
		t.Fatalf("headers auth=%q content-type=%q", gotAuth, gotContentType)
	}
	if gotBody != `{"events":[]}` {
		t.Fatalf("body = %q", gotBody)
	}
}

func TestEventsProxyForwardsCollectorErrors(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"the batch is not valid JSON"}`))
	}))
	defer upstream.Close()

	w := httptest.NewRecorder()
	newEventsTestRouter(upstream.URL).ServeHTTP(w,
		httptest.NewRequest(http.MethodPost, "/api/events", strings.NewReader(`{}`)))
	if w.Code != http.StatusBadRequest || w.Body.String() != `{"error":"the batch is not valid JSON"}` {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestEventsProxyRejectsOversizedBatch(t *testing.T) {
	w := httptest.NewRecorder()
	newEventsTestRouter("http://127.0.0.1:1").ServeHTTP(w,
		httptest.NewRequest(http.MethodPost, "/api/events",
			bytes.NewReader(make([]byte, maxBehaviorBatchBytes+1))))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestEventsProxyMapsUnreachableCollectorTo503(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	base := upstream.URL
	upstream.Close()

	w := httptest.NewRecorder()
	newEventsTestRouter(base).ServeHTTP(w,
		httptest.NewRequest(http.MethodPost, "/api/events", strings.NewReader(`{"events":[]}`)))
	if w.Code != http.StatusServiceUnavailable ||
		w.Body.String() != `{"error":"behavior collector unreachable"}` {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

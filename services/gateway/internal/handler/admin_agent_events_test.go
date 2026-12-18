package handler

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestAdminAgentEventsProxyForwardsQueryAndToken(t *testing.T) {
	const token = "agent-events-proxy-control-token"
	SetControlToken(token)
	defer SetControlToken("")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.URL.Path != "/admin/agent-events" {
			t.Errorf("path = %s, want /admin/agent-events", r.URL.Path)
		}
		if got := r.URL.Query().Get("session_id"); got != "sid-1" {
			t.Errorf("session_id = %q, want sid-1", got)
		}
		if got := r.URL.Query().Get("event_type"); got != "tool_call" {
			t.Errorf("event_type = %q, want tool_call", got)
		}
		if got := r.URL.Query().Get("limit"); got != "2" {
			t.Errorf("limit = %q, want 2", got)
		}
		if got := r.Header.Get("X-Control-Token"); got != token {
			t.Errorf("X-Control-Token = %q, want %q", got, token)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"items":[{"id":9,"event_type":"tool_call"}],"has_more":false}`)
	}))
	defer upstream.Close()

	gin.SetMode(gin.TestMode)
	g := gin.New()
	RegisterAdmin(g.Group("/admin"), upstream.URL, "", "", "", slog.Default())
	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/agent-events?session_id=sid-1&event_type=tool_call&limit=2", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
	}
	if got := w.Body.String(); got != `{"items":[{"id":9,"event_type":"tool_call"}],"has_more":false}` {
		t.Fatalf("body = %q", got)
	}
}

func TestAdminKnowledgeProxyForwardsMethodsAndControlToken(t *testing.T) {
	const token = "knowledge-proxy-control-token"
	SetControlToken(token)
	defer SetControlToken("")

	var methods []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method+" "+r.URL.Path)
		if got := r.Header.Get("X-Control-Token"); got != token {
			t.Errorf("X-Control-Token = %q, want %q", got, token)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"items":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	gin.SetMode(gin.TestMode)
	g := gin.New()
	RegisterKnowledgeAdmin(g.Group("/admin"), upstream.URL, slog.Default())

	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/admin/knowledge", nil),
		httptest.NewRequest(http.MethodPost, "/admin/knowledge", strings.NewReader(`{"title":"t"}`)),
		httptest.NewRequest(http.MethodDelete, "/admin/knowledge/KB-001", nil),
	} {
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s status = %d, body=%s", req.Method, req.URL.Path, w.Code, w.Body.String())
		}
	}
	want := []string{"GET /admin/knowledge", "POST /admin/knowledge", "DELETE /admin/knowledge/KB-001"}
	if len(methods) != len(want) {
		t.Fatalf("upstream calls = %v, want %v", methods, want)
	}
	for i := range want {
		if methods[i] != want[i] {
			t.Fatalf("upstream calls = %v, want %v", methods, want)
		}
	}
}

func TestAdminAgentMetricsProxyForwardsWindowAndToken(t *testing.T) {
	const token = "agent-metrics-proxy-control-token"
	SetControlToken(token)
	defer SetControlToken("")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/admin/agent-metrics" || r.URL.Query().Get("source") != "browser" {
			t.Errorf("unexpected upstream request %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		if r.Header.Get("X-Control-Token") != token {
			t.Errorf("control token not forwarded")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"tasks":[],"events":[]}`)
	}))
	defer upstream.Close()

	gin.SetMode(gin.TestMode)
	g := gin.New()
	RegisterAdmin(g.Group("/admin"), upstream.URL, "", "", "", slog.Default())
	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/agent-metrics?source=browser", nil))
	if w.Code != http.StatusOK || w.Body.String() != `{"tasks":[],"events":[]}` {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

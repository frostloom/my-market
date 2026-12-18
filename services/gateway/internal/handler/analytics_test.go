package handler

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/libs/go/authcontext"
)

func newAnalyticsTestRouter(queryBase string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	group := router.Group("/api/analytics")
	group.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(authcontext.WithPrincipal(c.Request.Context(), authcontext.Principal{
			SubjectID:     "ops-1",
			PlatformRoles: []string{"platform-operator"},
		}))
		c.Next()
	})
	RegisterAnalytics(group, queryBase, slog.Default())
	return router
}

func TestAnalyticsProxyForwardsMetricAndQuery(t *testing.T) {
	var gotMethod, gotPath, gotQuery, gotAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery, gotAuth = r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"metric":"ai_request_success_rate","points":[]}`))
	}))
	defer upstream.Close()

	router := newAnalyticsTestRouter(upstream.URL + "/")
	req := httptest.NewRequest(http.MethodGet,
		"/api/analytics/metrics/ai_request_success_rate?from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z&dimensions=provider",
		nil)
	req.Header.Set("Authorization", "Bearer should-not-be-forwarded")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if gotMethod != http.MethodGet || gotPath != "/v1/metrics/ai_request_success_rate" {
		t.Fatalf("upstream = %s %s", gotMethod, gotPath)
	}
	if gotQuery != "from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z&dimensions=provider" {
		t.Fatalf("query = %q", gotQuery)
	}
	if gotAuth != "" {
		t.Fatalf("authorization leaked to query-api: %q", gotAuth)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control = %q", w.Header().Get("Cache-Control"))
	}
	if !strings.Contains(w.Body.String(), `"ai_request_success_rate"`) {
		t.Fatalf("body = %s", w.Body.String())
	}
}

func TestAnalyticsProxyForwardsUpstreamErrors(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"unknown metric"}`))
	}))
	defer upstream.Close()

	router := newAnalyticsTestRouter(upstream.URL)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/analytics/metrics/unknown?from=x&to=y", nil))

	if w.Code != http.StatusNotFound || w.Body.String() != `{"error":"unknown metric"}` {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestAnalyticsProxyMapsUnreachableUpstreamTo502(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	base := upstream.URL
	upstream.Close()

	router := newAnalyticsTestRouter(base)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/analytics/metrics/ai_tokens?from=x&to=y", nil))

	if w.Code != http.StatusBadGateway || w.Body.String() != `{"error":"analytics unreachable"}` {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestAnalyticsProxyMapsTruncatedUpstreamBodyTo502(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte(`{"metric":`))
	}))
	defer upstream.Close()

	router := newAnalyticsTestRouter(upstream.URL)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/analytics/metrics/ai_tokens?from=x&to=y", nil))

	if w.Code != http.StatusBadGateway || w.Body.String() != `{"error":"analytics unreachable"}` {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestAnalyticsProxyServesMetricCatalog(t *testing.T) {
	var gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"metrics":[{"name":"ai_tokens"}]}`))
	}))
	defer upstream.Close()

	router := newAnalyticsTestRouter(upstream.URL)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/analytics/catalog", nil))
	if w.Code != http.StatusOK || gotPath != "/v1/metrics" {
		t.Fatalf("status=%d path=%q body=%s", w.Code, gotPath, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "ai_tokens") {
		t.Fatalf("body=%s", w.Body.String())
	}
}

package handler

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/libs/go/authcontext"
)

func TestAIActionAndTaskProxyForwardRequestContract(t *testing.T) {
	type capture struct {
		method      string
		path        string
		query       string
		auth        string
		buyer       string
		workspace   string
		workspaceOn bool
		body        string
	}
	cases := []struct {
		name          string
		method        string
		path          string
		body          string
		wantPath      string
		wantQuery     string
		wantWorkspace string
	}{
		{
			name: "assistant action", method: http.MethodPost, path: "/api/ai/assistant/actions",
			body:     `{"session_id":"sid_1","action_id":"act_1","decision":"confirm"}`,
			wantPath: "/actions",
		},
		{
			name: "workspace action", method: http.MethodPost, path: "/api/ai/workspaces/7/actions",
			body:     `{"session_id":"sid_1","action_id":"act_1","decision":"cancel"}`,
			wantPath: "/actions", wantWorkspace: "7",
		},
		{
			name: "assistant tasks", method: http.MethodGet, path: "/api/ai/assistant/tasks?session_id=sid_1",
			wantPath: "/tasks", wantQuery: "session_id=sid_1",
		},
		{
			name: "workspace tasks", method: http.MethodGet, path: "/api/ai/workspaces/7/tasks?session_id=sid_1",
			wantPath: "/tasks", wantQuery: "session_id=sid_1", wantWorkspace: "7",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got capture
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				_, workspaceOn := r.Header["X-Agent-Workspace-Id"]
				got = capture{
					method: r.Method, path: r.URL.Path, query: r.URL.RawQuery,
					auth: r.Header.Get("Authorization"), buyer: r.Header.Get("X-Buyer-Authorization"),
					workspace: r.Header.Get("X-Agent-Workspace-ID"), workspaceOn: workspaceOn,
					body: string(raw),
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"session_id":"sid_1","reply":"ok","pending_confirm":false}`))
			}))
			defer upstream.Close()
			router := newAITestRouter(&authcontext.Principal{SubjectID: "buyer-1"}, "http://billing.invalid", upstream.URL)
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer eyJhbGciOiJSUzI1NiJ9.payload.sig")
			req.Header.Set("X-Buyer-Authorization", "Bearer buyer-token")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if got.method != tc.method || got.path != tc.wantPath || got.query != tc.wantQuery {
				t.Fatalf("upstream = %s %s?%s, want %s %s?%s", got.method, got.path, got.query, tc.method, tc.wantPath, tc.wantQuery)
			}
			if got.auth != "Bearer eyJhbGciOiJSUzI1NiJ9.payload.sig" || got.buyer != "Bearer buyer-token" {
				t.Fatalf("credentials = auth %q buyer %q", got.auth, got.buyer)
			}
			if tc.wantWorkspace == "" {
				if got.workspaceOn {
					t.Fatalf("workspace header unexpectedly set to %q", got.workspace)
				}
			} else if !got.workspaceOn || got.workspace != tc.wantWorkspace {
				t.Fatalf("workspace header present=%v value=%q want %q", got.workspaceOn, got.workspace, tc.wantWorkspace)
			}
			if got.body != tc.body {
				t.Fatalf("body = %q, want %q", got.body, tc.body)
			}
		})
	}
}

func TestAdminActionAndTaskProxyForwardInternalIdentity(t *testing.T) {
	type capture struct {
		method   string
		path     string
		query    string
		internal string
		tenant   string
		subject  string
		body     string
	}
	cases := []struct {
		name       string
		method     string
		path       string
		body       string
		wantPath   string
		wantQuery  string
		wantTenant string
	}{
		{
			name: "admin action body tenant", method: http.MethodPost, path: "/api/ai/admin/actions",
			body:     `{"session_id":"sid_1","action_id":"act_1","decision":"confirm","tenant_id":42}`,
			wantPath: "/actions", wantTenant: "42",
		},
		{
			name: "admin tasks query tenant", method: http.MethodGet, path: "/api/ai/admin/tasks?session_id=sid_1&tenant_id=42",
			wantPath: "/tasks", wantQuery: "session_id=sid_1&tenant_id=42", wantTenant: "42",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got capture
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				got = capture{
					method: r.Method, path: r.URL.Path, query: r.URL.RawQuery,
					internal: r.Header.Get("X-Agent-Internal"), tenant: r.Header.Get("X-Agent-Tenant"),
					subject: r.Header.Get("X-Agent-Subject"), body: string(raw),
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"session_id":"sid_1"}`))
			}))
			defer upstream.Close()
			gin.SetMode(gin.TestMode)
			router := gin.New()
			group := router.Group("/api/ai/admin")
			group.Use(func(c *gin.Context) {
				c.Request = c.Request.WithContext(authcontext.WithPrincipal(c.Request.Context(), authcontext.Principal{SubjectID: "admin-1"}))
				c.Next()
			})
			RegisterAdminChat(group, upstream.URL, "internal-secret", 1, slog.Default())
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if got.method != tc.method || got.path != tc.wantPath || got.query != tc.wantQuery {
				t.Fatalf("upstream = %s %s?%s, want %s %s?%s", got.method, got.path, got.query, tc.method, tc.wantPath, tc.wantQuery)
			}
			if got.internal != "internal-secret" || got.tenant != tc.wantTenant || got.subject != "admin-1" {
				t.Fatalf("admin headers = %+v", got)
			}
			if got.body != tc.body {
				t.Fatalf("body = %q want %q", got.body, tc.body)
			}
		})
	}
}

// Guard against accidentally sending browser credentials to the wrong route
// or dropping JSON error pass-through on action endpoints.
func TestAIActionProxyPassesThroughUpstreamError(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "该操作不可逆"})
	}))
	defer upstream.Close()
	router := newAITestRouter(&authcontext.Principal{SubjectID: "buyer-1"}, "http://billing.invalid", upstream.URL)
	req := httptest.NewRequest(http.MethodPost, "/api/ai/assistant/actions", strings.NewReader(`{"session_id":"sid","action_id":"act","decision":"confirm"}`))
	req.Header.Set("Authorization", "Bearer eyJhbGciOiJSUzI1NiJ9.payload.sig")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "不可逆") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

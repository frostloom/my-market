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

// newAITestRouter mounts RegisterAI on a fresh gin engine. When principal is
// non-nil, a middleware attaches it to the request context exactly like the
// production JWTAuth middleware does after local token verification.
func newAITestRouter(principal *authcontext.Principal, billingBase, agentBase string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	group := router.Group("/api/ai")
	if principal != nil {
		p := *principal
		group.Use(func(c *gin.Context) {
			c.Request = c.Request.WithContext(authcontext.WithPrincipal(c.Request.Context(), p))
			c.Next()
		})
	}
	RegisterAI(group, billingBase, agentBase, slog.Default())
	return router
}

func TestAIMeReturnsVerifiedPrincipal(t *testing.T) {
	cases := []struct {
		name      string
		principal *authcontext.Principal
		wantCode  int
		wantBody  map[string]any
	}{
		{
			name: "human principal",
			principal: &authcontext.Principal{
				SubjectID:      "buyer-1",
				PlatformRoles:  []string{"customer"},
				ServiceAccount: false,
			},
			wantCode: http.StatusOK,
			wantBody: map[string]any{
				"subject_id":      "buyer-1",
				"platform_roles":  []any{"customer"},
				"service_account": false,
			},
		},
		{
			name: "service account principal reflects token flag",
			principal: &authcontext.Principal{
				SubjectID:      "svc-1",
				PlatformRoles:  []string{},
				ServiceAccount: true,
			},
			wantCode: http.StatusOK,
			wantBody: map[string]any{
				"subject_id":      "svc-1",
				"platform_roles":  []any{},
				"service_account": true,
			},
		},
		{
			name:      "missing principal is unauthorized",
			principal: nil,
			wantCode:  http.StatusUnauthorized,
			wantBody:  map[string]any{"error": "unauthorized"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			router := newAITestRouter(tc.principal, "http://billing.invalid", "http://agent.invalid")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/ai/me", nil))
			if w.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d, body=%s", w.Code, tc.wantCode, w.Body.String())
			}
			if got := w.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
			var got map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode body %q: %v", w.Body.String(), err)
			}
			for key, want := range tc.wantBody {
				if got[key] == nil {
					t.Fatalf("missing %q in %v", key, got)
				}
				if wb, _ := json.Marshal(want); string(mustMarshal(t, got[key])) != string(wb) {
					t.Fatalf("%s = %v, want %v", key, got[key], want)
				}
			}
		})
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAIChatProxyForwardsAuthenticationAndWorkspace(t *testing.T) {
	type capture struct {
		method          string
		path            string
		authorization   string
		contentType     string
		body            string
		workspaceHeader string
		workspaceSet    bool
	}
	principal := &authcontext.Principal{SubjectID: "buyer-1"}
	cases := []struct {
		name            string
		requestPath     string
		requestHeaders  map[string]string
		upstreamStatus  int
		upstreamBody    string
		wantWorkspace   string
		wantHeaderFound bool
	}{
		{
			name:            "assistant chat forwards bearer and never sets workspace header",
			requestPath:     "/api/ai/assistant/chat",
			requestHeaders:  map[string]string{"Authorization": "Bearer eyJhbGciOiJSUzI1NiJ9.payload.sig", "X-Agent-Workspace-ID": "99"},
			upstreamStatus:  http.StatusOK,
			upstreamBody:    `{"session_id":"sid_1","reply":"ok","pending_confirm":false}`,
			wantWorkspace:   "",
			wantHeaderFound: false,
		},
		{
			name:            "workspace chat forwards workspace id and bearer",
			requestPath:     "/api/ai/workspaces/7/chat",
			requestHeaders:  map[string]string{"Authorization": "Bearer eyJhbGciOiJSUzI1NiJ9.payload.sig"},
			upstreamStatus:  http.StatusOK,
			upstreamBody:    `{"session_id":"sid_2","reply":"ok","pending_confirm":true}`,
			wantWorkspace:   "7",
			wantHeaderFound: true,
		},
		{
			name:            "upstream refusal status and body pass through unchanged",
			requestPath:     "/api/ai/assistant/chat",
			requestHeaders:  map[string]string{"Authorization": "Bearer eyJhbGciOiJSUzI1NiJ9.payload.sig"},
			upstreamStatus:  http.StatusBadRequest,
			upstreamBody:    `{"error":"message 不能为空"}`,
			wantWorkspace:   "",
			wantHeaderFound: false,
		},
	}

	const requestBody = `{"session_id":"sid_1","message":"我想买桌灯"}`
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got capture
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				_, found := r.Header["X-Agent-Workspace-Id"]
				got = capture{
					method:          r.Method,
					path:            r.URL.Path,
					authorization:   r.Header.Get("Authorization"),
					contentType:     r.Header.Get("Content-Type"),
					body:            string(raw),
					workspaceHeader: r.Header.Get("X-Agent-Workspace-ID"),
					workspaceSet:    found,
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.upstreamStatus)
				_, _ = w.Write([]byte(tc.upstreamBody))
			}))
			defer upstream.Close()

			router := newAITestRouter(principal, "http://billing.invalid", upstream.URL)
			req := httptest.NewRequest(http.MethodPost, tc.requestPath, strings.NewReader(requestBody))
			for key, value := range tc.requestHeaders {
				req.Header.Set(key, value)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			if got.method != http.MethodPost || got.path != "/chat" {
				t.Fatalf("upstream request = %s %s, want POST /chat", got.method, got.path)
			}
			if got.authorization != tc.requestHeaders["Authorization"] {
				t.Fatalf("Authorization = %q, want %q", got.authorization, tc.requestHeaders["Authorization"])
			}
			if got.contentType != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", got.contentType)
			}
			if got.body != requestBody {
				t.Fatalf("body = %q, want %q", got.body, requestBody)
			}
			if tc.wantHeaderFound {
				if !got.workspaceSet || got.workspaceHeader != tc.wantWorkspace {
					t.Fatalf("workspace header present=%v value=%q, want %q", got.workspaceSet, got.workspaceHeader, tc.wantWorkspace)
				}
			} else if got.workspaceSet {
				t.Fatalf("workspace header unexpectedly set to %q", got.workspaceHeader)
			}
			if w.Code != tc.upstreamStatus {
				t.Fatalf("status = %d, want %d", w.Code, tc.upstreamStatus)
			}
			if w.Body.String() != tc.upstreamBody {
				t.Fatalf("body = %q, want %q", w.Body.String(), tc.upstreamBody)
			}
			if got := w.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("response Content-Type = %q", got)
			}
			if got := w.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
		})
	}
}

func TestAIChatRejectsOversizedBodyBeforeProxy(t *testing.T) {
	called := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	router := newAITestRouter(&authcontext.Principal{SubjectID: "buyer-1"}, "http://billing.invalid", upstream.URL)
	for _, path := range []string{"/api/ai/assistant/chat", "/api/ai/workspaces/7/chat"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(strings.Repeat("x", 64<<10+1)))
		req.Header.Set("Authorization", "Bearer eyJhbGciOiJSUzI1NiJ9.payload.sig")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s status = %d, want 413", path, w.Code)
		}
	}
	if called {
		t.Fatal("oversized chat body was forwarded upstream")
	}
}

func TestAIWorkspaceProxyBindsVerifiedSubjectAndControlToken(t *testing.T) {
	oldToken := controlToken
	SetControlToken("control-secret")
	t.Cleanup(func() { SetControlToken(oldToken) })

	principal := &authcontext.Principal{SubjectID: "owner-1"}
	responseBody := `{"items":[]}`
	cases := []struct {
		name          string
		method        string
		path          string
		body          string
		wantTarget    string
		wantQuery     string
		wantForwarded string
	}{
		{
			name:          "list workspaces keeps query",
			method:        http.MethodGet,
			path:          "/api/ai/workspaces?days=7",
			body:          "",
			wantTarget:    "/ai/workspaces",
			wantQuery:     "days=7",
			wantForwarded: "",
		},
		{
			name:          "add member forwards body",
			method:        http.MethodPost,
			path:          "/api/ai/workspaces/7/members",
			body:          `{"subject_id":"alice","role":"DEVELOPER"}`,
			wantTarget:    "/ai/workspaces/7/members",
			wantQuery:     "",
			wantForwarded: `{"subject_id":"alice","role":"DEVELOPER"}`,
		},
		{
			name:          "patch member keeps path and body",
			method:        http.MethodPatch,
			path:          "/api/ai/workspaces/7/members/alice",
			body:          `{"role":"OWNER"}`,
			wantTarget:    "/ai/workspaces/7/members/alice",
			wantQuery:     "",
			wantForwarded: `{"role":"OWNER"}`,
		},
		{
			name:          "delete key has no body",
			method:        http.MethodDelete,
			path:          "/api/ai/workspaces/7/keys/9",
			body:          "",
			wantTarget:    "/ai/workspaces/7/keys/9",
			wantQuery:     "",
			wantForwarded: "",
		},
		{
			name:          "workspace history keeps query",
			method:        http.MethodGet,
			path:          "/api/ai/workspaces/7/history?session_id=sid_1&limit=10",
			body:          "",
			wantTarget:    "/ai/workspaces/7/history",
			wantQuery:     "session_id=sid_1&limit=10",
			wantForwarded: "",
		},
		{
			name:          "assistant history keeps query",
			method:        http.MethodGet,
			path:          "/api/ai/assistant/history?before_id=9&limit=5",
			body:          "",
			wantTarget:    "/ai/assistant/history",
			wantQuery:     "before_id=9&limit=5",
			wantForwarded: "",
		},
		{
			name:          "workspace redeem forwards body",
			method:        http.MethodPost,
			path:          "/api/ai/workspaces/7/redeem",
			body:          `{"code":"AGV-CODE"}`,
			wantTarget:    "/ai/workspaces/7/redeem",
			wantQuery:     "",
			wantForwarded: `{"code":"AGV-CODE"}`,
		},
		{
			name:          "workspace subscription cancel forwards",
			method:        http.MethodPost,
			path:          "/api/ai/workspaces/7/subscription/cancel",
			body:          `{}`,
			wantTarget:    "/ai/workspaces/7/subscription/cancel",
			wantQuery:     "",
			wantForwarded: `{}`,
		},
		{
			name:          "workspace messages keeps query",
			method:        http.MethodGet,
			path:          "/api/ai/workspaces/7/messages?session_id=sid_1&role=assistant&limit=10",
			body:          "",
			wantTarget:    "/ai/workspaces/7/messages",
			wantQuery:     "session_id=sid_1&role=assistant&limit=10",
			wantForwarded: "",
		},
		{
			name:          "assistant messages keeps query",
			method:        http.MethodGet,
			path:          "/api/ai/assistant/messages?before_id=9&limit=5",
			body:          "",
			wantTarget:    "/ai/assistant/messages",
			wantQuery:     "before_id=9&limit=5",
			wantForwarded: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotQuery, gotBody string
			var gotSubject, gotControl, gotContentType string
			var subjectValues []string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				gotMethod = r.Method
				gotPath = r.URL.Path
				gotQuery = r.URL.RawQuery
				gotBody = string(raw)
				gotSubject = r.Header.Get("X-Market-Subject")
				subjectValues = r.Header.Values("X-Market-Subject")
				gotControl = r.Header.Get("X-Control-Token")
				gotContentType = r.Header.Get("Content-Type")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(responseBody))
			}))
			defer upstream.Close()

			router := newAITestRouter(principal, upstream.URL, "http://agent.invalid")
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer browser-jwt")
			// A client-supplied subject must be replaced with the verified one.
			req.Header.Set("X-Market-Subject", "attacker")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			if gotMethod != tc.method || gotPath != tc.wantTarget || gotQuery != tc.wantQuery {
				t.Fatalf("upstream = %s %s?%s, want %s %s?%s", gotMethod, gotPath, gotQuery, tc.method, tc.wantTarget, tc.wantQuery)
			}
			if gotBody != tc.wantForwarded {
				t.Fatalf("forwarded body = %q, want %q", gotBody, tc.wantForwarded)
			}
			if gotSubject != principal.SubjectID {
				t.Fatalf("X-Market-Subject = %q, want %q", gotSubject, principal.SubjectID)
			}
			if len(subjectValues) != 1 {
				t.Fatalf("X-Market-Subject values = %v, want exactly one", subjectValues)
			}
			if gotControl != "control-secret" {
				t.Fatalf("X-Control-Token = %q, want control-secret", gotControl)
			}
			if tc.body != "" && gotContentType != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", gotContentType)
			}
			if w.Code != http.StatusOK || w.Body.String() != responseBody {
				t.Fatalf("response = %d %q, want 200 %q", w.Code, w.Body.String(), responseBody)
			}
			if got := w.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
		})
	}
}

func TestAIWorkspaceProxyRequiresVerifiedPrincipal(t *testing.T) {
	called := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	router := newAITestRouter(nil, upstream.URL, "http://agent.invalid")
	for _, path := range []string{"/api/ai/workspaces/7/history", "/api/ai/assistant/history", "/api/ai/workspaces/7/messages", "/api/ai/assistant/messages"} {
		called = false
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Market-Subject", "attacker")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s status = %d, want 401, body=%s", path, w.Code, w.Body.String())
		}
		if called {
			t.Fatalf("unauthorized %s reached billing", path)
		}
	}
}

func TestAIModelsAndPlansProxyToBillingWithoutSubject(t *testing.T) {
	oldToken := controlToken
	SetControlToken("control-secret")
	t.Cleanup(func() { SetControlToken(oldToken) })

	cases := []struct {
		name       string
		path       string
		wantTarget string
		wantQuery  string
	}{
		{
			name:       "models uses portal models",
			path:       "/api/ai/models?vendor=deepseek",
			wantTarget: "/portal/models",
			wantQuery:  "vendor=deepseek",
		},
		{
			name:       "plans uses admin plans",
			path:       "/api/ai/plans?limit=20",
			wantTarget: "/admin/plans",
			wantQuery:  "limit=20",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath, gotQuery, gotControl, gotSubject string
			var subjectPresent bool
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				gotQuery = r.URL.RawQuery
				gotControl = r.Header.Get("X-Control-Token")
				gotSubject = r.Header.Get("X-Market-Subject")
				subjectPresent = len(r.Header.Values("X-Market-Subject")) > 0
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"items":[]}`))
			}))
			defer upstream.Close()

			router := newAITestRouter(&authcontext.Principal{SubjectID: "buyer-1"}, upstream.URL, "http://agent.invalid")
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header.Set("X-Market-Subject", "attacker")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
			}
			if gotPath != tc.wantTarget || gotQuery != tc.wantQuery {
				t.Fatalf("upstream = %s?%s, want %s?%s", gotPath, gotQuery, tc.wantTarget, tc.wantQuery)
			}
			if gotControl != "control-secret" {
				t.Fatalf("X-Control-Token = %q, want control-secret", gotControl)
			}
			if subjectPresent || gotSubject != "" {
				t.Fatalf("X-Market-Subject leaked on subject-less route: %q", gotSubject)
			}
			if got := w.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
		})
	}
}

func TestAdminChatRejectsOversizedBodyBeforeProxy(t *testing.T) {
	called := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	router := gin.New()
	group := router.Group("/api/ai/admin")
	RegisterAdminChat(group, upstream.URL, "internal", 1, slog.Default())
	req := httptest.NewRequest(http.MethodPost, "/api/ai/admin/chat", strings.NewReader(strings.Repeat("x", 64<<10+1)))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413, body=%s", w.Code, w.Body.String())
	}
	if called {
		t.Fatal("oversized admin chat body was forwarded upstream")
	}
}

func TestAdminChatAgentUnreachableUsesContractError(t *testing.T) {
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	agentURL := agent.URL
	agent.Close()
	router := gin.New()
	group := router.Group("/api/ai/admin")
	RegisterAdminChat(group, agentURL, "internal", 1, slog.Default())
	req := httptest.NewRequest(http.MethodPost, "/api/ai/admin/chat", strings.NewReader(`{"message":"hi"}`))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", w.Code)
	}
	if strings.TrimSpace(w.Body.String()) != `{"error":"agent unreachable"}` {
		t.Fatalf("body = %s, want agent unreachable envelope", w.Body.String())
	}
}

func TestAIWorkspaceProxyRejectsOversizedDeleteBody(t *testing.T) {
	called := false
	billing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer billing.Close()

	router := newAITestRouter(&authcontext.Principal{SubjectID: "owner-1"}, billing.URL, "http://agent.invalid")
	req := httptest.NewRequest(http.MethodDelete, "/api/ai/workspaces/7/keys/9", strings.NewReader(strings.Repeat("x", 64<<10+1)))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413, body=%s", w.Code, w.Body.String())
	}
	if called {
		t.Fatal("oversized DELETE body was forwarded upstream")
	}
}

func TestAIProxyMapsTruncatedUpstreamJsonTo502(t *testing.T) {
	truncated := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte(`{"partial":`))
	}
	billing := httptest.NewServer(http.HandlerFunc(truncated))
	defer billing.Close()
	agent := httptest.NewServer(http.HandlerFunc(truncated))
	defer agent.Close()

	router := newAITestRouter(&authcontext.Principal{SubjectID: "owner-1"}, billing.URL, agent.URL)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/ai/workspaces/7/access", nil))
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "upstream unreachable") {
		t.Fatalf("billing truncated status = %d body=%s, want 502 upstream unreachable", w.Code, w.Body.String())
	}

	req := httptest.NewRequest(http.MethodPost, "/api/ai/assistant/chat", strings.NewReader(`{"message":"hi"}`))
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "agent unreachable") {
		t.Fatalf("agent truncated status = %d body=%s, want 502 agent unreachable", w.Code, w.Body.String())
	}
}

func TestAdminProxyRejectsOversizedWriteBodies(t *testing.T) {
	called := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	router := gin.New()
	RegisterAdmin(router.Group("/admin"), upstream.URL, upstream.URL, upstream.URL, upstream.URL, slog.Default())
	for _, path := range []string{"/admin/plans", "/admin/channels", "/admin/models", "/admin/models/status", "/admin/models/price"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(strings.Repeat("x", 64<<10+1)))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s status = %d, want 413, body=%s", path, w.Code, w.Body.String())
		}
	}
	if called {
		t.Fatal("oversized admin body was forwarded upstream")
	}
}

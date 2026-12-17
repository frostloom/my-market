package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/billing/store"
	"github.com/redis/go-redis/v9"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

func TestAdminAgentEventsHTTPAuthFiltersAndValidation(t *testing.T) {
	sqlDB, err := sql.Open("mysql", "root:root@tcp(127.0.0.1:3307)/")
	if err != nil {
		t.Skipf("mysql unavailable: %v", err)
	}
	defer sqlDB.Close()
	if _, err := sqlDB.Exec("CREATE DATABASE IF NOT EXISTS ai_gateway_agent_events_test"); err != nil {
		t.Skipf("create agent events test db: %v", err)
	}
	db, err := gorm.Open(mysql.Open("root:root@tcp(127.0.0.1:3307)/ai_gateway_agent_events_test?parseTime=true"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open mysql: %v", err)
	}
	conn, _ := db.DB()
	defer conn.Close()
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:6381", DB: 6})
	defer rdb.Close()
	st := store.NewStore(db, rdb)
	if err := st.AutoMigrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	const controlToken = "agent-events-test-control"
	h := Handler(st, slog.Default(), controlToken)
	ctx := context.Background()
	now := time.Now().UnixNano()
	suffix := fmt.Sprintf("%d", now)
	sessionID := "sid-admin-ev-" + suffix
	otherSession := "sid-admin-ev-other-" + suffix
	eventType := "tool_call-" + suffix
	createdType := "task_created-" + suffix
	workspaceID := uint64(now%1_000_000_000) + 1
	if err := st.AppendAgentActionEvent(ctx, store.AgentActionEventRecord{
		EventType: eventType, SessionID: sessionID, TaskID: "task-1", ActionID: "act-1",
		AgentID: "agent-1", Skill: "order-query", ActorSubjectID: "actor-1",
		WorkspaceID: workspaceID, State: "running", DetailJSON: `{"step":1}`,
	}); err != nil {
		t.Fatalf("append event 1: %v", err)
	}
	if err := st.AppendAgentActionEvent(ctx, store.AgentActionEventRecord{
		EventType: createdType, SessionID: sessionID, TaskID: "task-1", ActionID: "act-1",
		AgentID: "agent-1", Skill: "order-query", ActorSubjectID: "actor-1",
		WorkspaceID: workspaceID, State: "queued", DetailJSON: `{bad`,
	}); err != nil {
		t.Fatalf("append event 2: %v", err)
	}
	if err := st.AppendAgentActionEvent(ctx, store.AgentActionEventRecord{
		EventType: eventType, SessionID: otherSession, TaskID: "task-2", ActionID: "act-2",
		AgentID: "agent-2", Skill: "faq", ActorSubjectID: "actor-2",
		WorkspaceID: workspaceID + 1, State: "completed", DetailJSON: `{"ok":true}`,
	}); err != nil {
		t.Fatalf("append event 3: %v", err)
	}

	request := func(path, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if token != "" {
			r.Header.Set("X-Control-Token", token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	decode := func(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v", w.Body.String(), err)
		}
		return out
	}

	if w := request("/admin/agent-events?session_id="+sessionID, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("missing control token status = %d, body=%s", w.Code, w.Body.String())
	}

	w := request("/admin/agent-events?session_id="+sessionID, controlToken)
	if w.Code != http.StatusOK {
		t.Fatalf("list status = %d, body=%s", w.Code, w.Body.String())
	}
	out := decode(t, w)
	items, _ := out["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("session filter items = %+v", out["items"])
	}
	if hasMore, ok := out["has_more"].(bool); !ok || hasMore {
		t.Fatalf("has_more = %v", out["has_more"])
	}
	first := items[0].(map[string]any)
	for _, key := range []string{
		"id", "event_type", "session_id", "task_id", "action_id", "agent_id", "skill",
		"actor_subject_id", "workspace_id", "state", "detail", "created_at",
	} {
		if _, ok := first[key]; !ok {
			t.Fatalf("item missing field %q: %+v", key, first)
		}
	}
	if first["event_type"] != createdType || first["session_id"] != sessionID || first["task_id"] != "task-1" ||
		first["action_id"] != "act-1" || first["agent_id"] != "agent-1" || first["skill"] != "order-query" ||
		first["actor_subject_id"] != "actor-1" || first["workspace_id"] != float64(workspaceID) ||
		first["state"] != "queued" || first["detail"] != nil {
		t.Fatalf("first item = %+v", first)
	}
	second := items[1].(map[string]any)
	if second["event_type"] != eventType || second["state"] != "running" ||
		second["detail"].(map[string]any)["step"] != float64(1) {
		t.Fatalf("second item = %+v", second)
	}

	filtered := request("/admin/agent-events?session_id="+sessionID+"&event_type="+eventType, controlToken)
	if filtered.Code != http.StatusOK {
		t.Fatalf("filter status = %d, body=%s", filtered.Code, filtered.Body.String())
	}
	if filteredItems, _ := decode(t, filtered)["items"].([]any); len(filteredItems) != 1 {
		t.Fatalf("event_type filter items = %+v", filteredItems)
	}

	for _, path := range []string{
		"/admin/agent-events?limit=0",
		"/admin/agent-events?limit=201",
		"/admin/agent-events?limit=abc",
		"/admin/agent-events?before_id=abc",
		"/admin/agent-events?before_id=0",
		"/admin/agent-events?workspace_id=abc",
		"/admin/agent-events?workspace_id=0",
	} {
		if w := request(path, controlToken); w.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d, body=%s", path, w.Code, w.Body.String())
		}
	}
	if w := request("/admin/agent-events?session_id="+strings.Repeat("a", 65), controlToken); w.Code != http.StatusBadRequest {
		t.Fatalf("long session_id status = %d, body=%s", w.Code, w.Body.String())
	}
}

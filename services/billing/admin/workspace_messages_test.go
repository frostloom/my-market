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

func TestWorkspaceAndAssistantMessageHistoryHTTP(t *testing.T) {
	sqlDB, err := sql.Open("mysql", "root:root@tcp(127.0.0.1:3307)/")
	if err != nil {
		t.Skipf("mysql unavailable: %v", err)
	}
	defer sqlDB.Close()
	if _, err := sqlDB.Exec("CREATE DATABASE IF NOT EXISTS ai_gateway_messages_test"); err != nil {
		t.Skipf("create messages test db: %v", err)
	}
	db, err := gorm.Open(mysql.Open("root:root@tcp(127.0.0.1:3307)/ai_gateway_messages_test?parseTime=true"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open mysql: %v", err)
	}
	conn, _ := db.DB()
	defer conn.Close()
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:6381", DB: 5})
	defer rdb.Close()
	st := store.NewStore(db, rdb)
	if err := st.AutoMigrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	const controlToken = "messages-test-control"
	h := Handler(st, slog.Default(), controlToken)
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	owner := "msg-http-owner-" + suffix
	viewer := "msg-http-viewer-" + suffix
	buyer := "msg-http-buyer-" + suffix
	other := "msg-http-other-" + suffix

	org, err := st.CreateOrganizationWorkspace(ctx, owner, "msg-http-org-"+suffix)
	if err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	if err := st.AddWorkspaceMember(ctx, org.WorkspaceID, owner, viewer, store.WorkspaceRoleBillingViewer); err != nil {
		t.Fatalf("add viewer: %v", err)
	}
	if err := st.AppendAgentMessages(ctx, "sid-ws-"+suffix, org.WorkspaceID, owner, []store.AgentMessageEntry{
		{Role: store.MessageRoleUser, Content: "推荐商品"},
		{Role: store.MessageRoleAssistant, Content: "商品 101"},
	}); err != nil {
		t.Fatalf("append workspace messages: %v", err)
	}
	if err := st.AppendAgentMessages(ctx, "sid-buyer-"+suffix, 0, buyer, []store.AgentMessageEntry{
		{Role: store.MessageRoleUser, Content: "优惠券怎么用"},
		{Role: store.MessageRoleAssistant, Content: "规则见 [KB-016]"},
	}); err != nil {
		t.Fatalf("append buyer messages: %v", err)
	}
	if err := st.AppendAgentMessages(ctx, "sid-other-"+suffix, 0, other, []store.AgentMessageEntry{
		{Role: store.MessageRoleUser, Content: "其他买家"},
	}); err != nil {
		t.Fatalf("append other messages: %v", err)
	}

	request := func(method, path, subject, control string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		if control != "" {
			r.Header.Set("X-Control-Token", control)
		}
		if subject != "" {
			r.Header.Set("X-Market-Subject", subject)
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
	wsPath := fmt.Sprintf("/ai/workspaces/%d/messages?session_id=sid-ws-%s&limit=10", org.WorkspaceID, suffix)
	if w := request(http.MethodGet, wsPath, owner, controlToken); w.Code != http.StatusOK {
		t.Fatalf("owner workspace messages status = %d, body=%s", w.Code, w.Body.String())
	} else {
		out := decode(t, w)
		items, _ := out["items"].([]any)
		if len(items) != 2 {
			t.Fatalf("workspace messages items = %v", out["items"])
		}
		latest := items[0].(map[string]any)
		if latest["role"] != "assistant" || latest["content"] != "商品 101" || latest["workspace_id"] != float64(org.WorkspaceID) {
			t.Fatalf("workspace message item = %+v", latest)
		}
		if _, ok := out["has_more"].(bool); !ok {
			t.Fatalf("missing has_more: %+v", out)
		}
	}
	if w := request(http.MethodGet, wsPath, viewer, controlToken); w.Code != http.StatusForbidden {
		t.Fatalf("viewer workspace messages status = %d, body=%s", w.Code, w.Body.String())
	}
	if w := request(http.MethodGet, wsPath, "", controlToken); w.Code != http.StatusUnauthorized {
		t.Fatalf("missing subject status = %d", w.Code)
	}
	if w := request(http.MethodGet, fmt.Sprintf("/ai/workspaces/%d/messages?role=system", org.WorkspaceID), owner, controlToken); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid role status = %d, body=%s", w.Code, w.Body.String())
	}
	if w := request(http.MethodGet, fmt.Sprintf("/ai/workspaces/%d/messages?limit=101", org.WorkspaceID), owner, controlToken); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid limit status = %d", w.Code)
	}
	if w := request(http.MethodPost, wsPath, owner, controlToken); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST messages status = %d", w.Code)
	}
	if w := request(http.MethodGet, wsPath, owner, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("missing control token status = %d", w.Code)
	}

	buyerPath := "/ai/assistant/messages?session_id=sid-buyer-" + suffix
	if w := request(http.MethodGet, buyerPath, buyer, controlToken); w.Code != http.StatusOK {
		t.Fatalf("buyer messages status = %d, body=%s", w.Code, w.Body.String())
	} else {
		out := decode(t, w)
		items, _ := out["items"].([]any)
		if len(items) != 2 {
			t.Fatalf("buyer messages items = %v", out["items"])
		}
		latest := items[0].(map[string]any)
		if strings.Contains(fmt.Sprint(latest["content"]), "KB-") {
			t.Fatalf("buyer messages leaked citation: %+v", latest)
		}
		if latest["role"] != "assistant" || latest["workspace_id"] != float64(0) {
			t.Fatalf("buyer message item = %+v", latest)
		}
	}
	if w := request(http.MethodGet, "/ai/assistant/messages?session_id=sid-other-"+suffix, buyer, controlToken); w.Code != http.StatusOK {
		t.Fatalf("cross-buyer messages status = %d", w.Code)
	} else if items, _ := decode(t, w)["items"].([]any); len(items) != 0 {
		t.Fatalf("cross-buyer messages leaked items: %+v", items)
	}
	if w := request(http.MethodGet, "/ai/assistant/messages?role=user&session_id=sid-buyer-"+suffix, buyer, controlToken); w.Code != http.StatusOK {
		t.Fatalf("buyer role filter status = %d", w.Code)
	} else if items, _ := decode(t, w)["items"].([]any); len(items) != 1 || items[0].(map[string]any)["content"] != "优惠券怎么用" {
		t.Fatalf("buyer role filter items = %+v", items)
	}
	if w := request(http.MethodGet, "/ai/assistant/messages", "", controlToken); w.Code != http.StatusUnauthorized {
		t.Fatalf("assistant missing subject status = %d", w.Code)
	}
}

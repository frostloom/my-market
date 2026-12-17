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

func TestWorkspaceAndAssistantHistoryHTTP(t *testing.T) {
	sqlDB, err := sql.Open("mysql", "root:root@tcp(127.0.0.1:3307)/")
	if err != nil {
		t.Skipf("mysql unavailable: %v", err)
	}
	defer sqlDB.Close()
	if _, err := sqlDB.Exec("CREATE DATABASE IF NOT EXISTS ai_gateway_history_test"); err != nil {
		t.Skipf("create history test db: %v", err)
	}
	db, err := gorm.Open(mysql.Open("root:root@tcp(127.0.0.1:3307)/ai_gateway_history_test?parseTime=true"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open mysql: %v", err)
	}
	conn, _ := db.DB()
	defer conn.Close()
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:6381", DB: 4})
	defer rdb.Close()
	st := store.NewStore(db, rdb)
	if err := st.AutoMigrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	const controlToken = "history-test-control"
	h := Handler(st, slog.Default(), controlToken)
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	owner := "hist-http-owner-" + suffix
	viewer := "hist-http-viewer-" + suffix
	buyer := "hist-http-buyer-" + suffix
	other := "hist-http-other-" + suffix

	org, err := st.CreateOrganizationWorkspace(ctx, owner, "hist-http-org-"+suffix)
	if err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	if err := st.AddWorkspaceMember(ctx, org.WorkspaceID, owner, viewer, store.WorkspaceRoleBillingViewer); err != nil {
		t.Fatalf("add viewer: %v", err)
	}
	if err := st.RecordAudit(ctx, "sid-ws-"+suffix, org.WorkspaceID, "add_to_cart", `{"product_id":101,"quantity":1}`, false, "将把商品 101 加入购物车", "pending_confirmation", "pending", "", owner); err != nil {
		t.Fatalf("record workspace audit: %v", err)
	}
	if err := st.RecordAudit(ctx, "sid-buyer-"+suffix, 0, "search_platform_knowledge", `{"query":"优惠券"}`, false, "", "规则见 [KB-016]", "success", "", buyer); err != nil {
		t.Fatalf("record buyer audit: %v", err)
	}
	if err := st.RecordAudit(ctx, "sid-other-"+suffix, 0, "get_coupons", `{}`, false, "", "其他买家", "success", "", other); err != nil {
		t.Fatalf("record other audit: %v", err)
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
	wsPath := fmt.Sprintf("/ai/workspaces/%d/history?session_id=sid-ws-%s", org.WorkspaceID, suffix)

	if w := request(http.MethodGet, wsPath, owner, controlToken); w.Code != http.StatusOK {
		t.Fatalf("owner workspace history status = %d, body=%s", w.Code, w.Body.String())
	} else {
		out := decode(t, w)
		items, _ := out["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("workspace history items = %v", out["items"])
		}
		item := items[0].(map[string]any)
		if item["session_id"] != "sid-ws-"+suffix || item["outcome"] != "pending" || item["workspace_id"] != float64(org.WorkspaceID) {
			t.Fatalf("workspace history item = %+v", item)
		}
	}
	if w := request(http.MethodGet, wsPath, viewer, controlToken); w.Code != http.StatusForbidden {
		t.Fatalf("viewer workspace history status = %d, body=%s", w.Code, w.Body.String())
	}
	if w := request(http.MethodGet, wsPath, "", controlToken); w.Code != http.StatusUnauthorized {
		t.Fatalf("missing subject status = %d", w.Code)
	}
	if w := request(http.MethodGet, "/ai/workspaces/"+fmt.Sprint(org.WorkspaceID)+"/history?limit=101", owner, controlToken); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid limit status = %d, body=%s", w.Code, w.Body.String())
	}
	if w := request(http.MethodGet, "/ai/workspaces/"+fmt.Sprint(org.WorkspaceID)+"/history?before_id=0", owner, controlToken); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid cursor status = %d", w.Code)
	}
	if w := request(http.MethodPost, wsPath, owner, controlToken); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST history status = %d", w.Code)
	}
	if w := request(http.MethodGet, wsPath, owner, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("missing control token status = %d", w.Code)
	}

	buyerPath := "/ai/assistant/history?session_id=sid-buyer-" + suffix
	if w := request(http.MethodGet, buyerPath, buyer, controlToken); w.Code != http.StatusOK {
		t.Fatalf("buyer history status = %d, body=%s", w.Code, w.Body.String())
	} else {
		out := decode(t, w)
		items, _ := out["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("buyer history items = %v", out["items"])
		}
		item := items[0].(map[string]any)
		if item["outcome"] != "success" || strings.Contains(fmt.Sprint(item["result"]), "KB-") {
			t.Fatalf("buyer history item = %+v", item)
		}
	}
	if w := request(http.MethodGet, "/ai/assistant/history?session_id=sid-other-"+suffix, buyer, controlToken); w.Code != http.StatusOK {
		t.Fatalf("cross-buyer history status = %d", w.Code)
	} else if items, _ := decode(t, w)["items"].([]any); len(items) != 0 {
		t.Fatalf("cross-buyer history leaked items: %+v", items)
	}
	if w := request(http.MethodGet, "/ai/assistant/history", "", controlToken); w.Code != http.StatusUnauthorized {
		t.Fatalf("assistant missing subject status = %d", w.Code)
	}
	if w := request(http.MethodGet, "/ai/assistant/history?limit=abc", buyer, controlToken); w.Code != http.StatusBadRequest {
		t.Fatalf("assistant invalid limit status = %d", w.Code)
	}

	const remoteTool = "subagent__knowledge__knowledge_answer"
	if err := st.RecordAudit(ctx, "sid-remote-"+suffix, 0, remoteTool, `{"query":"优惠券"}`, false, "", "规则见 [KB-016]", "success", "", buyer); err != nil {
		t.Fatalf("record remote tool audit: %v", err)
	}
	if w := request(http.MethodGet, "/ai/assistant/history?session_id=sid-remote-"+suffix+"&tool="+remoteTool, buyer, controlToken); w.Code != http.StatusOK {
		t.Fatalf("remote tool filter status = %d, body=%s", w.Code, w.Body.String())
	} else if items, _ := decode(t, w)["items"].([]any); len(items) != 1 {
		t.Fatalf("remote tool filter items = %+v", items)
	}
	if w := request(http.MethodGet, "/ai/assistant/history?tool="+strings.Repeat("a", store.AuditHistoryMaxTool+1), buyer, controlToken); w.Code != http.StatusBadRequest {
		t.Fatalf("oversized tool filter status = %d, body=%s", w.Code, w.Body.String())
	}
}

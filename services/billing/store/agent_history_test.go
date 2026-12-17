package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAuditHistoryWorkspaceScopeRolesFiltersAndPagination(t *testing.T) {
	s, done := newTestStore(t)
	defer done()
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	owner := "hist-owner-" + suffix
	dev := "hist-dev-" + suffix
	viewer := "hist-viewer-" + suffix
	outsider := "hist-outsider-" + suffix

	org, err := s.CreateOrganizationWorkspace(ctx, owner, "hist-org-"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddWorkspaceMember(ctx, org.WorkspaceID, owner, dev, WorkspaceRoleDeveloper); err != nil {
		t.Fatal(err)
	}
	if err := s.AddWorkspaceMember(ctx, org.WorkspaceID, owner, viewer, WorkspaceRoleBillingViewer); err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateOrganizationWorkspace(ctx, outsider, "hist-other-"+suffix)
	if err != nil {
		t.Fatal(err)
	}

	seed := func(sessionID string, tenantID uint64, tool, args string, confirmed bool, preview, result, outcome, actor string) {
		t.Helper()
		if err := s.RecordAudit(ctx, sessionID, tenantID, tool, args, confirmed, preview, result, outcome, "", actor); err != nil {
			t.Fatalf("RecordAudit(%s): %v", sessionID, err)
		}
	}
	seed("sid-owner", org.WorkspaceID, "add_to_cart", `{"product_id":101,"quantity":1}`, false, "将把商品 101 加入购物车", "pending_confirmation", "pending", owner)
	seed("sid-owner", org.WorkspaceID, "get_coupons", `{}`, false, "", "优惠券 1", "success", owner)
	seed("sid-dev", org.WorkspaceID, "search_platform_knowledge", `{"query":"优惠券"}`, false, "", "规则 [KB-016]", "success", dev)
	seed("sid-key", org.WorkspaceID, "search_products", "", false, "", "商品列表", "success", "")
	seed("sid-cross", org.WorkspaceID, "get_coupons", `{}`, false, "", "跨作用域行", "success", "buyer-cross")
	seed("sid-other-ws", other.WorkspaceID, "add_to_cart", `{"product_id":999,"quantity":1}`, false, "其他空间预览", "pending_confirmation", "pending", outsider)
	// Legacy rows written before outcome existed rely on fallback classification.
	if err := s.db.Create(&AgentAuditLog{
		SessionID: "sid-legacy", TenantID: org.WorkspaceID, ActorSubjectID: owner,
		Tool: "refund_recharge", Result: "执行失败：余额不足", Outcome: "", Preview: "退款预览",
		CreatedAt: time.Now(),
	}).Error; err != nil {
		t.Fatalf("seed legacy audit: %v", err)
	}

	page, err := s.ListWorkspaceAuditHistory(ctx, org.WorkspaceID, owner, AuditHistoryQuery{})
	if err != nil {
		t.Fatalf("owner history: %v", err)
	}
	if len(page.Items) != 6 || page.HasMore || page.NextBeforeID != 0 {
		t.Fatalf("owner history page = %d items, has_more=%v next=%d", len(page.Items), page.HasMore, page.NextBeforeID)
	}
	for i, item := range page.Items {
		if item.WorkspaceID != org.WorkspaceID {
			t.Fatalf("item %d workspace = %d, want %d", i, item.WorkspaceID, org.WorkspaceID)
		}
		if item.Outcome == "" || item.CreatedAt == "" {
			t.Fatalf("item %d missing outcome/created_at: %+v", i, item)
		}
		if i > 0 && page.Items[i-1].ID <= item.ID {
			t.Fatalf("history not ordered by id desc: %d before %d", page.Items[i-1].ID, item.ID)
		}
	}
	if !strings.Contains(string(page.Items[len(page.Items)-1].Args), `"product_id":101`) {
		t.Fatalf("oldest args = %s, want parsed product_id", page.Items[len(page.Items)-1].Args)
	}
	var legacy *AuditHistoryItem
	for i := range page.Items {
		if page.Items[i].SessionID == "sid-legacy" {
			legacy = &page.Items[i]
		}
	}
	if legacy == nil || legacy.Outcome != "failure" {
		t.Fatalf("legacy outcome = %+v, want failure", legacy)
	}

	if devPage, err := s.ListWorkspaceAuditHistory(ctx, org.WorkspaceID, dev, AuditHistoryQuery{}); err != nil || len(devPage.Items) != 6 {
		t.Fatalf("developer history = %+v, err=%v", devPage, err)
	}
	if _, err := s.ListWorkspaceAuditHistory(ctx, org.WorkspaceID, viewer, AuditHistoryQuery{}); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("billing viewer history err = %v, want forbidden", err)
	}
	if _, err := s.ListWorkspaceAuditHistory(ctx, org.WorkspaceID, "outsider-"+suffix, AuditHistoryQuery{}); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("outsider history err = %v, want forbidden", err)
	}

	bySession, err := s.ListWorkspaceAuditHistory(ctx, org.WorkspaceID, owner, AuditHistoryQuery{SessionID: "sid-owner"})
	if err != nil || len(bySession.Items) != 2 {
		t.Fatalf("session filter = %+v, err=%v", bySession, err)
	}
	byTool, err := s.ListWorkspaceAuditHistory(ctx, org.WorkspaceID, owner, AuditHistoryQuery{Tool: "add_to_cart"})
	if err != nil || len(byTool.Items) != 1 || byTool.Items[0].SessionID != "sid-owner" || byTool.Items[0].Outcome != "pending" {
		t.Fatalf("tool filter = %+v, err=%v", byTool, err)
	}

	first, err := s.ListWorkspaceAuditHistory(ctx, org.WorkspaceID, owner, AuditHistoryQuery{Limit: 3})
	if err != nil || len(first.Items) != 3 || !first.HasMore || first.NextBeforeID != first.Items[2].ID {
		t.Fatalf("first page = %+v, err=%v", first, err)
	}
	second, err := s.ListWorkspaceAuditHistory(ctx, org.WorkspaceID, owner, AuditHistoryQuery{BeforeID: first.NextBeforeID, Limit: 3})
	if err != nil || len(second.Items) != 3 || second.HasMore || second.NextBeforeID != 0 {
		t.Fatalf("second page = %+v, err=%v", second, err)
	}
	if first.Items[2].ID <= second.Items[0].ID {
		t.Fatalf("pages overlap: first last=%d second first=%d", first.Items[2].ID, second.Items[0].ID)
	}
	if _, err := s.ListWorkspaceAuditHistory(ctx, org.WorkspaceID, owner, AuditHistoryQuery{Limit: AuditHistoryMaxLimit + 1}); !errors.Is(err, ErrAuditHistoryQuery) {
		t.Fatalf("oversized limit err = %v, want ErrAuditHistoryQuery", err)
	}
}

func TestAuditHistoryToolFilterAcceptsRemoteToolName(t *testing.T) {
	s, done := newTestStore(t)
	defer done()
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	buyer := "hist-remote-buyer-" + suffix
	const remoteTool = "subagent__knowledge__knowledge_answer"
	if err := s.RecordAudit(ctx, "sid-remote-"+suffix, 0, remoteTool, `{"query":"优惠券"}`, false, "", "规则见 [KB-016]", "success", "", buyer); err != nil {
		t.Fatalf("RecordAudit(remote tool): %v", err)
	}
	page, err := s.ListSubjectAuditHistory(ctx, buyer, AuditHistoryQuery{Tool: remoteTool})
	if err != nil {
		t.Fatalf("remote tool history: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].Tool != remoteTool {
		t.Fatalf("remote tool history = %+v, want one %s item", page.Items, remoteTool)
	}
	if _, err := s.ListSubjectAuditHistory(ctx, buyer, AuditHistoryQuery{Tool: strings.Repeat("a", AuditHistoryMaxTool+1)}); !errors.Is(err, ErrAuditHistoryQuery) {
		t.Fatalf("oversized tool filter err = %v, want ErrAuditHistoryQuery", err)
	}
}

func TestAuditHistorySubjectScopeAndCitationStripping(t *testing.T) {
	s, done := newTestStore(t)
	defer done()
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	buyer := "hist-buyer-" + suffix
	other := "hist-buyer-other-" + suffix
	org, err := s.CreateOrganizationWorkspace(ctx, "hist-subject-owner-"+suffix, "hist-subject-org-"+suffix)
	if err != nil {
		t.Fatal(err)
	}

	record := func(sessionID string, tenantID uint64, tool, result, outcome, actor string) {
		t.Helper()
		if err := s.RecordAudit(ctx, sessionID, tenantID, tool, `{"query":"券"}`, false, "", result, outcome, "", actor); err != nil {
			t.Fatalf("RecordAudit(%s): %v", tool, err)
		}
	}
	record("sid-buyer", 0, "search_platform_knowledge", `优惠券规则见 [KB-016] 与【KB-008】；hits {"document_id":"KB-016"}`, "success", buyer)
	record("sid-buyer", 0, "add_to_cart", "pending_confirmation", "pending", buyer)
	record("sid-other", 0, "search_platform_knowledge", "别人的记录 [KB-001]", "success", other)
	record("sid-workspace", org.WorkspaceID, "get_coupons", "工作空间记录", "success", buyer)

	page, err := s.ListSubjectAuditHistory(ctx, buyer, AuditHistoryQuery{})
	if err != nil {
		t.Fatalf("subject history: %v", err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("subject history items = %d, want 2: %+v", len(page.Items), page.Items)
	}
	for _, item := range page.Items {
		if item.WorkspaceID != 0 || item.ActorSubjectID != buyer {
			t.Fatalf("subject history leaked scope: %+v", item)
		}
		if strings.Contains(item.Result, "KB-") || strings.Contains(item.Preview, "KB-") {
			t.Fatalf("subject history exposed citation marker: %+v", item)
		}
		if item.SessionID != "sid-buyer" {
			t.Fatalf("subject history session = %q, want sid-buyer", item.SessionID)
		}
	}
	if first := page.Items[0]; first.Tool != "add_to_cart" || first.Outcome != "pending" {
		t.Fatalf("newest subject row = %+v, want add_to_cart pending", first)
	}
	if !strings.Contains(page.Items[1].Result, "优惠券规则见") {
		t.Fatalf("sanitized result lost content: %q", page.Items[1].Result)
	}

	filtered, err := s.ListSubjectAuditHistory(ctx, buyer, AuditHistoryQuery{Tool: "search_platform_knowledge"})
	if err != nil || len(filtered.Items) != 1 || filtered.Items[0].Outcome != "success" {
		t.Fatalf("subject tool filter = %+v, err=%v", filtered, err)
	}
	firstPage, err := s.ListSubjectAuditHistory(ctx, buyer, AuditHistoryQuery{Limit: 1})
	if err != nil || len(firstPage.Items) != 1 || !firstPage.HasMore || firstPage.NextBeforeID == 0 {
		t.Fatalf("subject pagination = %+v, err=%v", firstPage, err)
	}
	secondPage, err := s.ListSubjectAuditHistory(ctx, buyer, AuditHistoryQuery{BeforeID: firstPage.NextBeforeID, Limit: 1})
	if err != nil || len(secondPage.Items) != 1 || secondPage.HasMore {
		t.Fatalf("subject second page = %+v, err=%v", secondPage, err)
	}
	if _, err := s.ListSubjectAuditHistory(ctx, "", AuditHistoryQuery{}); !errors.Is(err, ErrWorkspaceInvalid) {
		t.Fatalf("empty subject err = %v, want ErrWorkspaceInvalid", err)
	}
}

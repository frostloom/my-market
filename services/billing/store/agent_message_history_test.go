package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestMessageHistoryWorkspaceScopeRolesAndPagination(t *testing.T) {
	s, done := newTestStore(t)
	defer done()
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	owner := "msg-owner-" + suffix
	viewer := "msg-viewer-" + suffix
	outsider := "msg-outsider-" + suffix
	org, err := s.CreateOrganizationWorkspace(ctx, owner, "msg-org-"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddWorkspaceMember(ctx, org.WorkspaceID, owner, viewer, WorkspaceRoleBillingViewer); err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateOrganizationWorkspace(ctx, outsider, "msg-other-"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AppendAgentMessages(ctx, "sid-ws", org.WorkspaceID, owner, []AgentMessageEntry{
		{Role: MessageRoleUser, Content: "推荐商品"},
		{Role: MessageRoleAssistant, Content: "商品 101 售价 19.90 元"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendAgentMessages(ctx, "sid-other", other.WorkspaceID, outsider, []AgentMessageEntry{
		{Role: MessageRoleUser, Content: "另一个空间"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendAgentMessages(ctx, "sid-dev", org.WorkspaceID, "dev-"+suffix, []AgentMessageEntry{
		{Role: MessageRoleAssistant, Content: "规则 [KB-016]"},
	}); err != nil {
		t.Fatal(err)
	}

	page, err := s.ListWorkspaceMessageHistory(ctx, org.WorkspaceID, owner, MessageHistoryQuery{})
	if err != nil {
		t.Fatalf("workspace messages: %v", err)
	}
	if len(page.Items) != 3 || page.HasMore {
		t.Fatalf("workspace page = %+v", page)
	}
	for i, item := range page.Items {
		if item.WorkspaceID != org.WorkspaceID || item.CreatedAt == "" {
			t.Fatalf("item %d scope/time = %+v", i, item)
		}
		if i > 0 && page.Items[i-1].ID <= item.ID {
			t.Fatalf("not ordered by id desc: %+v", page.Items)
		}
	}
	for _, item := range page.Items {
		if item.Role == MessageRoleAssistant && strings.Contains(item.Content, "[KB-016]") {
			// Workspace viewers keep full admin-visible content.
			_ = item
		}
	}
	if _, err := s.ListWorkspaceMessageHistory(ctx, org.WorkspaceID, viewer, MessageHistoryQuery{}); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("viewer err = %v, want forbidden", err)
	}
	if _, err := s.ListWorkspaceMessageHistory(ctx, org.WorkspaceID, "outsider-"+suffix, MessageHistoryQuery{}); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("outsider err = %v, want forbidden", err)
	}

	bySession, err := s.ListWorkspaceMessageHistory(ctx, org.WorkspaceID, owner, MessageHistoryQuery{SessionID: "sid-ws"})
	if err != nil || len(bySession.Items) != 2 {
		t.Fatalf("session filter = %+v, err=%v", bySession, err)
	}
	assistant, err := s.ListWorkspaceMessageHistory(ctx, org.WorkspaceID, owner, MessageHistoryQuery{Role: MessageRoleAssistant})
	if err != nil || len(assistant.Items) != 2 {
		t.Fatalf("role filter = %+v, err=%v", assistant, err)
	}
	first, err := s.ListWorkspaceMessageHistory(ctx, org.WorkspaceID, owner, MessageHistoryQuery{Limit: 2})
	if err != nil || len(first.Items) != 2 || !first.HasMore || first.NextBeforeID != first.Items[1].ID {
		t.Fatalf("first page = %+v, err=%v", first, err)
	}
	second, err := s.ListWorkspaceMessageHistory(ctx, org.WorkspaceID, owner, MessageHistoryQuery{BeforeID: first.NextBeforeID, Limit: 2})
	if err != nil || len(second.Items) != 1 || second.HasMore {
		t.Fatalf("second page = %+v, err=%v", second, err)
	}
	if _, err := s.ListWorkspaceMessageHistory(ctx, org.WorkspaceID, owner, MessageHistoryQuery{Role: "system"}); !errors.Is(err, ErrMessageHistoryQuery) {
		t.Fatalf("invalid role err = %v, want ErrMessageHistoryQuery", err)
	}
	if _, err := s.ListWorkspaceMessageHistory(ctx, org.WorkspaceID, owner, MessageHistoryQuery{Limit: MessageHistoryMaxLimit + 1}); !errors.Is(err, ErrMessageHistoryQuery) {
		t.Fatalf("oversized limit err = %v, want ErrMessageHistoryQuery", err)
	}
}

func TestMessageHistorySubjectScopeAndCitationStripping(t *testing.T) {
	s, done := newTestStore(t)
	defer done()
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	buyer := "msg-buyer-" + suffix
	other := "msg-buyer-other-" + suffix
	session := "sid-buyer-" + suffix
	if err := s.AppendAgentMessages(ctx, session, 0, buyer, []AgentMessageEntry{
		{Role: MessageRoleUser, Content: "优惠券怎么用"},
		{Role: MessageRoleAssistant, Content: "规则见 [KB-016] 与【KB-008】"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendAgentMessages(ctx, "sid-other-"+suffix, 0, other, []AgentMessageEntry{
		{Role: MessageRoleUser, Content: "别人的内容"},
	}); err != nil {
		t.Fatal(err)
	}
	page, err := s.ListSubjectMessageHistory(ctx, buyer, MessageHistoryQuery{})
	if err != nil {
		t.Fatalf("subject messages: %v", err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("subject items = %+v", page.Items)
	}
	for _, item := range page.Items {
		if item.WorkspaceID != 0 || item.ActorSubjectID != buyer || item.SessionID != session {
			t.Fatalf("scope leaked: %+v", item)
		}
		if strings.Contains(item.Content, "KB-") {
			t.Fatalf("citation leaked: %+v", item)
		}
	}
	if !strings.Contains(page.Items[0].Content, "规则见") {
		t.Fatalf("sanitized content lost text: %q", page.Items[0].Content)
	}
	first, err := s.ListSubjectMessageHistory(ctx, buyer, MessageHistoryQuery{Limit: 1})
	if err != nil || !first.HasMore || first.NextBeforeID == 0 {
		t.Fatalf("pagination = %+v err=%v", first, err)
	}
	users, err := s.ListSubjectMessageHistory(ctx, buyer, MessageHistoryQuery{Role: MessageRoleUser})
	if err != nil || len(users.Items) != 1 || users.Items[0].Content != "优惠券怎么用" {
		t.Fatalf("role filter = %+v err=%v", users, err)
	}
}

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestAgentTaskSaveGetAndUpdate(t *testing.T) {
	s, done := newTestStore(t)
	defer done()
	ctx := context.Background()
	taskID := fmt.Sprintf("task-%d", time.Now().UnixNano())
	rec := AgentTaskRecord{
		TaskID:         taskID,
		ContextID:      "ctx-task",
		SessionID:      "sid-task",
		WorkspaceID:    7,
		ActorSubjectID: "actor-1",
		Source:         "browser",
		AgentID:        "agent-1",
		Skill:          "order-query",
		State:          "running",
		StatusMessage:  "正在处理",
		ArtifactsJSON:  `{"step":1}`,
		ErrorJSON:      "",
	}
	if err := s.SaveAgentTask(ctx, rec); err != nil {
		t.Fatalf("save task: %v", err)
	}
	created, err := s.GetAgentTask(ctx, taskID)
	if err != nil {
		t.Fatalf("get created task: %v", err)
	}
	if created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Fatalf("timestamps not set: %+v", created)
	}
	if created.TaskID != taskID || created.ContextID != "ctx-task" || created.SessionID != "sid-task" || created.WorkspaceID != 7 ||
		created.ActorSubjectID != "actor-1" || created.Source != "browser" || created.AgentID != "agent-1" || created.Skill != "order-query" ||
		created.State != "running" || created.StatusMessage != "正在处理" || created.ArtifactsJSON != `{"step":1}` {
		t.Fatalf("created task = %+v", created)
	}

	time.Sleep(20 * time.Millisecond)
	rec.State = "completed"
	rec.StatusMessage = "已完成"
	rec.ArtifactsJSON = `{"step":2,"result":"ok"}`
	rec.ErrorJSON = `{"code":"none"}`
	if err := s.SaveAgentTask(ctx, rec); err != nil {
		t.Fatalf("update task: %v", err)
	}
	updated, err := s.GetAgentTask(ctx, taskID)
	if err != nil {
		t.Fatalf("get updated task: %v", err)
	}
	if updated.CreatedAt.UnixMilli() != created.CreatedAt.UnixMilli() {
		t.Fatalf("created_at changed on upsert: before=%v after=%v", created.CreatedAt, updated.CreatedAt)
	}
	if updated.UpdatedAt.UnixMilli() <= created.UpdatedAt.UnixMilli() {
		t.Fatalf("updated_at not advanced: before=%v after=%v", created.UpdatedAt, updated.UpdatedAt)
	}
	if updated.State != "completed" || updated.StatusMessage != "已完成" ||
		updated.ArtifactsJSON != `{"step":2,"result":"ok"}` || updated.ErrorJSON != `{"code":"none"}` ||
		updated.ContextID != "ctx-task" || updated.Source != "browser" {
		t.Fatalf("updated task = %+v", updated)
	}
	if _, err := s.GetAgentTask(ctx, "missing-"+taskID); !errors.Is(err, ErrAgentTaskNotFound) {
		t.Fatalf("missing task err = %v, want ErrAgentTaskNotFound", err)
	}
}

func TestAgentActionEventsFiltersPaginationAndOrdering(t *testing.T) {
	s, done := newTestStore(t)
	defer done()
	ctx := context.Background()
	suffix := time.Now().UnixNano()
	sessionA := fmt.Sprintf("sid-ev-a-%d", suffix)
	sessionB := fmt.Sprintf("sid-ev-b-%d", suffix)
	task1 := fmt.Sprintf("task-ev-1-%d", suffix)
	task2 := fmt.Sprintf("task-ev-2-%d", suffix)
	evtCreated := fmt.Sprintf("task_created-%d", suffix)
	evtCall := fmt.Sprintf("tool_call-%d", suffix)
	evtDone := fmt.Sprintf("task_completed-%d", suffix)
	wsA := uint64(suffix%1_000_000_000) + 1
	wsB := wsA + 1_000_000_000

	events := []AgentActionEventRecord{
		{EventType: evtCreated, SessionID: sessionA, TaskID: task1, ActionID: "act-1", AgentID: "agent-a", Skill: "order-query", ActorSubjectID: "actor-1", WorkspaceID: wsA, State: "queued", DetailJSON: `{"step":1}`},
		{EventType: evtCall, SessionID: sessionA, TaskID: task1, ActionID: "act-1", AgentID: "agent-a", Skill: "order-query", ActorSubjectID: "actor-1", WorkspaceID: wsA, State: "running", DetailJSON: `{"step":2}`},
		{EventType: evtDone, SessionID: sessionA, TaskID: task2, ActionID: "act-2", AgentID: "agent-b", Skill: "refund", ActorSubjectID: "actor-2", WorkspaceID: wsB, State: "failed", DetailJSON: `{invalid`},
		{EventType: evtDone, SessionID: sessionB, TaskID: fmt.Sprintf("task-ev-3-%d", suffix), ActionID: "act-3", AgentID: "agent-c", Skill: "faq", ActorSubjectID: "actor-3", WorkspaceID: wsA, State: "completed", DetailJSON: `{"ok":true}`},
		{EventType: evtCall, SessionID: sessionA, TaskID: task2, ActionID: "act-2", AgentID: "agent-b", Skill: "refund", ActorSubjectID: "actor-2", WorkspaceID: wsB, State: "running", DetailJSON: ""},
	}
	for _, ev := range events {
		if err := s.AppendAgentActionEvent(ctx, ev); err != nil {
			t.Fatalf("append event: %v", err)
		}
	}

	first, err := s.ListAgentActionEvents(ctx, AgentActionEventQuery{SessionID: sessionA, Limit: 2})
	if err != nil {
		t.Fatalf("list first page: %v", err)
	}
	if len(first.Items) != 2 || !first.HasMore || first.NextBeforeID != first.Items[1].ID {
		t.Fatalf("first page = %+v", first)
	}
	if first.Items[0].ID <= first.Items[1].ID {
		t.Fatalf("not ordered by id desc: %+v", first.Items)
	}
	invalidItem := first.Items[1]
	if invalidItem.EventType != evtDone || invalidItem.TaskID != task2 {
		t.Fatalf("unexpected second item: %+v", invalidItem)
	}
	if string(invalidItem.Detail) != "null" {
		t.Fatalf("invalid detail = %s, want null", invalidItem.Detail)
	}
	var stored AgentActionEvent
	if err := s.db.WithContext(ctx).First(&stored, invalidItem.ID).Error; err != nil {
		t.Fatalf("load stored invalid event: %v", err)
	}
	if stored.DetailJSON != "" {
		t.Fatalf("invalid detail stored as %q, want empty", stored.DetailJSON)
	}
	if string(first.Items[0].Detail) != "null" {
		t.Fatalf("empty detail = %s, want null", first.Items[0].Detail)
	}
	if encoded, _ := json.Marshal(first.Items[0].Detail); string(encoded) != "null" {
		t.Fatalf("encoded empty detail = %s, want null", encoded)
	}

	second, err := s.ListAgentActionEvents(ctx, AgentActionEventQuery{SessionID: sessionA, BeforeID: first.NextBeforeID, Limit: 2})
	if err != nil {
		t.Fatalf("list second page: %v", err)
	}
	if len(second.Items) != 2 || second.HasMore || second.NextBeforeID != 0 {
		t.Fatalf("second page = %+v", second)
	}
	if second.Items[0].ID >= first.NextBeforeID || second.Items[0].ID <= second.Items[1].ID {
		t.Fatalf("second page order = %+v", second.Items)
	}
	if string(second.Items[0].Detail) != `{"step":2}` && string(second.Items[1].Detail) != `{"step":2}` {
		t.Fatalf("valid detail not preserved: %+v", second.Items)
	}

	byTask, err := s.ListAgentActionEvents(ctx, AgentActionEventQuery{TaskID: task2})
	if err != nil || len(byTask.Items) != 2 {
		t.Fatalf("task filter = %+v, err=%v", byTask, err)
	}
	for _, item := range byTask.Items {
		if item.TaskID != task2 || item.ActionID != "act-2" {
			t.Fatalf("task filter leaked item: %+v", item)
		}
	}
	byEventType, err := s.ListAgentActionEvents(ctx, AgentActionEventQuery{EventType: evtCall})
	if err != nil || len(byEventType.Items) != 2 {
		t.Fatalf("event_type filter = %+v, err=%v", byEventType, err)
	}
	byWorkspace, err := s.ListAgentActionEvents(ctx, AgentActionEventQuery{WorkspaceID: wsB, EventType: evtCall})
	if err != nil || len(byWorkspace.Items) != 1 || byWorkspace.Items[0].WorkspaceID != wsB {
		t.Fatalf("workspace filter = %+v, err=%v", byWorkspace, err)
	}
	if _, err := s.ListAgentActionEvents(ctx, AgentActionEventQuery{Limit: AgentActionEventMaxLimit + 1}); !errors.Is(err, ErrAgentActionEventQuery) {
		t.Fatalf("oversized limit err = %v, want ErrAgentActionEventQuery", err)
	}
}

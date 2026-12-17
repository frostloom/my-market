package subagents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/frostloom/my-market/pkg/a2a"
	"github.com/frostloom/my-market/services/billing/store"
)

// TaskStore adapts the Billing store records to the a2a.TaskStore interface.
type TaskStore struct {
	st *store.Store
}

func NewTaskStore(st *store.Store) *TaskStore {
	return &TaskStore{st: st}
}

func (s *TaskStore) SaveTask(ctx context.Context, task a2a.Task, meta a2a.TaskMeta) error {
	artifactsJSON, err := json.Marshal(task.Artifacts)
	if err != nil {
		return fmt.Errorf("encode task artifacts: %w", err)
	}
	errorJSON := ""
	if task.Error != nil {
		raw, err := json.Marshal(task.Error)
		if err != nil {
			return fmt.Errorf("encode task error: %w", err)
		}
		errorJSON = string(raw)
	}
	return s.st.SaveAgentTask(ctx, store.AgentTaskRecord{
		TaskID:         task.ID,
		ContextID:      task.ContextID,
		SessionID:      meta.SessionID,
		WorkspaceID:    meta.WorkspaceID,
		ActorSubjectID: meta.ActorSubjectID,
		Source:         meta.Source,
		AgentID:        task.AgentID,
		Skill:          task.Skill,
		State:          string(task.State),
		StatusMessage:  task.StatusMessage,
		ArtifactsJSON:  string(artifactsJSON),
		ErrorJSON:      errorJSON,
		CreatedAt:      task.CreatedAt,
		UpdatedAt:      task.UpdatedAt,
	})
}

func (s *TaskStore) GetTask(ctx context.Context, taskID string) (a2a.Task, a2a.TaskMeta, error) {
	rec, err := s.st.GetAgentTask(ctx, taskID)
	if err != nil {
		if errors.Is(err, store.ErrAgentTaskNotFound) {
			return a2a.Task{}, a2a.TaskMeta{}, a2a.ErrTaskNotFound
		}
		return a2a.Task{}, a2a.TaskMeta{}, err
	}
	task := a2a.Task{
		ID:            rec.TaskID,
		ContextID:     rec.ContextID,
		AgentID:       rec.AgentID,
		Skill:         rec.Skill,
		State:         a2a.TaskState(rec.State),
		StatusMessage: rec.StatusMessage,
		CreatedAt:     rec.CreatedAt,
		UpdatedAt:     rec.UpdatedAt,
	}
	if raw := strings.TrimSpace(rec.ArtifactsJSON); raw != "" {
		if err := json.Unmarshal([]byte(raw), &task.Artifacts); err != nil {
			return a2a.Task{}, a2a.TaskMeta{}, fmt.Errorf("decode task artifacts: %w", err)
		}
	}
	if raw := strings.TrimSpace(rec.ErrorJSON); raw != "" && raw != "null" {
		var taskErr a2a.TaskError
		if err := json.Unmarshal([]byte(raw), &taskErr); err != nil {
			return a2a.Task{}, a2a.TaskMeta{}, fmt.Errorf("decode task error: %w", err)
		}
		task.Error = &taskErr
	}
	meta := a2a.TaskMeta{
		SessionID:      rec.SessionID,
		WorkspaceID:    rec.WorkspaceID,
		ActorSubjectID: rec.ActorSubjectID,
		Source:         rec.Source,
	}
	return task, meta, nil
}

func (s *TaskStore) AppendEvent(ctx context.Context, event a2a.Event) error {
	return s.st.AppendAgentActionEvent(ctx, store.AgentActionEventRecord{
		EventType:      event.Type,
		SessionID:      event.SessionID,
		TaskID:         event.TaskID,
		ActionID:       event.ActionID,
		AgentID:        event.AgentID,
		Skill:          event.Skill,
		ActorSubjectID: event.ActorSubjectID,
		WorkspaceID:    event.WorkspaceID,
		State:          event.State,
		DetailJSON:     string(event.Detail),
		CreatedAt:      event.CreatedAt,
	})
}

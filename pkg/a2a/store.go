package a2a

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
)

var ErrTaskNotFound = errors.New("a2a: task not found")

type TaskStore interface {
	SaveTask(ctx context.Context, task Task, meta TaskMeta) error
	GetTask(ctx context.Context, taskID string) (Task, TaskMeta, error)
	AppendEvent(ctx context.Context, event Event) error
}

type memoryTaskRecord struct {
	task Task
	meta TaskMeta
}

type MemoryTaskStore struct {
	mu     sync.RWMutex
	tasks  map[string]memoryTaskRecord
	events []Event
}

func NewMemoryTaskStore() *MemoryTaskStore {
	return &MemoryTaskStore{tasks: make(map[string]memoryTaskRecord)}
}

func (s *MemoryTaskStore) SaveTask(_ context.Context, task Task, meta TaskMeta) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tasks == nil {
		s.tasks = make(map[string]memoryTaskRecord)
	}
	s.tasks[task.ID] = memoryTaskRecord{task: cloneTask(task), meta: meta}
	return nil
}

func (s *MemoryTaskStore) GetTask(_ context.Context, taskID string) (Task, TaskMeta, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	record, ok := s.tasks[taskID]
	if !ok {
		return Task{}, TaskMeta{}, ErrTaskNotFound
	}
	return cloneTask(record.task), record.meta, nil
}

func (s *MemoryTaskStore) AppendEvent(_ context.Context, event Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, cloneEvent(event))
	return nil
}

// Events returns a copy of all appended events in insertion order.
func (s *MemoryTaskStore) Events() []Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Event, len(s.events))
	for i, event := range s.events {
		out[i] = cloneEvent(event)
	}
	return out
}

func cloneTask(task Task) Task {
	if task.Artifacts != nil {
		artifacts := make([]Artifact, len(task.Artifacts))
		for i, artifact := range task.Artifacts {
			artifacts[i] = Artifact{
				Name:     artifact.Name,
				MIMEType: artifact.MIMEType,
				Data:     cloneRawJSON(artifact.Data),
			}
		}
		task.Artifacts = artifacts
	}
	if task.Error != nil {
		taskError := *task.Error
		task.Error = &taskError
	}
	return task
}

func cloneEvent(event Event) Event {
	event.Detail = cloneRawJSON(event.Detail)
	return event
}

func cloneRawJSON(raw json.RawMessage) json.RawMessage {
	if raw == nil {
		return nil
	}
	out := make(json.RawMessage, len(raw))
	copy(out, raw)
	return out
}

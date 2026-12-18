package store

import (
	"context"
	"time"
)

// AgentTaskMetric aggregates persisted A2A task outcomes for rollout
// comparison between the local single-agent path and remote subagents.
type AgentTaskMetric struct {
	Source        string  `json:"source" gorm:"column:source"`
	AgentID       string  `json:"agent_id" gorm:"column:agent_id"`
	Skill         string  `json:"skill" gorm:"column:skill"`
	State         string  `json:"state" gorm:"column:state"`
	Count         int64   `json:"count" gorm:"column:count"`
	AvgDurationMs float64 `json:"avg_duration_ms" gorm:"column:avg_duration_ms"`
}

// AgentEventMetric counts action lifecycle audit events by type.
type AgentEventMetric struct {
	EventType string `json:"event_type" gorm:"column:event_type"`
	Count     int64  `json:"count" gorm:"column:count"`
}

type AgentMetrics struct {
	Tasks  []AgentTaskMetric  `json:"tasks"`
	Events []AgentEventMetric `json:"events"`
}

// AgentTaskMetrics groups agent tasks in the window by source, agent, skill
// and state. Duration is derived from the persisted created_at/updated_at.
func (s *Store) AgentTaskMetrics(ctx context.Context, since, until time.Time,
	workspaceID uint64, source string) (*AgentMetrics, error) {
	tasks := make([]AgentTaskMetric, 0)
	taskQuery := s.db.WithContext(ctx).Table("agent_tasks").
		Select("source, agent_id, skill, state, COUNT(*) AS count,"+
			" COALESCE(AVG(TIMESTAMPDIFF(MICROSECOND, created_at, updated_at) / 1000), 0) AS avg_duration_ms").
		Where("created_at >= ? AND created_at < ?", since, until)
	if workspaceID > 0 {
		taskQuery = taskQuery.Where("workspace_id = ?", workspaceID)
	}
	if source != "" {
		taskQuery = taskQuery.Where("source = ?", source)
	}
	if err := taskQuery.Group("source, agent_id, skill, state").
		Order("source, agent_id, skill, state").Scan(&tasks).Error; err != nil {
		return nil, err
	}
	events := make([]AgentEventMetric, 0)
	eventQuery := s.db.WithContext(ctx).Table("agent_action_events").
		Select("event_type, COUNT(*) AS count").
		Where("created_at >= ? AND created_at < ?", since, until)
	if workspaceID > 0 {
		eventQuery = eventQuery.Where("workspace_id = ?", workspaceID)
	}
	if err := eventQuery.Group("event_type").Order("event_type").Scan(&events).Error; err != nil {
		return nil, err
	}
	return &AgentMetrics{Tasks: tasks, Events: events}, nil
}

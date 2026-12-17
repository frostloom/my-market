package subagents

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	goredis "github.com/redis/go-redis/v9"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/frostloom/my-market/pkg/a2a"
	"github.com/frostloom/my-market/pkg/config"
	"github.com/frostloom/my-market/services/billing/store"
)

const (
	testRedisAddr = "127.0.0.1:6381"
	testRedisDB   = 1
	testMySQLHost = "root:root@tcp(127.0.0.1:3307)/"
	testMySQLDB   = "ai_gateway_test"
)

// newTestStore connects to the local MySQL/Redis test fixture and skips when
// either dependency is unavailable.
func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	admin, err := sql.Open("mysql", testMySQLHost)
	if err != nil {
		t.Skipf("open mysql admin: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := admin.PingContext(ctx); err != nil {
		admin.Close()
		t.Skipf("mysql not available at %s: %v", testMySQLHost, err)
	}
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE IF NOT EXISTS "+testMySQLDB+" CHARACTER SET utf8mb4"); err != nil {
		admin.Close()
		t.Skipf("create test db: %v", err)
	}
	admin.Close()

	rdb := goredis.NewClient(&goredis.Options{Addr: config.Getenv("REDIS_ADDR", testRedisAddr), DB: testRedisDB})
	if err := rdb.Ping(ctx).Err(); err != nil {
		rdb.Close()
		t.Skipf("redis not available at %s: %v", testRedisAddr, err)
	}
	dsn := testMySQLHost + testMySQLDB + "?charset=utf8mb4&parseTime=True&loc=Local"
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		rdb.Close()
		t.Skipf("open mysql test db: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		rdb.Close()
		t.Fatalf("get sql db: %v", err)
	}
	sqlDB.SetMaxOpenConns(10)
	sqlDB.SetMaxIdleConns(4)
	st := store.NewStore(db, rdb)
	if err := st.AutoMigrate(); err != nil {
		sqlDB.Close()
		rdb.Close()
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() {
		sqlDB.Close()
		rdb.Close()
	})
	return st
}

func TestAutoMigrateAgentTasksCreatesTables(t *testing.T) {
	admin, err := sql.Open("mysql", testMySQLHost)
	if err != nil {
		t.Skipf("open mysql admin: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	if err := admin.PingContext(ctx); err != nil {
		cancel()
		admin.Close()
		t.Skipf("mysql not available at %s: %v", testMySQLHost, err)
	}
	dbName := fmt.Sprintf("ai_gateway_task_migrate_%d", time.Now().UnixNano())
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE `"+dbName+"` CHARACTER SET utf8mb4"); err != nil {
		cancel()
		admin.Close()
		t.Skipf("create test db: %v", err)
	}
	cancel()
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer dropCancel()
		_, _ = admin.ExecContext(dropCtx, "DROP DATABASE `"+dbName+"`")
		admin.Close()
	})
	dsn := testMySQLHost + dbName + "?charset=utf8mb4&parseTime=True&loc=Local"
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		t.Fatalf("open fresh db: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql db: %v", err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	st := store.NewStore(db, nil)
	if err := st.AutoMigrateAgentTasks(); err != nil {
		t.Fatalf("AutoMigrateAgentTasks: %v", err)
	}
	for _, table := range []any{&store.AgentTask{}, &store.AgentActionEvent{}} {
		if !db.Migrator().HasTable(table) {
			t.Fatalf("table %T missing after AutoMigrateAgentTasks", table)
		}
	}
}

func TestTaskStoreRoundTripAndNotFound(t *testing.T) {
	st := newTestStore(t)
	ts := NewTaskStore(st)
	ctx := context.Background()
	suffix := time.Now().UnixNano()
	taskID := fmt.Sprintf("task-adapter-%d", suffix)
	sessionID := fmt.Sprintf("sid-adapter-%d", suffix)
	meta := a2a.TaskMeta{
		SessionID:      sessionID,
		WorkspaceID:    42,
		ActorSubjectID: "actor-9",
		Source:         "browser",
	}
	task := a2a.Task{
		ID:            taskID,
		ContextID:     "ctx-adapter",
		AgentID:       "knowledge",
		Skill:         "knowledge.answer",
		State:         a2a.TaskSubmitted,
		StatusMessage: "queued",
		CreatedAt:     time.Now().UTC(),
		UpdatedAt:     time.Now().UTC(),
	}
	if err := ts.SaveTask(ctx, task, meta); err != nil {
		t.Fatalf("save task: %v", err)
	}
	got, gotMeta, err := ts.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if got.ID != taskID || got.AgentID != "knowledge" || got.Skill != "knowledge.answer" ||
		got.State != a2a.TaskSubmitted || got.StatusMessage != "queued" {
		t.Fatalf("saved task = %+v", got)
	}
	if len(got.Artifacts) != 0 || got.Error != nil {
		t.Fatalf("saved task artifacts/error = %+v", got)
	}
	if got.CreatedAt.IsZero() || got.UpdatedAt.IsZero() {
		t.Fatalf("timestamps not set: %+v", got)
	}
	if gotMeta.SessionID != sessionID || gotMeta.WorkspaceID != 42 || gotMeta.ActorSubjectID != "actor-9" {
		t.Fatalf("task meta = %+v", gotMeta)
	}

	time.Sleep(20 * time.Millisecond)
	task.State = a2a.TaskCompleted
	task.StatusMessage = "done"
	task.Artifacts = []a2a.Artifact{{
		Name:     "knowledge_answer",
		MIMEType: "application/json",
		Data:     json.RawMessage(`{"answer":"ok","matched":true,"citations":[]}`),
	}}
	task.UpdatedAt = time.Now().UTC()
	if err := ts.SaveTask(ctx, task, meta); err != nil {
		t.Fatalf("update task: %v", err)
	}
	updated, updatedMeta, err := ts.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("get updated task: %v", err)
	}
	if updated.State != a2a.TaskCompleted || updated.StatusMessage != "done" {
		t.Fatalf("updated task = %+v", updated)
	}
	if len(updated.Artifacts) != 1 || updated.Artifacts[0].Name != "knowledge_answer" ||
		updated.Artifacts[0].MIMEType != "application/json" ||
		string(updated.Artifacts[0].Data) != `{"answer":"ok","matched":true,"citations":[]}` {
		t.Fatalf("updated artifacts = %+v", updated.Artifacts)
	}
	if updated.CreatedAt.UnixMilli() != got.CreatedAt.UnixMilli() {
		t.Fatalf("created_at changed on update: before=%v after=%v", got.CreatedAt, updated.CreatedAt)
	}
	if updatedMeta.SessionID != sessionID || updatedMeta.WorkspaceID != 42 || updatedMeta.ActorSubjectID != "actor-9" {
		t.Fatalf("updated meta = %+v", updatedMeta)
	}

	task.State = a2a.TaskFailed
	task.StatusMessage = "failed"
	task.Artifacts = nil
	task.Error = &a2a.TaskError{Code: "skill_failed", Message: "boom"}
	task.UpdatedAt = time.Now().UTC()
	if err := ts.SaveTask(ctx, task, meta); err != nil {
		t.Fatalf("save failed task: %v", err)
	}
	failed, _, err := ts.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("get failed task: %v", err)
	}
	if failed.State != a2a.TaskFailed || failed.Error == nil ||
		failed.Error.Code != "skill_failed" || failed.Error.Message != "boom" {
		t.Fatalf("failed task = %+v", failed)
	}
	if len(failed.Artifacts) != 0 {
		t.Fatalf("failed artifacts = %+v", failed.Artifacts)
	}

	events := []a2a.Event{
		{
			Type:           "task.created",
			SessionID:      sessionID,
			TaskID:         taskID,
			ActionID:       "action-1",
			AgentID:        "knowledge",
			Skill:          "knowledge.answer",
			ActorSubjectID: "actor-9",
			WorkspaceID:    42,
			State:          "submitted",
			Detail:         json.RawMessage(`{"input":{"query":"券"}}`),
			CreatedAt:      time.Now().UTC(),
		},
		{
			Type:           "task.completed",
			SessionID:      sessionID,
			TaskID:         taskID,
			AgentID:        "knowledge",
			Skill:          "knowledge.answer",
			ActorSubjectID: "actor-9",
			WorkspaceID:    42,
			State:          "completed",
			CreatedAt:      time.Now().UTC(),
		},
	}
	for _, event := range events {
		if err := ts.AppendEvent(ctx, event); err != nil {
			t.Fatalf("append event %s: %v", event.Type, err)
		}
	}
	page, err := st.ListAgentActionEvents(ctx, store.AgentActionEventQuery{TaskID: taskID})
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("event count = %d, want 2: %+v", len(page.Items), page.Items)
	}
	completedEvent, createdEvent := page.Items[0], page.Items[1]
	if completedEvent.EventType != "task.completed" || completedEvent.State != "completed" ||
		completedEvent.SessionID != sessionID || completedEvent.AgentID != "knowledge" ||
		completedEvent.Skill != "knowledge.answer" || completedEvent.ActorSubjectID != "actor-9" ||
		completedEvent.WorkspaceID != 42 || string(completedEvent.Detail) != "null" {
		t.Fatalf("completed event = %+v", completedEvent)
	}
	if createdEvent.EventType != "task.created" || createdEvent.ActionID != "action-1" ||
		createdEvent.State != "submitted" || string(createdEvent.Detail) != `{"input":{"query":"券"}}` {
		t.Fatalf("created event = %+v", createdEvent)
	}

	if _, _, err := ts.GetTask(ctx, "missing-"+taskID); !errors.Is(err, a2a.ErrTaskNotFound) {
		t.Fatalf("missing task err = %v, want a2a.ErrTaskNotFound", err)
	}
}

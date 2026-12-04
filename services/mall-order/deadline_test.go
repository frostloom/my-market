package main

import (
	"context"
	"errors"
	"gorm.io/gorm"
	"testing"
	"time"
)

func TestDeadlineRejectsInvalidBeforeSQL(t *testing.T) {
	s := openOrderTestStore(t)
	for _, v := range []struct {
		order, kind string
		version     uint64
		at          time.Time
	}{{"", "expire", 1, time.Now()}, {"M20261129000000000001", "", 1, time.Now()}, {"M20261129000000000001", "expire", 0, time.Now()}, {"M20261129000000000001", "expire", 1, time.Time{}}} {
		if err := s.ScheduleDeadlineTx(context.Background(), s.db, v.order, v.kind, v.version, v.at); err == nil {
			t.Error("invalid schedule accepted")
		}
	}
	if err := s.RunDueDeadlines(context.Background(), time.Now(), 101, func(context.Context, DeadlineTask) error { return nil }); err == nil {
		t.Error("unbounded limit accepted")
	}
}
func TestDeadlineRollbackUniqueAndDue(t *testing.T) {
	s := cleanMessageTasks(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	order := "M20261129000000000001"
	schedule := func(tx *gorm.DB, version uint64, at time.Time) error {
		return s.ScheduleDeadlineTx(ctx, tx, order, "expire", version, at)
	}
	abort := errors.New("rollback")
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := schedule(tx, 1, now); err != nil {
			return err
		}
		return abort
	}); !errors.Is(err, abort) {
		t.Fatal(err)
	}
	if taskCount(t, s, "mall_deadline_tasks") != 0 {
		t.Fatal("rollback retained deadline")
	}
	for i := 0; i < 2; i++ {
		if err := s.db.Transaction(func(tx *gorm.DB) error { return schedule(tx, 1, now) }); err != nil {
			t.Fatal(err)
		}
	}
	if err := schedule(s.db, 1, now.Add(time.Millisecond)); err == nil {
		t.Fatal("changed immutable due accepted")
	}
	if err := schedule(s.db, 2, now.Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	called := 0
	if err := s.RunDueDeadlines(ctx, now, 1, func(c context.Context, d DeadlineTask) error {
		called++
		if !d.DueAt.Equal(now) || d.Version != 1 || d.Generation != 1 {
			t.Errorf("task=%+v", d)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if called != 1 {
		t.Fatalf("due calls=%d", called)
	}
	if err := s.RunDueDeadlines(ctx, now, 1, func(context.Context, DeadlineTask) error { t.Error("early or repeated task"); return nil }); err != nil {
		t.Fatal(err)
	}
}

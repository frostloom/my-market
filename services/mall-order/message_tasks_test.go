package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
	"gorm.io/gorm"
)

func readMessage(t *testing.T, s *Store, id string) messageOutboxRow {
	t.Helper()
	var r messageOutboxRow
	if err := s.db.Where("event_id = ?", id).First(&r).Error; err != nil {
		t.Fatal(err)
	}
	return r
}
func readDeadline(t *testing.T, s *Store, id uint64) deadlineRow {
	t.Helper()
	var r deadlineRow
	if err := s.db.First(&r, id).Error; err != nil {
		t.Fatal(err)
	}
	return r
}
func claimMessage(t *testing.T, s *Store, now time.Time) messageOutboxRow {
	t.Helper()
	var row messageOutboxRow
	r, err := s.claimTask(context.Background(), "mall_message_outbox", now.UnixMilli(), "", nil, &row)
	if err != nil || r == nil {
		t.Fatalf("claim %+v %v", r, err)
	}
	return row
}

func TestMessageOutboxExactJSONNumberReplayAndPublish(t *testing.T) {
	s := cleanMessageTasks(t)
	e := messageEvent("decimal")
	e.Payload = json.RawMessage(`{"precise":0.12345678901234567890123456789,"big":184467440737095516161}`)
	enqueueMessage(t, s, e, "mall_order_work_v1", time.Time{})
	changed := e
	changed.Payload = json.RawMessage(`{"precise":0.12345678901234567890123456788,"big":184467440737095516161}`)
	if err := s.EnqueueMessageTx(context.Background(), s.db, changed, "mall_order_work_v1", time.Time{}); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("different precise value accepted: %v", err)
	}
	if err := s.EnqueueMessageTx(context.Background(), s.db, e, "mall_order_work_v1", time.Time{}); err != nil {
		t.Fatalf("identical decimal replay conflicts: %v", err)
	}
	if err := s.RelayMessages(context.Background(), &fakePublisher{send: func(_ context.Context, _ string, got mallmq.Envelope, _ time.Time) error {
		if !equalPayload(string(got.Payload), string(e.Payload)) {
			t.Fatalf("payload numbers changed: %s", got.Payload)
		}
		return nil
	}}, time.Now(), 1); err != nil {
		t.Fatal(err)
	}
}

func TestMessageOutboxRawInvalidAndExtremeNumbers(t *testing.T) {
	for _, token := range []string{"1e4096", "1e-4096", strings.Repeat("9", 1024)} {
		if _, err := jsonSemantic(`{"v":` + token + `}`); err != nil {
			t.Fatalf("valid number boundary rejected: %v", err)
		}
	}
	s := cleanMessageTasks(t)
	ctx := context.Background()
	now := time.Now()
	// Deterministic input rejection before *any* SQL mutation, not a DB coercion.
	for _, payload := range []string{`{"v":1e4097}`, `{"v":1e-4097}`, `{"v":1e99999999999999999999999}`, `{"v":` + strings.Repeat("9", 1025) + `}`, `{"v":null`} {
		e := messageEvent("extreme")
		e.Payload = json.RawMessage(payload)
		if err := s.EnqueueMessageTx(ctx, nil, e, "mall_order_work_v1", time.Time{}); err == nil || strings.Contains(err.Error(), "transaction required") {
			t.Fatalf("invalid input not rejected before SQL: %v", err)
		}
	}
	if taskCount(t, s, "mall_message_outbox") != 0 {
		t.Fatal("invalid numbers wrote messages")
	}
	for i, raw := range [][]byte{nil, []byte("null"), []byte("!"), []byte(`{"v":1e4097}`)} {
		id := fmt.Sprintf("invalid-raw-%d", i)
		enqueueMessage(t, s, messageEvent(id), "mall_order_work_v1", time.Time{})
		if err := s.db.Model(&messageOutboxRow{}).Where("event_id = ?", id).Update("payload_raw", raw).Error; err != nil {
			// NOT NULL forbids SQL NULL; missing means zero authoritative bytes.
			if raw != nil {
				t.Fatal(err)
			}
			if err := s.db.Model(&messageOutboxRow{}).Where("event_id = ?", id).Update("payload_raw", []byte{}).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	calls := 0
	p := &fakePublisher{send: func(context.Context, string, mallmq.Envelope, time.Time) error { calls++; return nil }}
	if err := s.RelayMessages(ctx, p, now, 100); err == nil {
		t.Fatal("invalid raw invisible")
	}
	if calls != 0 {
		t.Fatal("invalid raw fell back to JSON projection")
	}
	var delivered int64
	if err := s.db.Model(&messageOutboxRow{}).Where("status = ?", messageDelivered).Count(&delivered).Error; err != nil {
		t.Fatal(err)
	}
	if delivered != 0 {
		t.Fatal("invalid raw falsely delivered")
	}
	if err := s.EnqueueMessageTx(ctx, s.db, messageEvent("invalid-raw-0"), "mall_order_work_v1", time.Time{}); err == nil {
		t.Fatal("replay ignored missing raw")
	}
}

func TestMessageOutboxJSONTypeAndNull(t *testing.T) {
	s := cleanMessageTasks(t)
	e := messageEvent("json-types")
	e.Payload = json.RawMessage(`{"v":1}`)
	enqueueMessage(t, s, e, "mall_order_work_v1", time.Time{})
	e.Payload = json.RawMessage(`{"v":"1"}`)
	if err := s.EnqueueMessageTx(context.Background(), s.db, e, "mall_order_work_v1", time.Time{}); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("JSON string/number conflated: %v", err)
	}
	e.Payload = json.RawMessage(`{"v":1.0}`)
	enqueueMessage(t, s, e, "mall_order_work_v1", time.Time{})
	e.EventID = "null"
	e.Payload = json.RawMessage(" \n null \t")
	if err := s.EnqueueMessageTx(context.Background(), nil, e, "mall_order_work_v1", time.Time{}); err == nil || strings.Contains(err.Error(), "transaction required") {
		t.Fatalf("null not rejected before transaction: %v", err)
	}
}
func TestMessageOutboxCrashLeaseRecoveryAndLateFinish(t *testing.T) {
	for _, sentBeforeCrash := range []bool{false, true} {
		t.Run(fmt.Sprintf("send_before_crash_%v", sentBeforeCrash), func(t *testing.T) {
			s := cleanMessageTasks(t)
			ctx := context.Background()
			now := time.Now().UTC().Truncate(time.Millisecond)
			enqueueMessage(t, s, messageEvent("crash"), "mall_order_work_v1", time.Time{})
			old := claimMessage(t, s, now)
			sends := 0
			effects := map[string]bool{}
			p := &fakePublisher{send: func(_ context.Context, _ string, e mallmq.Envelope, _ time.Time) error {
				sends++
				effects[e.EventID] = true
				return nil
			}}
			if sentBeforeCrash {
				if err := p.Publish(ctx, old.Topic, old.envelope(), time.Time{}); err != nil {
					t.Fatal(err)
				}
			}
			// Simulated process loss: no finish SQL. Reopen Store (not cached state).
			recovered := openOrderTestStore(t)
			if err := recovered.RelayMessages(ctx, p, now.Add(29*time.Second), 1); err != nil {
				t.Fatal(err)
			}
			if sends != map[bool]int{false: 0, true: 1}[sentBeforeCrash] {
				t.Fatal("lease stolen before expiry")
			}
			if err := recovered.RelayMessages(ctx, p, now.Add(30*time.Second), 1); err != nil {
				t.Fatal(err)
			}
			row := readMessage(t, recovered, "crash")
			if row.Status != messageDelivered || row.Generation != 2 || row.AttemptCount != 2 || row.LeaseOwner != "" {
				t.Fatalf("recovered row=%+v", row)
			}
			if len(effects) != 1 || sends != map[bool]int{false: 1, true: 2}[sentBeforeCrash] {
				t.Fatalf("sends=%d effects=%v", sends, effects)
			}
			if err := s.finishTask(ctx, "mall_message_outbox", old.TaskReceipt, now.Add(30*time.Second).UnixMilli(), nil); !errors.Is(err, ErrTaskLeaseLost) {
				t.Fatalf("late finish=%v", err)
			}
			if err := s.renewTaskLease(ctx, "mall_message_outbox", old.TaskReceipt, now.Add(30*time.Second).UnixMilli()); !errors.Is(err, ErrTaskLeaseLost) {
				t.Fatalf("late renewal=%v", err)
			}
		})
	}
}
func TestMessageOutboxDBMarkFailureAndUnknownAcceptance(t *testing.T) {
	s := cleanMessageTasks(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	enqueueMessage(t, s, messageEvent("unknown"), "mall_order_work_v1", time.Time{})
	calls := 0
	effects := map[string]bool{}
	p := &fakePublisher{send: func(_ context.Context, _ string, e mallmq.Envelope, _ time.Time) error {
		calls++
		effects[e.EventID] = true
		if calls == 1 {
			return errors.New("receipt unknown")
		}
		return nil
	}}
	if err := s.RelayMessages(ctx, p, now, 1); err == nil {
		t.Fatal("unknown send not reported")
	}
	row := readMessage(t, s, "unknown")
	if row.Status != messagePending || row.AttemptCount != 1 || row.LastError == "" || row.NextRunAt <= now.UnixMilli() {
		t.Fatalf("retry row=%+v", row)
	}
	if err := s.RelayMessages(ctx, p, time.UnixMilli(row.NextRunAt), 1); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || len(effects) != 1 {
		t.Fatalf("unknown replay=%d effects=%v", calls, effects)
	}
	enqueueMessage(t, s, messageEvent("dbmark"), "mall_order_work_v1", time.Time{})
	// Fail the actual update after successful fake broker acceptance, not Send.
	const callback = "task2:fail-mark"
	if err := s.db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "mall_message_outbox" {
			if values, ok := tx.Statement.Dest.(map[string]any); ok && values["status"] == messageDelivered {
				tx.AddError(errors.New("injected DB mark failure"))
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	err := s.RelayMessages(ctx, p, now.Add(time.Second), 1)
	if removeErr := s.db.Callback().Update().Remove(callback); removeErr != nil {
		t.Fatal(removeErr)
	}
	if err == nil {
		t.Fatal("DBmark failure hidden")
	}
	row = readMessage(t, s, "dbmark")
	if row.Status != messagePending || row.Generation != 1 || row.LeaseOwner == "" {
		t.Fatalf("failed mark lost receipt %+v", row)
	}
	if err := s.RelayMessages(ctx, p, time.UnixMilli(row.LeaseUntil), 1); err != nil {
		t.Fatal(err)
	}
	if readMessage(t, s, "dbmark").Generation != 2 || calls != 4 || len(effects) != 2 {
		t.Fatalf("mark replay calls=%d effects=%v", calls, effects)
	}
}
func TestMessageOutboxConcurrentClaimAndSQLOutsideSend(t *testing.T) {
	s := cleanMessageTasks(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	for i := 0; i < 8; i++ {
		enqueueMessage(t, s, messageEvent(fmt.Sprintf("concurrent-%d", i)), "mall_order_work_v1", time.Time{})
	}
	var mu sync.Mutex
	sent := map[string]int{}
	p := &fakePublisher{send: func(c context.Context, _ string, e mallmq.Envelope, _ time.Time) error {
		// Same-row locking query would time out if Relay held its claim transaction.
		if err := s.db.WithContext(c).Transaction(func(tx *gorm.DB) error {
			return tx.Exec("SELECT id FROM mall_message_outbox WHERE event_id = ? FOR UPDATE", e.EventID).Error
		}); err != nil {
			return err
		}
		mu.Lock()
		sent[e.EventID]++
		mu.Unlock()
		return nil
	}}
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- s.RelayMessages(ctx, p, now, 2) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(sent) != 8 {
		t.Fatalf("sent=%v", sent)
	}
	for _, n := range sent {
		if n != 1 {
			t.Fatal("duplicate live claim")
		}
	}
}
func TestMessageOutboxRetryDoesNotExhaustAndKeepsOriginalDelay(t *testing.T) {
	s := cleanMessageTasks(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	at := now.Add(-time.Millisecond)
	enqueueMessage(t, s, messageEvent("retry"), "mall_order_deadlines_v1", at)
	p := &fakePublisher{send: func(_ context.Context, topic string, _ mallmq.Envelope, delay time.Time) error {
		if topic != "mall_order_work_v1" || !delay.IsZero() {
			t.Error("past delay")
		}
		return errors.New("ordinary dependency unavailable")
	}}
	for i := 0; i < 12; i++ {
		if err := s.RelayMessages(ctx, p, now, 1); err == nil {
			t.Fatal("failure hidden")
		}
		row := readMessage(t, s, "retry")
		if row.Status != messagePending || row.AttemptCount != uint64(i+1) || row.Topic != "mall_order_deadlines_v1" || row.DeliverAt != at.UnixMilli() {
			t.Fatalf("row=%+v", row)
		}
		now = time.UnixMilli(row.NextRunAt)
	}
}

func TestDeadlineCrashGenerationRetryAndDisorderedVersions(t *testing.T) {
	s := cleanMessageTasks(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	order := "M20261129000000000001"
	for _, v := range []uint64{3, 1, 2} {
		if err := s.ScheduleDeadlineTx(ctx, s.db, order, "expire", v, now); err != nil {
			t.Fatal(err)
		}
	}
	var old deadlineRow
	r, err := s.claimTask(ctx, "mall_deadline_tasks", now.UnixMilli(), "due_at <= ?", []any{now.UnixMilli()}, &old)
	if err != nil || r == nil {
		t.Fatalf("claim %v", err)
	}
	// Business-side effect stub is cash-independent and keyed by immutable identity.
	effects := map[uint64]bool{old.Version: true}
	calls := 0
	handler := func(c context.Context, d DeadlineTask) error {
		calls++
		effects[d.Version] = true
		if deadline, ok := c.Deadline(); !ok || time.Until(deadline) > 5*time.Second {
			t.Error("unbounded handler")
		}
		return nil
	}
	recovered := openOrderTestStore(t)
	if err := recovered.RunDueDeadlines(ctx, now, 100, handler); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("live lease claimed calls=%d", calls)
	}
	if err := recovered.RunDueDeadlines(ctx, now.Add(30*time.Second), 100, handler); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || len(effects) != 3 {
		t.Fatalf("replay calls=%d effects=%v", calls, effects)
	}
	if err := s.finishTask(ctx, "mall_deadline_tasks", old.TaskReceipt, now.Add(30*time.Second).UnixMilli(), nil); !errors.Is(err, ErrTaskLeaseLost) {
		t.Fatalf("late deadline=%v", err)
	}
	row := readDeadline(t, s, old.ID)
	if row.Generation != 2 || row.Status != deadlineDone {
		t.Fatalf("row=%+v", row)
	}
	if err := s.ScheduleDeadlineTx(ctx, s.db, order, "expire", old.Version, now); err != nil {
		t.Fatal(err)
	}
	if err := recovered.RunDueDeadlines(ctx, now.Add(time.Minute), 100, handler); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatal("done replay scheduled again")
	}
	if err := s.ScheduleDeadlineTx(ctx, s.db, order, "dependency", 1, now); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		if err := s.RunDueDeadlines(ctx, now, 1, func(context.Context, DeadlineTask) error { return errors.New("dependency down") }); err == nil {
			t.Fatal("dependency failure hidden")
		}
		var row deadlineRow
		if err := s.db.Where("task_type = ?", "dependency").First(&row).Error; err != nil {
			t.Fatal(err)
		}
		if row.Status != deadlinePending || row.AttemptCount != uint64(i+1) {
			t.Fatalf("row=%+v", row)
		}
		now = time.UnixMilli(row.NextRunAt)
	}
}
func TestDeadlineExplicitLeaseRenewal(t *testing.T) {
	s := cleanMessageTasks(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	if err := s.ScheduleDeadlineTx(ctx, s.db, "M20261129000000000001", "expire", 1, now); err != nil {
		t.Fatal(err)
	}
	var row deadlineRow
	r, err := s.claimTask(ctx, "mall_deadline_tasks", now.UnixMilli(), "", nil, &row)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	if err := s.renewTaskLease(ctx, "mall_deadline_tasks", *r, now.Add(20*time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := s.RunDueDeadlines(ctx, now.Add(30*time.Second), 1, func(context.Context, DeadlineTask) error { t.Error("renewal ignored"); return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.finishTask(ctx, "mall_deadline_tasks", *r, now.Add(40*time.Second).UnixMilli(), nil); err != nil {
		t.Fatal(err)
	}
}
func TestMessageOutboxGenerationFenceWhileNewOwnerPending(t *testing.T) {
	s := cleanMessageTasks(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	enqueueMessage(t, s, messageEvent("generation"), "mall_order_work_v1", time.Time{})
	old := claimMessage(t, s, now)
	current := claimMessage(t, s, now.Add(30*time.Second))
	if current.Generation != old.Generation+1 || current.LeaseOwner == old.LeaseOwner {
		t.Fatal("receipt not renewed")
	}
	if err := s.finishTask(ctx, "mall_message_outbox", old.TaskReceipt, now.Add(31*time.Second).UnixMilli(), nil); !errors.Is(err, ErrTaskLeaseLost) {
		t.Fatalf("stale generation finish=%v", err)
	}
	row := readMessage(t, s, "generation")
	if row.Status != messagePending || row.LeaseOwner != current.LeaseOwner || row.Generation != current.Generation {
		t.Fatalf("late owner wrote %+v", row)
	}
	if err := s.finishTask(ctx, "mall_message_outbox", current.TaskReceipt, now.Add(31*time.Second).UnixMilli(), nil); err != nil {
		t.Fatal(err)
	}
}
func TestDeadlineGenerationFenceDBMarkAndAcceptanceSeparation(t *testing.T) {
	s := cleanMessageTasks(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	if err := s.ScheduleDeadlineTx(ctx, s.db, "M20261129000000000001", "expire", 1, now); err != nil {
		t.Fatal(err)
	}
	enqueueMessage(t, s, messageEvent("acceptance"), "mall_order_deadlines_v1", now)
	if err := s.RelayMessages(ctx, &fakePublisher{send: func(context.Context, string, mallmq.Envelope, time.Time) error { return nil }}, now, 1); err != nil {
		t.Fatal(err)
	}
	var old deadlineRow
	if err := s.db.First(&old).Error; err != nil {
		t.Fatal(err)
	}
	if old.Status != deadlinePending || old.Generation != 0 {
		t.Fatal("message acceptance completed business deadline")
	}
	var first deadlineRow
	r, err := s.claimTask(ctx, "mall_deadline_tasks", now.UnixMilli(), "", nil, &first)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	var current deadlineRow
	next, err := s.claimTask(ctx, "mall_deadline_tasks", now.Add(30*time.Second).UnixMilli(), "", nil, &current)
	if err != nil || next == nil {
		t.Fatal(err)
	}
	if err := s.finishTask(ctx, "mall_deadline_tasks", *r, now.Add(31*time.Second).UnixMilli(), nil); !errors.Is(err, ErrTaskLeaseLost) {
		t.Fatalf("late generation accepted: %v", err)
	}
	// Actual SQL failure after handler's idempotent stub effect; retry is required.
	const cb = "task2:deadline-mark"
	if err := s.db.Callback().Update().Before("gorm:update").Register(cb, func(tx *gorm.DB) {
		if tx.Statement.Table == "mall_deadline_tasks" {
			if v, ok := tx.Statement.Dest.(map[string]any); ok && v["status"] == messageDelivered {
				tx.AddError(errors.New("deadline DB mark failure"))
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	err = s.finishTask(ctx, "mall_deadline_tasks", *next, now.Add(31*time.Second).UnixMilli(), nil)
	if removeErr := s.db.Callback().Update().Remove(cb); removeErr != nil {
		t.Fatal(removeErr)
	}
	if err == nil {
		t.Fatal("DB mark failure hidden")
	}
	effects := map[string]bool{"M20261129000000000001:expire:1": true}
	calls := 1
	if err := s.RunDueDeadlines(ctx, now.Add(60*time.Second), 1, func(_ context.Context, d DeadlineTask) error {
		calls++
		effects[fmt.Sprintf("%s:%s:%d", d.OrderNo, d.TaskType, d.Version)] = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || len(effects) != 1 || readDeadline(t, s, old.ID).Generation != 3 {
		t.Fatal("cash-independent retry lost business identity")
	}
}
func TestDeadlineActionBudgetExpiredAndPending(t *testing.T) {
	s := cleanMessageTasks(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	if err := s.ScheduleDeadlineTx(ctx, s.db, "M20261129000000000001", "expire", 1, now); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err := s.RunDueDeadlines(ctx, now, 1, func(c context.Context, _ DeadlineTask) error { <-c.Done(); return c.Err() })
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 7*time.Second {
		t.Fatalf("action budget elapsed=%v err=%v", time.Since(start), err)
	}
	var row deadlineRow
	if err := s.db.First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Status != deadlinePending || row.LeaseOwner != "" || row.NextRunAt <= now.UnixMilli() {
		t.Fatalf("expired action row=%+v", row)
	}
}

func TestDeadlineUTCUnixMillisecondsLocLocal(t *testing.T) {
	s := cleanMessageTasks(t)
	ctx := context.Background()
	// DSN is loc=Local under scripts/run-order-tests.sh; prove nonUTC rather than skip it.
	_, offset := time.Now().Zone()
	if offset == 0 {
		t.Fatal("run under a non-UTC TZ to prove loc=Local contract")
	}
	at := time.Date(2026, 12, 1, 0, 0, 0, 123999999, time.UTC)
	if err := s.ScheduleDeadlineTx(ctx, s.db, "M20261129000000000001", "expire", 1, at.In(time.Local)); err != nil {
		t.Fatal(err)
	}
	var row deadlineRow
	if err := s.db.First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.DueAt != at.UnixMilli() || row.task().DueAt.Location() != time.UTC || row.task().DueAt.Nanosecond() != 123000000 {
		t.Fatalf("UTC epoch shifted %+v", row)
	}
	enqueueMessage(t, s, messageEvent("utc"), "mall_order_deadlines_v1", at.In(time.Local))
	if readMessage(t, s, "utc").DeliverAt != at.UnixMilli() {
		t.Fatal("deliver epoch shifted")
	}
	if err := s.RunDueDeadlines(ctx, time.UnixMilli(at.UnixMilli()-1), 1, func(context.Context, DeadlineTask) error { t.Error("one ms early"); return nil }); err != nil {
		t.Fatal(err)
	}
	calls := 0
	if err := s.RunDueDeadlines(ctx, time.UnixMilli(at.UnixMilli()), 1, func(_ context.Context, d DeadlineTask) error {
		calls++
		if d.DueAt.UnixMilli() != at.UnixMilli() {
			t.Fatal("wrong due instant")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("exact millisecond calls=%d", calls)
	}
}

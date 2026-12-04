// Task4a fix-round tests (Important #1-#3 + binding minor contract fixes).
// Owned disposable schema only; scripts/run-order-tests.sh runs loc=Local under
// a non-UTC TZ so time.Local is never mutated inside a single test process.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// Important #1: strict per-event-type payload decode + deadline anchors

// payloadOf returns the raw JSON payload bytes of an envelope.
func payloadOf(env mallmq.Envelope) []byte { return []byte(env.Payload) }

func deadlinePayload(env mallmq.Envelope, m map[string]any) []byte {
	out := map[string]any{
		"event_id": env.EventID, "event_type": env.EventType, "schema_version": env.SchemaVersion,
		"aggregate_id": env.AggregateID, "aggregate_version": env.AggregateVersion,
		"occurred_at_ms": env.OccurredAtMs, "payload": m,
	}
	raw, _ := json.Marshal(out)
	return raw
}

// createdOrderWithDeadline makes a created ordinary order and returns it with
// its scheduled ordinary deadline row.
func createdOrderWithDeadline(t *testing.T, s *Store, ctx context.Context, idem string) (*Order, deadlineRow) {
	t.Helper()
	o, err := s.CreateCartOrder(ctx, testTenantA, idem, []Line{{GoodsID: 113, Qty: 1}})
	if err != nil {
		t.Fatalf("CreateCartOrder: %v", err)
	}
	var d deadlineRow
	if err := s.db.Where("order_no = ? AND task_type = ?", o.OrderNo, ordinaryPaymentTimeout).First(&d).Error; err != nil {
		t.Fatalf("load deadline: %v", err)
	}
	return o, d
}

func TestTask4aFix1DeadlineEnvelopeRequeueAllKinds(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	o, d := createdOrderWithDeadline(t, s, ctx, "t4af1-deadline-env")

	env := mallmq.Envelope{EventID: "order.deadline:" + uitoa(d.ID) + ":" + uitoa(d.Generation), EventType: "order.deadline", SchemaVersion: 1, AggregateID: o.OrderNo, AggregateVersion: 1, OccurredAtMs: o.CreatedAt.UnixMilli()}
	env.Payload = json.RawMessage(`{"task_id":` + uitoa(d.ID) + `,"generation":` + uitoa(d.Generation) + `,"task_type":"` + ordinaryPaymentTimeout + `","version":1}`)
	body := deadlinePayload(env, map[string]any{"task_id": d.ID, "generation": d.Generation, "task_type": ordinaryPaymentTimeout, "version": 1})

	// A valid deadline envelope is now requeueable from the failed-message inbox.
	id := isolatedRaw(t, s, "mall_order_deadlines_v1", env.EventID, body)
	if err := s.RequeueFailedMessage(ctx, id, 0, "ops", "retry deadline"); err != nil {
		t.Fatalf("deadline failed-message requeue: %v", err)
	}
	var out messageOutboxRow
	if err := s.db.Where("event_id = ?", env.EventID).First(&out).Error; err != nil {
		t.Fatalf("deadline message not re-emitted: %v", err)
	}
	if out.DeliverAt != d.DueAt || string(out.PayloadRaw) != string(env.Payload) {
		t.Fatalf("deadline republish altered due/raw: %+v", out)
	}
	if got := readFailedMessage(t, s, id); got.Status != messageDelivered || got.Generation != 1 {
		t.Fatalf("deadline inbox after requeue = %+v", got)
	}

	// Same for a failed outbox deadline row.
	if err := s.db.Model(&messageOutboxRow{}).Where("event_id = ?", env.EventID).Updates(map[string]any{"status": messageFailed, "last_error": "injected"}).Error; err != nil {
		t.Fatal(err)
	}
	var msg messageOutboxRow
	if err := s.db.Where("event_id = ?", env.EventID).First(&msg).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueMessageOutbox(ctx, msg.ID, msg.Generation, "ops", "retry publish"); err != nil {
		t.Fatalf("deadline outbox requeue: %v", err)
	}
	if got := readMessage(t, s, env.EventID); got.Status != messagePending || got.Generation != msg.Generation+1 {
		t.Fatalf("deadline outbox after requeue = %+v", got)
	}
}

func TestTask4aFix1DeadlinePayloadStrictDecode(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	o, d := createdOrderWithDeadline(t, s, ctx, "t4af1-deadline-strict")

	mk := func(payload string) (mallmq.Envelope, []byte) {
		env := mallmq.Envelope{EventID: "order.deadline:" + uitoa(d.ID) + ":" + uitoa(d.Generation), EventType: "order.deadline", SchemaVersion: 1, AggregateID: o.OrderNo, AggregateVersion: 1, OccurredAtMs: o.CreatedAt.UnixMilli(), Payload: json.RawMessage(payload)}
		body := deadlinePayload(env, nil)
		// Replace the payload object with the raw test payload, preserving the envelope.
		var obj map[string]any
		_ = json.Unmarshal(body, &obj)
		obj["payload"] = json.RawMessage(payload)
		raw, _ := json.Marshal(obj)
		return env, raw
	}
	base := `"task_id":` + uitoa(d.ID) + `,"generation":` + uitoa(d.Generation) + `,"task_type":"` + ordinaryPaymentTimeout + `","version":1`
	cases := []struct{ name, payload string }{
		{"missing_version", `{` + `"task_id":` + uitoa(d.ID) + `,"generation":` + uitoa(d.Generation) + `,"task_type":"` + ordinaryPaymentTimeout + `"}`},
		{"null_generation", `{` + `"task_id":` + uitoa(d.ID) + `,"generation":null,"task_type":"` + ordinaryPaymentTimeout + `","version":1}`},
		{"unknown_field", `{` + base + `,"extra":1}`},
		{"wrong_type", `{` + `"task_id":` + uitoa(d.ID) + `,"generation":` + uitoa(d.Generation) + `,"task_type":"promotion_expire","version":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env, body := mk(tc.payload)
			id := isolatedRaw(t, s, "mall_order_deadlines_v1", env.EventID+"-"+tc.name, body)
			if err := s.RequeueFailedMessage(ctx, id, 0, "ops", "retry"); !errors.Is(err, ErrTaskUnsafeRecovery) {
				t.Fatalf("invalid deadline payload %s err = %v", tc.name, err)
			}
			if got := readFailedMessage(t, s, id); got.Status != messagePending {
				t.Fatalf("invalid deadline payload mutated inbox: %+v", got)
			}
		})
	}
}

func TestTask4aFix1WorkPayloadStrictDecode(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	s.billing = &stubBilling{}
	o, task := paidCreditOrder(t, s, ctx, "t4af1-work-strict")
	env := mallmq.Envelope{EventID: "order.fulfillment:" + uitoa(task.ID) + ":" + uitoa(task.Generation), EventType: "order.fulfillment", SchemaVersion: 1, AggregateID: o.OrderNo, AggregateVersion: 1, OccurredAtMs: time.Now().UnixMilli(), Payload: json.RawMessage(`{"task_id":` + uitoa(task.ID) + `,"generation":` + uitoa(task.Generation) + `}`)}
	body := deadlinePayload(env, map[string]any{"task_id": task.ID, "generation": task.Generation})
	// A deadline-only field in a work payload is rejected (strict per type).
	badEnv := env
	badEnv.Payload = json.RawMessage(`{"task_id":` + uitoa(task.ID) + `,"generation":` + uitoa(task.Generation) + `,"version":1}`)
	var obj map[string]any
	_ = json.Unmarshal(body, &obj)
	obj["payload"] = badEnv.Payload
	badBody, _ := json.Marshal(obj)
	id := isolatedRaw(t, s, "mall_order_work_v1", env.EventID, badBody)
	if err := s.RequeueFailedMessage(ctx, id, 0, "ops", "retry"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("work payload with deadline field err = %v", err)
	}
	// The correct work envelope is accepted. Republishing an event id that the
	// original paid transaction already wrote is intentionally a conflict (the
	// pre-existing immutable message wins); the durable outbox is untouched.
	goodID := isolatedRaw(t, s, "mall_order_work_v1", env.EventID+"-good", body)
	if err := s.RequeueFailedMessage(ctx, goodID, 0, "ops", "retry"); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("duplicate business event err = %v, want ErrTaskConflict (no silent overwrite)", err)
	}
	// The pre-existing message is unchanged.
	if got := readMessage(t, s, env.EventID); string(got.PayloadRaw) != string(payloadOf(env)) {
		t.Fatalf("pre-existing message mutated: %+v", got)
	}
}

// ---------------------------------------------------------------------------
// Minor #5: terminal order / lock sequence

func TestTask4aFix1TerminalOrderRawRequeueRejected(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	s.billing = &stubBilling{}
	o, task := paidCreditOrder(t, s, ctx, "t4af1-terminal")
	payload, _ := json.Marshal(struct {
		TaskID     uint64 `json:"task_id"`
		Generation uint64 `json:"generation"`
	}{task.ID, task.Generation})
	env := mallmq.Envelope{EventID: "order.fulfillment:" + uitoa(task.ID) + ":" + uitoa(task.Generation), EventType: "order.fulfillment", SchemaVersion: 1, AggregateID: o.OrderNo, AggregateVersion: 1, OccurredAtMs: time.Now().UnixMilli(), Payload: payload}
	body := deadlinePayload(env, map[string]any{"task_id": task.ID, "generation": task.Generation})
	id := isolatedRaw(t, s, "mall_order_work_v1", env.EventID, body)
	// Order is refunded while the task stays pending: business is terminal.
	if err := s.db.Model(&orderRow{}).Where("order_no = ?", o.OrderNo).Update("status", orderStatusRefunded).Error; err != nil {
		t.Fatal(err)
	}
	var auditBefore int64
	if err := s.db.Model(&taskAuditRow{}).Count(&auditBefore).Error; err != nil {
		t.Fatal(err)
	}
	var outboxBefore int64
	if err := s.db.Model(&messageOutboxRow{}).Count(&outboxBefore).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueFailedMessage(ctx, id, 0, "ops", "retry"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("terminal-order requeue err = %v", err)
	}
	// No audit, no new outbox row, inbox/raw unchanged.
	var auditAfter, outboxAfter int64
	if err := s.db.Model(&taskAuditRow{}).Count(&auditAfter).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&messageOutboxRow{}).Count(&outboxAfter).Error; err != nil {
		t.Fatal(err)
	}
	if auditAfter != auditBefore || outboxAfter != outboxBefore {
		t.Fatalf("terminal requeue mutated audit/outbox: %d→%d, %d→%d", auditBefore, auditAfter, outboxBefore, outboxAfter)
	}
	if got := readFailedMessage(t, s, id); got.Status != messagePending || got.Generation != 0 {
		t.Fatalf("terminal requeue mutated inbox: %+v", got)
	}
}

// ---------------------------------------------------------------------------
// Important #2: fair keyset cursors across missing-deadline scans

func TestTask4aFix1MissingDeadlineFairCursor(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	var orderNos []string
	for i := 0; i < 3; i++ {
		o, err := s.CreateCartOrder(ctx, testTenantA, "t4af1-fair-"+uitoa(uint64(i)), []Line{{GoodsID: 113, Qty: 1}})
		if err != nil {
			t.Fatal(err)
		}
		orderNos = append(orderNos, o.OrderNo)
		if err := s.db.Exec("DELETE FROM mall_deadline_tasks WHERE order_no = ?", o.OrderNo).Error; err != nil {
			t.Fatal(err)
		}
	}
	// A real SQL trigger makes scheduling the first candidate fail; later
	// candidates must still be scheduled across bounded scans (cursor advances
	// on failure and wraps), not starved by the low-ID failure. Limit 2 of 3
	// means the first pass cannot reach the highest order.
	if err := s.db.Exec("CREATE TRIGGER t4af1_reject_deadline BEFORE INSERT ON mall_deadline_tasks FOR EACH ROW BEGIN IF NEW.order_no = '" + orderNos[0] + "' THEN SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='injected deadline failure'; END IF; END").Error; err != nil {
		t.Fatalf("trigger: %v", err)
	}
	if err := s.RunDueOrderTasks(ctx, time.Now(), 2); err == nil {
		t.Fatal("injected failure not reported")
	}
	var secondOK int64
	if err := s.db.Model(&deadlineRow{}).Where("order_no = ?", orderNos[2]).Count(&secondOK).Error; err != nil {
		t.Fatal(err)
	}
	if secondOK != 0 {
		t.Fatal("test premise wrong: highest order reached in the first bounded pass")
	}
	// A later scan must advance past the failed low-ID item and schedule it.
	// The low-ID failure is now behind the cursor, so this pass reaches the tail
	// and is a clean no-error pass; that proves the cursor advanced on failure.
	if err := s.RunDueOrderTasks(ctx, time.Now(), 2); err != nil {
		t.Fatalf("second pass unexpectedly re-hit the failed low-ID item: %v", err)
	}
	if err := s.db.Model(&deadlineRow{}).Where("order_no = ?", orderNos[2]).Count(&secondOK).Error; err != nil {
		t.Fatal(err)
	}
	if secondOK != 1 {
		t.Fatalf("highest order not reached after cursor advance past failure")
	}
	if err := s.db.Exec("DROP TRIGGER t4af1_reject_deadline").Error; err != nil {
		t.Fatal(err)
	}
	// Once the failure clears and the cursor wraps, the first order is scheduled.
	for i := 0; i < 4 && secondOK == 1; i++ {
		_ = s.RunDueOrderTasks(ctx, time.Now(), 1)
		var n int64
		if err := s.db.Model(&deadlineRow{}).Where("order_no = ?", orderNos[0]).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n == 1 {
			break
		}
	}
	var firstOK int64
	if err := s.db.Model(&deadlineRow{}).Where("order_no = ?", orderNos[0]).Count(&firstOK).Error; err != nil {
		t.Fatal(err)
	}
	if firstOK != 1 {
		t.Fatalf("cursor never wrapped back to the failed low-ID order")
	}
}

// ---------------------------------------------------------------------------
// Important #3: deterministic due-1ms / equality boundary with injected clock

func TestTask4aFix1DeadlineBoundaryDeterministic(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	snapshotStock(t, s, 113)
	base := time.Now().Truncate(time.Millisecond)
	// The store clock drives order creation so DueAt is deterministic.
	s.now = func() time.Time { return base }
	o, err := s.CreateCartOrder(ctx, testTenantA, "t4af1-boundary", []Line{{GoodsID: 113, Qty: 1}})
	if err != nil {
		t.Fatal(err)
	}
	var d deadlineRow
	if err := s.db.Where("order_no = ? AND task_type = ?", o.OrderNo, ordinaryPaymentTimeout).First(&d).Error; err != nil {
		t.Fatal(err)
	}
	before := stockOf(t, s, 113)

	// 1ms before due: not due, not closed, stock untouched.
	s.now = func() time.Time { return time.UnixMilli(d.DueAt - 1) }
	if err := s.ProcessDeadlineByID(ctx, d.ID, d.Generation); err == nil {
		t.Fatal("deadline closed 1ms early")
	}
	if row := orderByNo(t, s, o.OrderNo); row.Status != orderStatusCreated {
		t.Fatalf("order closed early: %+v", row)
	}
	if stockOf(t, s, 113) != before {
		t.Fatal("stock restocked before due")
	}

	// Exactly at due: closes once and restocks once.
	s.now = func() time.Time { return time.UnixMilli(d.DueAt) }
	if err := s.ProcessDeadlineByID(ctx, d.ID, d.Generation); err != nil {
		t.Fatalf("deadline at due: %v", err)
	}
	if row := orderByNo(t, s, o.OrderNo); row.Status != orderStatusClosed || row.ClosedReason != closedReasonTimeout {
		t.Fatalf("order not closed at due: %+v", row)
	}
	if got := stockOf(t, s, 113); got != before+1 {
		t.Fatalf("restock at due = %d want %d", got, before+1)
	}
	// A replay at the same instant is an idempotent no-op (no second restock).
	cur := deadlineByID(t, s, d.ID)
	if err := s.ProcessDeadlineByID(ctx, d.ID, cur.Generation); err != nil {
		t.Fatalf("deadline replay: %v", err)
	}
	if got := stockOf(t, s, 113); got != before+1 {
		t.Fatalf("replay double-restocked: %d", got)
	}
}

// ---------------------------------------------------------------------------
// Past-due deadline on the NORMAL work channel stays a deadline

func TestTask4aFix1PastDueDeadlineWorkChannel(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	o, d := createdOrderWithDeadline(t, s, ctx, "t4af1-pastdue")
	payload := `{"task_id":` + uitoa(d.ID) + `,"generation":` + uitoa(d.Generation) + `,"task_type":"` + ordinaryPaymentTimeout + `","version":1}`
	env := mallmq.Envelope{EventID: "order.deadline:" + uitoa(d.ID) + ":" + uitoa(d.Generation), EventType: "order.deadline", SchemaVersion: 1, AggregateID: o.OrderNo, AggregateVersion: 1, OccurredAtMs: o.CreatedAt.UnixMilli(), Payload: json.RawMessage(payload)}
	body := deadlinePayload(env, map[string]any{"task_id": d.ID, "generation": d.Generation, "task_type": ordinaryPaymentTimeout, "version": 1})
	// Drop the original DELAY outbox row so this exercises a past-due deadline
	// that only exists on the NORMAL work channel (no same-event-id DELAY row).
	if err := s.db.Exec("DELETE FROM mall_message_outbox WHERE aggregate_id = ?", o.OrderNo).Error; err != nil {
		t.Fatal(err)
	}
	// A deadline that has become past-due is relayed on NORMAL work; requeue must
	// validate it as a deadline (not reject or reinterpret as fulfillment).
	id := isolatedRaw(t, s, "mall_order_work_v1", env.EventID, body)
	if err := s.RequeueFailedMessage(ctx, id, 0, "ops", "past-due deadline"); err != nil {
		t.Fatalf("past-due deadline on work channel rejected: %v", err)
	}
	var out messageOutboxRow
	if err := s.db.Where("event_id = ?", env.EventID).First(&out).Error; err != nil {
		t.Fatalf("deadline not re-emitted: %v", err)
	}
	if out.EventType != "order.deadline" || out.DeliverAt != 0 {
		t.Fatalf("past-due deadline lost type or was re-delayed: %+v", out)
	}
}

// ---------------------------------------------------------------------------
// Minor #9 / anchor: malformed republish payload surfaces a validation error

func TestTask4aFix1RepublishPayloadErrorSurfaced(t *testing.T) {
	if _, err := decodeTaskPayload([]byte(`{"task_id":1}`), []string{"task_id", "generation"}); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("missing field err = %v", err)
	}
}

// ---------------------------------------------------------------------------
// guard: unclosed-but-unused helpers kept referenced

var _ = gorm.ErrRecordNotFound
var _ = status.Error
var _ = codes.OK

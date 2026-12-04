// Task4a execution-core/safe-recovery behavior tests (owned disposable schema
// only; launched by scripts/run-order-tests.sh with loc=Local, non-UTC TZ).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallmq"
	billingv1 "github.com/frostloom/my-market/pkg/proto/billing/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ---------------------------------------------------------------------------
// helpers

// ownedTaskStore is the owned random schema store used by every 4a test.
func ownedTaskStore(t *testing.T) *Store {
	t.Helper()
	return cleanMessageTasks(t)
}

func uitoa(v uint64) string { return strconv.FormatUint(v, 10) }

// paidCreditOrder creates a recharge order (goods 201 → face 1000 bonus 0) and
// pays it under MQ mode, returning the paid order and its single task row.
func paidCreditOrder(t *testing.T, s *Store, ctx context.Context, idem string) (*Order, executionTaskRow) {
	t.Helper()
	o, err := s.CreateRechargeOrder(ctx, testTenantA, 201, idem)
	if err != nil {
		t.Fatalf("CreateRechargeOrder: %v", err)
	}
	if err := s.MarkPaidTx(ctx, Callback{OrderNo: o.OrderNo, Provider: "mock", TradeNo: "t-" + idem, Paid: true, AmountCent: o.AmountCent}); err != nil {
		t.Fatalf("MarkPaidTx: %v", err)
	}
	var row executionTaskRow
	if err := s.db.Where("order_no = ?", o.OrderNo).First(&row).Error; err != nil {
		t.Fatalf("load task: %v", err)
	}
	return o, row
}

func taskByID(t *testing.T, s *Store, id uint64) executionTaskRow {
	t.Helper()
	var row executionTaskRow
	if err := s.db.Where("id = ?", id).First(&row).Error; err != nil {
		t.Fatalf("load task %d: %v", id, err)
	}
	return row
}

func orderByNo(t *testing.T, s *Store, orderNo string) orderRow {
	t.Helper()
	var row orderRow
	if err := s.db.Where("order_no = ?", orderNo).First(&row).Error; err != nil {
		t.Fatalf("load order %s: %v", orderNo, err)
	}
	return row
}

func mustPayload(t *testing.T, raw []byte) executionPayload {
	t.Helper()
	var p executionPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	return p
}

// ---------------------------------------------------------------------------
// execution payload snapshot

func TestTask4aSnapshotCreditCeilingAndFaceZeroBonus(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	o, task := paidCreditOrder(t, s, ctx, "t4a-ceiling")

	var item orderItemRow
	if err := s.db.Where("order_id = ? AND line_no = ?", o.ID, task.LineNo).First(&item).Error; err != nil {
		t.Fatal(err)
	}
	p, err := snapshotExecution(orderByNo(t, s, o.OrderNo), item, task.FulfillmentTaskRow)
	if err != nil {
		t.Fatalf("real snapshot rejected: %v", err)
	}
	if p.taskTypeFrozen() != taskTypeCredit || p.RefID != o.OrderNo+":1" || p.RefType != "mall" {
		t.Fatalf("snapshot identity = %+v", p)
	}

	// face 0 + bonus > 0 is a legal seckill snapshot (Lua ceiling permits it).
	faceZero := item
	faceZero.FaceValueCent, faceZero.BonusCent = 0, 500
	pz, err := snapshotExecution(orderByNo(t, s, o.OrderNo), faceZero, task.FulfillmentTaskRow)
	if err != nil || pz.FaceValueCent != 0 || pz.BonusCent != 500 {
		t.Fatalf("face0+bonus>0 rejected: %+v %v", pz, err)
	}

	// face+bonus above the cash ceiling is not a legal credit snapshot.
	huge := item
	huge.FaceValueCent, huge.BonusCent = seckillMaxCent, seckillMaxCent
	if _, err := snapshotExecution(orderByNo(t, s, o.OrderNo), huge, task.FulfillmentTaskRow); err == nil {
		t.Fatal("credit total above cash ceiling accepted")
	}
	// face 0 + bonus 0 is not a payable credit snapshot.
	zero := item
	zero.FaceValueCent, zero.BonusCent = 0, 0
	if _, err := snapshotExecution(orderByNo(t, s, o.OrderNo), zero, task.FulfillmentTaskRow); err == nil {
		t.Fatal("zero-value credit snapshot accepted")
	}
}

func TestTask4aPayloadRequiresZeroValuedFieldsAndIsImmutable(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	s.billing = &stubBilling{}
	_, task := paidCreditOrder(t, s, ctx, "t4a-payload")
	want := taskByID(t, s, task.ID)
	if len(want.ExecutionPayload) == 0 {
		t.Fatal("paid transaction did not persist execution evidence")
	}
	// Omitting a zero-valued field (ref_plan_id) must not be treated as the same
	// evidence: null/missing must never turn into an accidental snapshot.
	var loose map[string]any
	if err := json.Unmarshal(want.ExecutionPayload, &loose); err != nil {
		t.Fatal(err)
	}
	delete(loose, "ref_plan_id")
	missing, _ := json.Marshal(loose)
	if err := validateExecution(missing, mustPayload(t, want.ExecutionPayload)); err == nil {
		t.Fatal("payload with a missing zero-valued field accepted")
	}
	if err := validateExecution(append(append([]byte(nil), want.ExecutionPayload...), []byte(`{}`)...), mustPayload(t, want.ExecutionPayload)); err == nil {
		t.Fatal("trailing bytes accepted")
	}
	// Non-empty evidence must never be overwritten by a re-execution capture.
	before := string(want.ExecutionPayload)
	if err := s.ProcessTaskByID(ctx, task.ID, 0); err != nil {
		t.Fatalf("first execution: %v", err)
	}
	if got := string(taskByID(t, s, task.ID).ExecutionPayload); got != before {
		t.Fatalf("immutable payload rewritten: %s", got)
	}
}

// ---------------------------------------------------------------------------
// ProcessTaskByID semantics

func TestTask4aBadSnapshotMarksFailedAndReportsPoison(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	s.billing = &stubBilling{}
	_, task := paidCreditOrder(t, s, ctx, "t4a-badsnap")

	var p executionPayload
	if err := json.Unmarshal(taskByID(t, s, task.ID).ExecutionPayload, &p); err != nil {
		t.Fatal(err)
	}
	p.TenantID++
	raw, _ := json.Marshal(p)
	if err := s.db.Model(&executionTaskRow{}).Where("id = ?", task.ID).Update("execution_payload", raw).Error; err != nil {
		t.Fatal(err)
	}

	err := s.ProcessTaskByID(ctx, task.ID, 0)
	if !errors.Is(err, ErrTaskPoison) {
		t.Fatalf("bad snapshot err = %v, want ErrTaskPoison (not silent success)", err)
	}
	if calls := s.billing.(*stubBilling).creditCalls(); len(calls) != 0 {
		t.Fatalf("poison snapshot reached billing: %v", calls)
	}
	row := taskByID(t, s, task.ID)
	if row.Status != taskStatusFailed || row.LastError == "" || row.EffectState != 0 {
		t.Fatalf("poison snapshot not durably failed unattempted: %+v", row)
	}
}

func TestTask4aItemMissingIsDurableFailureNotBilling(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	s.billing = &stubBilling{}
	o, task := paidCreditOrder(t, s, ctx, "t4a-itemmissing")
	if err := s.db.Exec("DELETE FROM mall_order_items WHERE order_id = ?", o.ID).Error; err != nil {
		t.Fatal(err)
	}
	err := s.ProcessTaskByID(ctx, task.ID, 0)
	if err == nil {
		t.Fatal("missing item silently succeeded")
	}
	if calls := s.billing.(*stubBilling).creditCalls(); len(calls) != 0 {
		t.Fatalf("missing item reached billing: %v", calls)
	}
	row := taskByID(t, s, task.ID)
	if row.Status != taskStatusFailed || row.LastError == "" {
		t.Fatalf("missing item not durably failed: %+v", row)
	}
}

func TestTask4aNilRPCReplyIsUnknownEffect(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	s.billing = &stubBilling{nextCreditReplies: []*billingv1.CreditReply{nil}}
	_, task := paidCreditOrder(t, s, ctx, "t4a-nilreply")

	err := s.ProcessTaskByID(ctx, task.ID, 0)
	if err == nil {
		t.Fatal("nil reply treated as success")
	}
	row := taskByID(t, s, task.ID)
	if row.Status != taskStatusPending || row.EffectState != 1 || row.DependencyAttempts != 1 || row.RetryCount != 0 {
		t.Fatalf("nil reply row = %+v (unknown effect must stay attempted/pending, not done/poison)", row)
	}
	if calls := s.billing.(*stubBilling).creditCalls(); len(calls) != 1 {
		t.Fatalf("nil reply calls = %d", len(calls))
	}
}

func TestTask4aDefiniteRPCFailureConsumesPoisonBudget(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	s.billing = &stubBilling{creditErr: status.Error(codes.FailedPrecondition, "definite rejection")}
	_, task := paidCreditOrder(t, s, ctx, "t4a-definite")
	// Each attempt targets the row's current generation (a stale generation is
	// an idempotent old-message skip, not a retry) and clears backoff so it is
	// immediately claimable.
	attempt := func() error {
		cur := taskByID(t, s, task.ID)
		if err := s.db.Model(&executionTaskRow{}).Where("id = ?", task.ID).Update("next_run_at", time.Now().Add(-time.Second)).Error; err != nil {
			t.Fatal(err)
		}
		return s.ProcessTaskByID(ctx, task.ID, cur.Generation)
	}
	for i := 0; i < 4; i++ {
		if err := attempt(); err == nil {
			t.Fatalf("attempt %d unexpectedly succeeded", i)
		}
	}
	row := taskByID(t, s, task.ID)
	if row.RetryCount != 4 || row.Status != taskStatusPending {
		t.Fatalf("after four definite failures row = %+v", row)
	}
	if err := attempt(); err == nil {
		t.Fatal("fifth definite failure unexpectedly succeeded")
	}
	row = taskByID(t, s, task.ID)
	if row.Status != taskStatusFailed || row.RetryCount != fulfillmentMaxRetry {
		t.Fatalf("fifth definite failure row = %+v (want failed, retry_count=%d)", row, fulfillmentMaxRetry)
	}
}

func TestTask4aDefiniteFailureDoesNotPoisonConcurrentWinner(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	s.billing = &stubBilling{}
	_, task := paidCreditOrder(t, s, ctx, "t4a-loser")
	// A stale executor holding an old generation must not overwrite a winner's
	// done row (owner/generation/lease/state all fenced).
	done := taskByID(t, s, task.ID)
	if err := s.db.Model(&executionTaskRow{}).Where("id = ?", task.ID).Updates(map[string]any{
		"status": taskStatusDone, "generation": 7, "effect_state": 2, "lease_owner": "", "lease_until": 0,
	}).Error; err != nil {
		t.Fatal(err)
	}
	done.Status, done.Generation = taskStatusDone, 7
	if err := s.finishExecution(ctx, executionTaskRow{FulfillmentTaskRow: done.FulfillmentTaskRow, Generation: 6, LeaseOwner: "stale-owner", LeaseUntil: time.Now().Add(time.Minute).UnixMilli()}, errors.New("late definite")); !errors.Is(err, ErrTaskLeaseLost) {
		t.Fatalf("stale finish err = %v", err)
	}
	if row := taskByID(t, s, task.ID); row.Status != taskStatusDone || row.Generation != 7 {
		t.Fatalf("late loser poisoned winner: %+v", row)
	}
}

// ---------------------------------------------------------------------------
// legacy unknown / refund guards

func TestTask4aLegacyUnknownBlocksRefundAndRequeue(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	s.billing = &stubBilling{}
	o, task := paidCreditOrder(t, s, ctx, "t4a-legacy")
	// Rewrite the task into a pre-MQ legacy shape: generation 0, empty evidence.
	if err := s.db.Model(&executionTaskRow{}).Where("id = ?", task.ID).Updates(map[string]any{
		"generation": 0, "execution_payload": []byte{}, "effect_state": 0,
	}).Error; err != nil {
		t.Fatal(err)
	}
	assertMallCode(t, s.RefundPaid(ctx, testTenantA, o.OrderNo), mallerr.CodeFulfillmentInProgress)
	if err := s.RequeueTask(ctx, task.ID, 0, "ops", "manual"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("legacy unknown requeue err = %v", err)
	}
}

func TestTask4aLegacyPendingAutoRecoverReplaysOriginalRef(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	s.billing = &stubBilling{}
	o, task := paidCreditOrder(t, s, ctx, "t4a-legacy-recover")
	if err := s.db.Model(&executionTaskRow{}).Where("id = ?", task.ID).Updates(map[string]any{
		"generation": 0, "execution_payload": []byte{}, "effect_state": 0,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessTaskByID(ctx, task.ID, 0); err != nil {
		t.Fatalf("legacy recovery: %v", err)
	}
	calls := s.billing.(*stubBilling).creditCalls()
	if len(calls) != 1 || calls[0].GetRefType() != "mall" || calls[0].GetRefId() != o.OrderNo+":1" || calls[0].GetAmountCent() != 1000 {
		t.Fatalf("legacy recovery calls = %v (must replay the original stable ref, no zeroing)", calls)
	}
	row := taskByID(t, s, task.ID)
	if row.Status != taskStatusDone || row.EffectState != 2 || row.Generation != 1 {
		t.Fatalf("legacy recovery row = %+v", row)
	}
	if len(row.ExecutionPayload) == 0 {
		t.Fatal("legacy recovery did not capture durable evidence")
	}
}

func TestTask4aFailedLegacyFundsStaysOperatorBlocked(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	o, task := paidCreditOrder(t, s, ctx, "t4a-failed-legacy")
	if err := s.db.Model(&executionTaskRow{}).Where("id = ?", task.ID).Updates(map[string]any{
		"generation": 0, "execution_payload": []byte{}, "effect_state": 0, "status": taskStatusFailed,
	}).Error; err != nil {
		t.Fatal(err)
	}
	// A failed legacy funds task must not be repaired by hand, and refund must
	// still be blocked (backfilled evidence cannot prove it never executed).
	if err := s.RequeueTask(ctx, task.ID, 0, "ops", "repair"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("failed legacy funds requeue err = %v", err)
	}
	assertMallCode(t, s.RefundPaid(ctx, testTenantA, o.OrderNo), mallerr.CodeFulfillmentInProgress)
}

// ---------------------------------------------------------------------------
// safe requeue: fulfillment

func TestTask4aRequeueFulfillmentOnlySelectedGeneration(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	s.billing = &stubBilling{}
	o, err := s.CreateCartOrder(ctx, testTenantA, "t4a-requeue", []Line{{GoodsID: 113, Qty: 1}, {GoodsID: 115, Qty: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkPaidTx(ctx, Callback{OrderNo: o.OrderNo, Provider: "mock", TradeNo: "t-t4a-requeue", Paid: true, AmountCent: o.AmountCent}); err != nil {
		t.Fatal(err)
	}
	var rows []executionTaskRow
	if err := s.db.Where("order_no = ?", o.OrderNo).Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("tasks=%d want 2", len(rows))
	}
	target, other := rows[0], rows[1]
	if err := s.db.Model(&executionTaskRow{}).Where("id = ?", target.ID).Updates(map[string]any{
		"status": taskStatusFailed, "last_error": "injected poison",
	}).Error; err != nil {
		t.Fatal(err)
	}
	var before []messageOutboxRow
	if err := s.db.Where("aggregate_id = ?", o.OrderNo).Order("event_id").Find(&before).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueTask(ctx, target.ID, target.Generation, "ops", "manual retry"); err != nil {
		t.Fatalf("requeue: %v", err)
	}
	var after []messageOutboxRow
	if err := s.db.Where("aggregate_id = ?", o.OrderNo).Order("event_id").Find(&after).Error; err != nil {
		t.Fatal(err)
	}
	// Exactly one new message for the selected task's next generation only.
	if len(after) != len(before)+1 {
		t.Fatalf("outbox rows before=%d after=%d want +1", len(before), len(after))
	}
	wantID := "order.fulfillment:" + uitoa(target.ID) + ":" + uitoa(target.Generation+1)
	var added int
	for _, r := range after {
		if r.EventID == wantID {
			added++
		}
		if r.EventID == "order.fulfillment:"+uitoa(other.ID)+":"+uitoa(other.Generation+1) {
			t.Fatalf("requeue re-enqueued unrelated task %d", other.ID)
		}
	}
	if added != 1 {
		t.Fatalf("selected task message %q missing", wantID)
	}
	row := taskByID(t, s, target.ID)
	if row.Status != taskStatusPending || row.Generation != target.Generation+1 || row.RetryCount != 0 || row.LastError != "" {
		t.Fatalf("requeued row = %+v", row)
	}
	var audit taskAuditRow
	if err := s.db.Where("source = ? AND message_id = ?", "fulfillment", uitoa(target.ID)).Order("id DESC").First(&audit).Error; err != nil {
		t.Fatal(err)
	}
	if audit.FromGeneration != target.Generation || audit.ToGeneration != target.Generation+1 || audit.Operator != "ops" || audit.Reason != "manual retry" || audit.Error != "injected poison" {
		t.Fatalf("audit = %+v", audit)
	}
	if o2 := taskByID(t, s, other.ID); o2.Status != taskStatusPending || o2.Generation != other.Generation {
		t.Fatalf("unrelated task mutated: %+v", o2)
	}
}

func TestTask4aRequeueFulfillmentRejectsUnsafe(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	_, task := paidCreditOrder(t, s, ctx, "t4a-requeue-unsafe")

	// effect_state 1 (attempted/unknown) must never be manually requeued.
	if err := s.db.Model(&executionTaskRow{}).Where("id = ?", task.ID).Updates(map[string]any{
		"status": taskStatusFailed, "effect_state": 1,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueTask(ctx, task.ID, task.Generation, "ops", "manual"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("effect1 requeue err = %v", err)
	}
	// Stale expected generation.
	if err := s.db.Model(&executionTaskRow{}).Where("id = ?", task.ID).Update("effect_state", 0).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueTask(ctx, task.ID, task.Generation+9, "ops", "manual"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("stale generation err = %v", err)
	}
	// Unbounded operator/reason.
	if err := s.RequeueTask(ctx, task.ID, task.Generation, "", "manual"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("empty operator err = %v", err)
	}
	// Terminal (done) tasks are not resurrected.
	if err := s.db.Model(&executionTaskRow{}).Where("id = ?", task.ID).Update("status", taskStatusDone).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueTask(ctx, task.ID, task.Generation, "ops", "manual"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("done requeue err = %v", err)
	}
}

// ---------------------------------------------------------------------------
// safe requeue: deadline

func deadlineByID(t *testing.T, s *Store, id uint64) deadlineRow {
	t.Helper()
	var row deadlineRow
	if err := s.db.Where("id = ?", id).First(&row).Error; err != nil {
		t.Fatalf("load deadline %d: %v", id, err)
	}
	return row
}

func TestTask4aRequeueDeadlineSafeAndUnsafe(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	o, err := s.CreateCartOrder(ctx, testTenantA, "t4a-deadline-requeue", []Line{{GoodsID: 113, Qty: 1}})
	if err != nil {
		t.Fatal(err)
	}
	var d deadlineRow
	if err := s.db.Where("order_no = ? AND task_type = ?", o.OrderNo, ordinaryPaymentTimeout).First(&d).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&deadlineRow{}).Where("id = ?", d.ID).Updates(map[string]any{
		"status": deadlineFailed, "last_error": "injected deadline poison",
	}).Error; err != nil {
		t.Fatal(err)
	}
	before := deadlineByID(t, s, d.ID)
	if err := s.RequeueDeadlineTask(ctx, d.ID, before.Generation, "ops", "retry close"); err != nil {
		t.Fatalf("deadline requeue: %v", err)
	}
	row := deadlineByID(t, s, d.ID)
	if row.Status != deadlinePending || row.Generation != before.Generation+1 || row.DueAt != before.DueAt || row.Version != before.Version {
		t.Fatalf("deadline requeue row = %+v (due/version must be preserved)", row)
	}
	var audit taskAuditRow
	if err := s.db.Where("source = ? AND message_id = ?", "deadline", uitoa(d.ID)).Order("id DESC").First(&audit).Error; err != nil {
		t.Fatal(err)
	}
	if audit.FromGeneration != before.Generation || audit.ToGeneration != before.Generation+1 {
		t.Fatalf("deadline audit = %+v", audit)
	}
	// A business-terminal order cannot be resurrected by a deadline requeue.
	if err := s.db.Model(&deadlineRow{}).Where("id = ?", d.ID).Update("status", deadlineFailed).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&orderRow{}).Where("order_no = ?", o.OrderNo).Update("status", orderStatusClosed).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueDeadlineTask(ctx, d.ID, row.Generation, "ops", "retry close"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("terminal-order deadline requeue err = %v", err)
	}
}

// ---------------------------------------------------------------------------
// safe requeue: failed_message / message_outbox

func isolatedRaw(t *testing.T, s *Store, source, messageID string, body []byte) uint64 {
	t.Helper()
	if err := s.IsolateOrderMessage(context.Background(), source, messageID, body, "test poison"); err != nil {
		t.Fatalf("isolate %s/%s: %v", source, messageID, err)
	}
	var row failedMessageRow
	if err := s.db.Where("source = ? AND message_id = ?", source, messageID).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row.ID
}

func readFailedMessage(t *testing.T, s *Store, id uint64) failedMessageRow {
	t.Helper()
	var row failedMessageRow
	if err := s.db.Where("id = ?", id).First(&row).Error; err != nil {
		t.Fatalf("load failed message %d: %v", id, err)
	}
	return row
}

func TestTask4aRequeueFailedMessageSafeAndUnsafe(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	s.billing = &stubBilling{}
	o, task := paidCreditOrder(t, s, ctx, "t4a-inbox")
	// Legit work envelope for the existing task generation, exact original bytes.
	// occurred_at must equal the paid instant the original message used.
	paidAt := orderByNo(t, s, o.OrderNo).PaidAt
	if paidAt == nil {
		t.Fatal("paid instant missing")
	}
	payload, _ := json.Marshal(struct {
		TaskID     uint64 `json:"task_id"`
		Generation uint64 `json:"generation"`
	}{task.ID, task.Generation})
	env := mallmq.Envelope{EventID: "order.fulfillment:" + uitoa(task.ID) + ":" + uitoa(task.Generation), EventType: "order.fulfillment", SchemaVersion: 1, AggregateID: o.OrderNo, AggregateVersion: 1, OccurredAtMs: paidAt.UnixMilli(), Payload: payload}
	body, _ := json.Marshal(env)
	id := isolatedRaw(t, s, "mall_order_work_v1", env.EventID, body)

	// Invalid raw (not a known envelope) stays operator-blocked and untouched.
	badID := isolatedRaw(t, s, "mall_order_work_v1", "garbage-id", []byte(`{not json`))
	if err := s.RequeueFailedMessage(ctx, badID, 0, "ops", "retry"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("invalid raw requeue err = %v", err)
	}
	if got := readFailedMessage(t, s, badID); got.Status != messagePending || string(got.Body) != `{not json` {
		t.Fatalf("invalid raw mutated: %+v", got)
	}

	// Valid known envelope referencing an existing task re-emits the exact
	// business event id without editing the raw or reusing broker ids.
	if err := s.RequeueFailedMessage(ctx, id, 0, "ops", "retry"); err != nil {
		t.Fatalf("valid failed-message requeue: %v", err)
	}
	var out messageOutboxRow
	if err := s.db.Where("event_id = ?", env.EventID).First(&out).Error; err != nil {
		t.Fatalf("requeue did not re-enqueue business event: %v", err)
	}
	if string(out.PayloadRaw) != string(payload) || out.Topic != "mall_order_work_v1" || out.OccurredAtMs != env.OccurredAtMs {
		t.Fatalf("requeue changed raw/topic/occurredAt: %+v", out)
	}
	got := readFailedMessage(t, s, id)
	if got.Status != messageDelivered || string(got.Body) != string(body) || got.Generation != 1 {
		t.Fatalf("failed message after requeue = %+v", got)
	}
}

func TestTask4aRequeueMessageOutboxSafeAndUnsafe(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	o, task := paidCreditOrder(t, s, ctx, "t4a-outbox-requeue")
	var msg messageOutboxRow
	if err := s.db.Where("aggregate_id = ? AND event_type = ?", o.OrderNo, "order.fulfillment").First(&msg).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&messageOutboxRow{}).Where("id = ?", msg.ID).Updates(map[string]any{
		"status": messageFailed, "last_error": "injected outbox poison",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueMessageOutbox(ctx, msg.ID, msg.Generation, "ops", "retry publish"); err != nil {
		t.Fatalf("outbox requeue: %v", err)
	}
	row := readMessage(t, s, msg.EventID)
	if row.Status != messagePending || row.Generation != msg.Generation+1 || string(row.PayloadRaw) != string(msg.PayloadRaw) {
		t.Fatalf("outbox requeue row = %+v", row)
	}
	// A terminal business task blocks outbox requeue (no resurrection).
	if err := s.db.Model(&executionTaskRow{}).Where("id = ?", task.ID).Update("status", taskStatusDone).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&messageOutboxRow{}).Where("id = ?", msg.ID).Update("status", messageFailed).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueMessageOutbox(ctx, msg.ID, row.Generation, "ops", "retry publish"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("terminal-task outbox requeue err = %v", err)
	}
	// An unknown anchor (no matching task) is operator-blocked, raw untouched.
	orphan := messageOutboxRow{
		TaskReceipt: TaskReceipt{Status: messageFailed, NextRunAt: time.Now().UnixMilli(), CreatedAt: time.Now().UnixMilli(), UpdatedAt: time.Now().UnixMilli()},
		EventID:     "order.fulfillment:999999:1", Topic: "mall_order_work_v1", EventType: "order.fulfillment", SchemaVersion: 1,
		AggregateID: "M20260101000000000000", AggregateVersion: 1, OccurredAtMs: time.Now().UnixMilli(),
		Payload: `{"task_id":999999,"generation":1}`, PayloadRaw: []byte(`{"task_id":999999,"generation":1}`),
	}
	if err := s.db.Create(&orphan).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueMessageOutbox(ctx, orphan.ID, 0, "ops", "retry"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("unknown-anchor outbox requeue err = %v", err)
	}
	if got := readMessage(t, s, orphan.EventID); got.Status != messageFailed || string(got.PayloadRaw) != string(orphan.PayloadRaw) {
		t.Fatalf("unknown-anchor outbox mutated: %+v", got)
	}
}

// ---------------------------------------------------------------------------
// list: durable original payload per kind

func TestTask4aFailedListReturnsDurableEvidence(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	_, task := paidCreditOrder(t, s, ctx, "t4a-list")
	if err := s.db.Model(&executionTaskRow{}).Where("id = ?", task.ID).Update("status", taskStatusFailed).Error; err != nil {
		t.Fatal(err)
	}
	items, err := s.listFailedTasksKind(ctx, "fulfillment", 0, 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("list = %+v %v", items, err)
	}
	if len(items[0].OriginalPayload) == 0 || items[0].TaskKind != "fulfillment" || items[0].TaskID != task.ID {
		t.Fatalf("list item lacks durable evidence: %+v", items[0])
	}
	if _, err := s.listFailedTasksKind(ctx, "bogus", 0, 10); err == nil {
		t.Fatal("unknown kind accepted")
	}
}

// ---------------------------------------------------------------------------
// RunDueOrderTasks fairness

func TestTask4aRunDueFairBoundedCursor(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	s.billing = &stubBilling{creditErr: status.Error(codes.InvalidArgument, "permanent poison")}
	var tasks []executionTaskRow
	for i := 0; i < 3; i++ {
		_, task := paidCreditOrder(t, s, ctx, "t4a-fair-"+uitoa(uint64(i)))
		tasks = append(tasks, task)
	}
	// A permanent failure is reported but must not abort the bounded scan.
	_ = s.RunDueOrderTasks(ctx, time.Now().Add(time.Minute), 3)
	// The permanent first failure must not starve later IDs in the same batch.
	poisoned, healthy := taskByID(t, s, tasks[0].ID), taskByID(t, s, tasks[2].ID)
	if poisoned.Status != taskStatusPending || poisoned.RetryCount != 1 || poisoned.LastError == "" {
		t.Fatalf("poison task not durably recorded: %+v", poisoned)
	}
	if healthy.Status != taskStatusPending || healthy.RetryCount != 1 {
		t.Fatalf("later task starved/never attempted: %+v", healthy)
	}
}

// ---------------------------------------------------------------------------
// deadline recovery and time

func TestTask4aRunDueMissingDeadlineContinuesAfterFailure(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	var orderNos []string
	for i := 0; i < 2; i++ {
		o, err := s.CreateCartOrder(ctx, testTenantA, "t4a-missing-"+uitoa(uint64(i)), []Line{{GoodsID: 113, Qty: 1}})
		if err != nil {
			t.Fatal(err)
		}
		orderNos = append(orderNos, o.OrderNo)
	}
	if err := s.db.Exec("DELETE FROM mall_deadline_tasks WHERE order_no = ?", orderNos[0]).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RunDueOrderTasks(ctx, time.Now(), 10); err != nil {
		t.Fatalf("RunDueOrderTasks: %v", err)
	}
	for _, no := range orderNos {
		var d deadlineRow
		if err := s.db.Where("order_no = ? AND task_type = ?", no, ordinaryPaymentTimeout).First(&d).Error; err != nil {
			t.Fatalf("missing deadline not recreated for %s: %v", no, err)
		}
		o := orderByNo(t, s, no)
		if d.DueAt != o.CreatedAt.Add(orderTimeout).UnixMilli() {
			t.Fatalf("recreated deadline not original CreatedAt+30m: %+v order=%+v", d, o)
		}
	}
}

func TestTask4aDeadlineReadBackSameEpochAcrossNonUTCLoc(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	// scripts/run-order-tests.sh forces loc=Local under a non-UTC TZ; prove it.
	_, offset := time.Now().Zone()
	if offset == 0 {
		t.Fatal("run under a non-UTC TZ to prove loc=Local contract")
	}
	s.rocketMQTasks = true
	o, err := s.CreateCartOrder(ctx, testTenantA, "t4a-loc", []Line{{GoodsID: 113, Qty: 1}})
	if err != nil {
		t.Fatal(err)
	}
	created := orderByNo(t, s, o.OrderNo).CreatedAt
	var d deadlineRow
	if err := s.db.Where("order_no = ? AND task_type = ?", o.OrderNo, ordinaryPaymentTimeout).First(&d).Error; err != nil {
		t.Fatal(err)
	}
	if d.DueAt != created.UnixMilli()+orderTimeout.Milliseconds() {
		t.Fatalf("due=%d created=%d epoch mismatch", d.DueAt, created.UnixMilli())
	}
	// Reopen the store and re-read: same epoch, not an 8h-shifted wall time.
	reopened := openOrderTestStore(t)
	if got := orderByNo(t, reopened, o.OrderNo).CreatedAt.UnixMilli(); got != created.UnixMilli() {
		t.Fatalf("reopen shifted CreatedAt epoch: got=%d want=%d", got, created.UnixMilli())
	}
	var d2 deadlineRow
	if err := reopened.db.Where("id = ?", d.ID).First(&d2).Error; err != nil {
		t.Fatal(err)
	}
	if d2.DueAt != d.DueAt {
		t.Fatalf("reopen shifted due epoch: got=%d want=%d", d2.DueAt, d.DueAt)
	}
}

// ---------------------------------------------------------------------------
// safe requeue: subscription (positive path per kind)

func TestTask4aRequeueSubscriptionReplaysStableRef(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	s.billing = &stubBilling{}
	o, err := s.CreateCartOrder(ctx, testTenantA, "t4a-sub", []Line{{GoodsID: 301, Qty: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkPaidTx(ctx, Callback{OrderNo: o.OrderNo, Provider: "mock", TradeNo: "t-t4a-sub", Paid: true, AmountCent: o.AmountCent}); err != nil {
		t.Fatal(err)
	}
	var task executionTaskRow
	if err := s.db.Where("order_no = ?", o.OrderNo).First(&task).Error; err != nil {
		t.Fatal(err)
	}
	if task.TaskType != taskTypeSubscribe {
		t.Fatalf("task type = %d want subscribe", task.TaskType)
	}
	if err := s.db.Model(&executionTaskRow{}).Where("id = ?", task.ID).Updates(map[string]any{
		"status": taskStatusFailed, "last_error": "injected subscribe poison",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueTask(ctx, task.ID, task.Generation, "ops", "retry subscribe"); err != nil {
		t.Fatalf("subscription requeue: %v", err)
	}
	row := taskByID(t, s, task.ID)
	if row.Status != taskStatusPending || row.Generation != task.Generation+1 {
		t.Fatalf("subscription requeue row = %+v", row)
	}
	if err := s.ProcessTaskByID(ctx, task.ID, row.Generation); err != nil {
		t.Fatalf("execute requeued subscription: %v", err)
	}
	calls := s.billing.(*stubBilling).activateCalls()
	if len(calls) != 1 || calls[0].GetRef() != o.OrderNo+":1" || calls[0].GetPlanId() == 0 {
		t.Fatalf("subscription replay = %v (must use stable mall-sub ref and plan snapshot)", calls)
	}
}

// ---------------------------------------------------------------------------
// legacy mode keeps the original wall clock

func TestTask4aLegacyModeTimestampUnchanged(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	o, err := s.CreateCartOrder(ctx, testTenantA, "t4a-legacy-clock", []Line{{GoodsID: 113, Qty: 1}})
	if err != nil {
		t.Fatal(err)
	}
	row := orderByNo(t, s, o.OrderNo)
	if d := time.Since(row.CreatedAt); d < 0 || d > time.Minute {
		t.Fatalf("legacy CreatedAt drifted: %v", d)
	}
	var raw string
	if err := s.db.Raw("SELECT DATE_FORMAT(created_at, '%Y-%m-%d %H:%i:%s') FROM mall_orders WHERE order_no = ?", o.OrderNo).Scan(&raw).Error; err != nil {
		t.Fatal(err)
	}
	if raw != row.CreatedAt.Format("2006-01-02 15:04:05") {
		t.Fatalf("legacy wall-clock string mismatch: raw=%s go=%s", raw, row.CreatedAt.Format("2006-01-02 15:04:05"))
	}
}

// ---------------------------------------------------------------------------
// poison-before-ACK isolation path (relay)

func TestTask4aRelayIsolatesInvalidRawBeforeAck(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	enqueueMessage(t, s, messageEvent("t4a-poison-relay"), "mall_order_work_v1", time.Time{})
	if err := s.db.Model(&messageOutboxRow{}).Where("event_id = ?", "t4a-poison-relay").Update("payload_raw", []byte("{broken")).Error; err != nil {
		t.Fatal(err)
	}
	calls := 0
	p := &fakePublisher{send: func(context.Context, string, mallmq.Envelope, time.Time) error { calls++; return nil }}
	err := s.RelayMessages(ctx, p, time.Now(), 10)
	if err == nil {
		t.Fatal("poisoned raw relayed as success")
	}
	if calls != 0 {
		t.Fatalf("poison published to broker: %d", calls)
	}
	var inbox failedMessageRow
	if err := s.db.Where("source = ? AND message_id = ?", "mall_order_work_v1", "t4a-poison-relay").First(&inbox).Error; err != nil {
		t.Fatalf("poison not durably isolated: %v", err)
	}
	if string(inbox.Body) != "{broken" {
		t.Fatalf("isolated body edited: %q", inbox.Body)
	}
	row := readMessage(t, s, "t4a-poison-relay")
	if row.Status != messageFailed {
		t.Fatalf("poisoned outbox row = %+v (want failed, not falsely delivered)", row)
	}
}

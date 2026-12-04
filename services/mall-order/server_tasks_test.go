package main

import (
	"context"
	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"testing"
	"time"
)

func TestTask4bRPCAnchorAndOutcomes(t *testing.T) {
	s := ownedTaskStore(t)
	s.rocketMQTasks = true
	o, row := paidCreditOrder(t, s, context.Background(), "task4b-anchor")
	server := newOrderServer(s, "task4b-test-token")
	ctx := task4bContext()
	// Empty/invalid aggregate is a malformed request, not a durable anchor mismatch.
	if _, err := server.ProcessOrderTask(ctx, &mallv1.ProcessOrderTaskReq{TaskKind: "fulfillment", TaskId: row.ID, Generation: row.Generation, AggregateId: ""}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty aggregate error=%v want InvalidArgument", err)
	}
	// A syntactically valid but wrong durable anchor is a dedicated authenticated
	// envelope mismatch: never InvalidArgument and never TASK_POISON.
	_, err := server.ProcessOrderTask(ctx, &mallv1.ProcessOrderTaskReq{TaskKind: "fulfillment", TaskId: row.ID, Generation: row.Generation, AggregateId: "wrong-order"})
	if status.Code(err) != codes.FailedPrecondition || !task4bReason(err, "TASK_ENVELOPE_MISMATCH") {
		t.Fatalf("wrong anchor error=%v want FailedPrecondition TASK_ENVELOPE_MISMATCH", err)
	}
	if task4bReason(err, "TASK_POISON") {
		t.Fatal("mismatch must not be reported as TASK_POISON")
	}
	if got := taskByID(t, s, row.ID); got.Generation != row.Generation || got.EffectState != 0 || got.Status != taskStatusPending || got.LeaseOwner != "" || got.LeaseUntil != 0 {
		t.Fatal("wrong anchor mutated the healthy task")
	}
	_, err = server.ProcessOrderTask(ctx, &mallv1.ProcessOrderTaskReq{TaskKind: "fulfillment", TaskId: ^uint64(0), AggregateId: o.OrderNo})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("missing=%v", err)
	}
	if e := s.db.Model(&executionTaskRow{}).Where("id=?", row.ID).Updates(map[string]any{"status": taskStatusFailed, "last_error": "owned definite failed"}).Error; e != nil {
		t.Fatal(e)
	}
	_, err = server.ProcessOrderTask(ctx, &mallv1.ProcessOrderTaskReq{TaskKind: "fulfillment", TaskId: row.ID, Generation: row.Generation, AggregateId: o.OrderNo})
	if !task4bReason(err, "TASK_POISON") {
		t.Fatalf("failed row poison=%v", err)
	}
}
func task4bReason(err error, want string) bool {
	for _, detail := range status.Convert(err).Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok && info.Domain == "mall.order.tasks" && info.Reason == want {
			return true
		}
	}
	return false
}

func TestTask4bRPCDeadlineRetryAndTerminalMapping(t *testing.T) {
	s := ownedTaskStore(t)
	s.rocketMQTasks = true
	server := newOrderServer(s, "task4b-test-token")
	ctx := task4bContext()
	o, e := s.CreateCartOrder(context.Background(), testTenantA, "task4b-deadline-rpc", []Line{{GoodsID: 101, Qty: 1}})
	if e != nil {
		t.Fatal(e)
	}
	var row deadlineRow
	if e := s.db.Where("order_no=?", o.OrderNo).First(&row).Error; e != nil {
		t.Fatal(e)
	}
	req := &mallv1.ProcessOrderTaskReq{TaskKind: "deadline", TaskId: row.ID, Generation: row.Generation, AggregateId: o.OrderNo}
	_, e = server.ProcessOrderTask(ctx, req)
	if status.Code(e) != codes.Aborted || !task4bReason(e, "TASK_RETRY") {
		t.Fatalf("future deadline err=%v", e)
	}
	req.AggregateId = "wrong"
	_, e = server.ProcessOrderTask(ctx, req)
	if status.Code(e) != codes.FailedPrecondition || !task4bReason(e, "TASK_ENVELOPE_MISMATCH") {
		t.Fatalf("wrong deadline anchor=%v want FailedPrecondition TASK_ENVELOPE_MISMATCH", e)
	}
	if got := taskByIDDeadline(t, s, row.ID); got.Generation != row.Generation || got.Status != deadlinePending {
		t.Fatal("wrong deadline anchor mutated the healthy row")
	}
	req.AggregateId = o.OrderNo
	if e := s.db.Model(&deadlineRow{}).Where("id=?", row.ID).Update("status", deadlineDone).Error; e != nil {
		t.Fatal(e)
	}
	reply, e := server.ProcessOrderTask(ctx, req)
	if e != nil || reply == nil {
		t.Fatalf("terminal deadline reply=%v err=%v", reply, e)
	}
	_, e = server.RequeueOrderTask(ctx, &mallv1.RequeueOrderTaskReq{TaskKind: "deadline", TaskId: row.ID, ExpectedGeneration: row.Generation, Operator: "owned-test", Reason: "terminal must stay terminal"})
	if !task4bReason(e, "TASK_UNSAFE") {
		t.Fatalf("terminal requeue=%v", e)
	}
}
func TestTask4bRPCIsolationCommitAndFailure(t *testing.T) {
	s := ownedTaskStore(t)
	s.rocketMQTasks = true
	server := newOrderServer(s, "task4b-test-token")
	ctx := task4bContext()
	req := &mallv1.IsolateOrderMessageReq{Source: "mall_order_work_v1", MessageId: "task4b-isolate", Body: []byte("not-json raw bytes"), Error: "owned bad envelope"}
	reply, e := server.IsolateOrderMessage(ctx, req)
	if e != nil || reply == nil {
		t.Fatal(e)
	}
	var row failedMessageRow
	if e := s.db.Where("source=? AND message_id=?", req.Source, req.MessageId).First(&row).Error; e != nil {
		t.Fatal(e)
	}
	if string(row.Body) != string(req.Body) {
		t.Fatal("isolation raw mutated")
	}
	if e := s.db.Exec("CREATE TRIGGER task4b_reject_isolate BEFORE INSERT ON mall_failed_messages FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='owned SQL isolate failure'").Error; e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.db.Exec("DROP TRIGGER task4b_reject_isolate") })
	req.MessageId = "task4b-isolate-fail"
	reply, e = server.IsolateOrderMessage(ctx, req)
	if e == nil || reply != nil || status.Code(e) != codes.Unavailable {
		t.Fatalf("uncommitted isolation reply=%v e=%v", reply, e)
	}
	var n int64
	s.db.Model(&failedMessageRow{}).Where("message_id=?", req.MessageId).Count(&n)
	if n != 0 {
		t.Fatal("isolation failure was durable")
	}
}
func TestTask4bRPCDurableFifthFailureNotUpstreamStatus(t *testing.T) {
	s := ownedTaskStore(t)
	s.rocketMQTasks = true
	s.billing = &stubBilling{creditErr: status.Error(codes.FailedPrecondition, "upstream definite rejection")}
	server := newOrderServer(s, "task4b-test-token")
	ctx := task4bContext()
	o, row := paidCreditOrder(t, s, context.Background(), "task4b-poison-budget")
	for attempt := 0; attempt < 5; attempt++ {
		current := taskByID(t, s, row.ID)
		s.db.Model(&executionTaskRow{}).Where("id=?", row.ID).Update("next_run_at", time.Now().Add(-time.Second))
		_, err := server.ProcessOrderTask(ctx, &mallv1.ProcessOrderTaskReq{TaskKind: "fulfillment", TaskId: row.ID, Generation: current.Generation, AggregateId: o.OrderNo})
		if err == nil {
			t.Fatal("upstream rejected but reply successful")
		}
		if task4bReason(err, "TASK_POISON") != (attempt == 4) {
			t.Fatalf("attempt=%d durablepoison=%v err=%v", attempt, task4bReason(err, "TASK_POISON"), err)
		}
	}
	if current := taskByID(t, s, row.ID); current.Status != taskStatusFailed {
		t.Fatal("fifth failure not committed")
	}
}
func TestTask4bRPCAuthBeforeSQL(t *testing.T) {
	s := newOrderServer(&Store{}, "task4b-test-token")
	calls := []func(context.Context) error{
		func(ctx context.Context) error {
			_, err := s.ProcessOrderTask(ctx, &mallv1.ProcessOrderTaskReq{})
			return err
		},
		func(ctx context.Context) error {
			_, err := s.RunDueOrderTasks(ctx, &mallv1.RunDueOrderTasksReq{})
			return err
		},
		func(ctx context.Context) error {
			_, err := s.ListFailedOrderTasks(ctx, &mallv1.ListFailedOrderTasksReq{})
			return err
		},
		func(ctx context.Context) error {
			_, err := s.RequeueOrderTask(ctx, &mallv1.RequeueOrderTaskReq{})
			return err
		},
		func(ctx context.Context) error {
			_, err := s.IsolateOrderMessage(ctx, &mallv1.IsolateOrderMessageReq{})
			return err
		},
	}
	for _, values := range [][]string{nil, {"wrong"}, {"task4b-test-token", "task4b-test-token"}} {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{controlplane.MetadataKey: values})
		for i, call := range calls {
			if code := status.Code(call(ctx)); code != codes.Unauthenticated {
				t.Errorf("handler %d code=%v want unauthenticated", i, code)
			}
		}
	}
}

func task4bContext() context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs(controlplane.MetadataKey, "task4b-test-token"))
}

func taskByIDDeadline(t *testing.T, s *Store, id uint64) deadlineRow {
	t.Helper()
	var row deadlineRow
	if err := s.db.Where("id=?", id).First(&row).Error; err != nil {
		t.Fatalf("load deadline %d: %v", id, err)
	}
	return row
}
func TestTask4bRPCValidationBeforeSQL(t *testing.T) {
	s := newOrderServer(&Store{rocketMQTasks: true}, "task4b-test-token")
	ctx := task4bContext()
	calls := []func() error{
		func() error {
			_, e := s.ProcessOrderTask(ctx, &mallv1.ProcessOrderTaskReq{TaskKind: "order.fulfillment", TaskId: 1})
			return e
		},
		func() error {
			_, e := s.ProcessOrderTask(ctx, &mallv1.ProcessOrderTaskReq{TaskKind: "fulfillment"})
			return e
		},
		func() error { _, e := s.RunDueOrderTasks(ctx, &mallv1.RunDueOrderTasksReq{Limit: 101}); return e },
		func() error {
			_, e := s.ListFailedOrderTasks(ctx, &mallv1.ListFailedOrderTasksReq{TaskKind: "unknown", Limit: 1})
			return e
		},
		func() error {
			_, e := s.RequeueOrderTask(ctx, &mallv1.RequeueOrderTaskReq{TaskKind: "fulfillment", TaskId: 1, Operator: "", Reason: "test"})
			return e
		},
		func() error {
			_, e := s.IsolateOrderMessage(ctx, &mallv1.IsolateOrderMessageReq{Source: "unknown", MessageId: "id", Error: "test"})
			return e
		},
	}
	for i, call := range calls {
		if code := status.Code(call()); code != codes.InvalidArgument {
			t.Errorf("case %d code=%v want invalid argument", i, code)
		}
	}
}

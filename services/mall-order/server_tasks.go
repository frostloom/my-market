package main

import (
	"context"
	"errors"
	"strings"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"
)

// Only server-owned, committed task outcomes get typed details. In particular,
// an upstream billing status (or error text) is never a poison/ACK authority.
func taskRPCStatus(code codes.Code, reason string) error {
	st := status.New(code, "order task request failed")
	if reason != "" {
		if detailed, e := st.WithDetails(&errdetails.ErrorInfo{Domain: "mall.order.tasks", Reason: reason}); e == nil {
			return detailed.Err()
		}
	}
	return st.Err()
}
func mapTaskRPCError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errTaskAnchor):
		// Syntactically valid but wrong durable business anchor: an authenticated
		// envelope mismatch, not a malformed request and not TASK_POISON.
		return taskRPCStatus(codes.FailedPrecondition, "TASK_ENVELOPE_MISMATCH")
	case errors.Is(err, gorm.ErrRecordNotFound):
		return taskRPCStatus(codes.NotFound, "")
	case errors.Is(err, ErrTaskNotReady):
		return taskRPCStatus(codes.Unavailable, "TASK_NOT_READY")
	case errors.Is(err, ErrTaskLeaseLost), errors.Is(err, ErrTaskConflict):
		return taskRPCStatus(codes.Aborted, "TASK_RETRY")
	case errors.Is(err, ErrTaskUnsafeRecovery):
		return taskRPCStatus(codes.FailedPrecondition, "TASK_UNSAFE")
	case errors.Is(err, ErrProviderRefundManual):
		// A manual-review refund is never automatically executable; it is an
		// operator condition (TASK_UNSAFE), not a definite poison.
		return taskRPCStatus(codes.FailedPrecondition, "TASK_UNSAFE")
	case errors.Is(err, context.DeadlineExceeded):
		return taskRPCStatus(codes.DeadlineExceeded, "")
	case errors.Is(err, context.Canceled):
		return taskRPCStatus(codes.Canceled, "")
	default:
		return taskRPCStatus(codes.Unavailable, "")
	}
}
func validTaskKind(kind string, recovery bool) bool {
	if kind == "provider_refund" {
		// The durable channel-refund task kind is valid for execution, list and
		// requeue. It is a separate task table from fulfillment/deadline.
		return true
	}
	return kind == "fulfillment" || kind == "deadline" || (recovery && (kind == "failed_message" || kind == "message_outbox"))
}
func (s *orderServer) taskMode() error {
	if s.store == nil || !s.store.rocketMQTasks {
		return taskRPCStatus(codes.Unavailable, "TASK_NOT_READY")
	}
	return nil
}
func (s *orderServer) ProcessOrderTask(ctx context.Context, req *mallv1.ProcessOrderTaskReq) (*mallv1.OrderTaskReply, error) {
	if e := s.requireSeckillToken(ctx); e != nil {
		return nil, e
	}
	if req == nil || !validTaskKind(req.TaskKind, false) || req.TaskId == 0 || !taskASCII(req.AggregateId, 128) {
		return nil, status.Error(codes.InvalidArgument, "task kind and positive ID required")
	}
	if e := s.taskMode(); e != nil {
		return nil, e
	}
	ctx = anchoredTaskContext(ctx, req.AggregateId)
	var err error
	switch req.TaskKind {
	case "fulfillment":
		err = s.store.ProcessTaskByID(ctx, req.TaskId, req.Generation)
	case "deadline":
		err = s.store.ProcessDeadlineByID(ctx, req.TaskId, req.Generation)
	case "provider_refund":
		err = s.store.RunProviderRefund(ctx, req.TaskId, req.Generation)
	}
	if err != nil {
		// Failed rows may have been committed on a previous delivery. Re-read the
		// actual row before declaring poison; failures/lease races remain retryable.
		if !errors.Is(err, errTaskAnchor) && !errors.Is(err, ErrTaskConflict) && !errors.Is(err, ErrTaskLeaseLost) && !errors.Is(err, gorm.ErrRecordNotFound) {
			if req.TaskKind == "provider_refund" {
				// A provider_refund failed row is poison only when it is a durable
				// status3 failure; an unsafe/manual row is TASK_UNSAFE, never poison.
				if errors.Is(err, ErrTaskUnsafeRecovery) {
					return nil, mapTaskRPCError(err)
				}
				failed, ferr := s.store.providerRefundDurableFailed(ctx, req.TaskId, req.Generation, req.AggregateId)
				if ferr != nil {
					return nil, mapTaskRPCError(ferr)
				}
				if failed {
					return nil, taskRPCStatus(codes.FailedPrecondition, "TASK_POISON")
				}
				return nil, mapTaskRPCError(err)
			}
			table, failed := "fulfillment_tasks", int8(taskStatusFailed)
			if req.TaskKind == "deadline" {
				table, failed = "mall_deadline_tasks", deadlineFailed
			}
			var row struct {
				OrderNo    string
				Status     int8
				Generation uint64
			}
			if e := s.store.db.WithContext(ctx).Table(table).Select("order_no,status,generation").Where("id=?", req.TaskId).Take(&row).Error; e != nil {
				return nil, mapTaskRPCError(e)
			}
			if row.Status == failed && row.OrderNo == req.AggregateId && (row.Generation == req.Generation || (req.Generation != ^uint64(0) && row.Generation == req.Generation+1)) {
				return nil, taskRPCStatus(codes.FailedPrecondition, "TASK_POISON")
			}
		}
		return nil, mapTaskRPCError(err)
	}
	return &mallv1.OrderTaskReply{}, nil
}
func (s *orderServer) RunDueOrderTasks(ctx context.Context, req *mallv1.RunDueOrderTasksReq) (*mallv1.OrderTaskReply, error) {
	if e := s.requireSeckillToken(ctx); e != nil {
		return nil, e
	}
	if req == nil || req.Limit < 1 || req.Limit > 100 {
		return nil, status.Error(codes.InvalidArgument, "limit must be 1..100")
	}
	if e := s.taskMode(); e != nil {
		return nil, e
	}
	if e := s.store.RunDueOrderTasks(ctx, s.store.clock(), int(req.Limit)); e != nil {
		return nil, mapTaskRPCError(e)
	}
	return &mallv1.OrderTaskReply{}, nil
}
func (s *orderServer) ListFailedOrderTasks(ctx context.Context, req *mallv1.ListFailedOrderTasksReq) (*mallv1.ListFailedOrderTasksReply, error) {
	if e := s.requireSeckillToken(ctx); e != nil {
		return nil, e
	}
	if req == nil || !validTaskKind(req.TaskKind, true) || req.Limit < 1 || req.Limit > 100 {
		return nil, status.Error(codes.InvalidArgument, "task kind and limit 1..100 required")
	}
	if e := s.taskMode(); e != nil {
		return nil, e
	}
	rows, err := s.store.listFailedTasksKind(ctx, req.TaskKind, req.After, int(req.Limit))
	if err != nil {
		return nil, mapTaskRPCError(err)
	}
	reply := &mallv1.ListFailedOrderTasksReply{}
	for _, r := range rows {
		reply.Items = append(reply.Items, &mallv1.FailedOrderTask{TaskKind: r.TaskKind, TaskId: r.TaskID, Generation: r.Generation, OrderNo: r.OrderNo, LineNo: r.LineNo, TaskType: r.TaskType, RetryCount: r.RetryCount, DependencyAttempts: r.DependencyAttempts, EffectState: r.EffectState, LastError: r.LastError, OriginalPayload: r.OriginalPayload, Source: r.Source, MessageId: r.MessageID})
	}
	return reply, nil
}
func (s *orderServer) RequeueOrderTask(ctx context.Context, req *mallv1.RequeueOrderTaskReq) (*mallv1.OrderTaskReply, error) {
	if e := s.requireSeckillToken(ctx); e != nil {
		return nil, e
	}
	if req == nil || !validTaskKind(req.TaskKind, true) || recoveryInput(req.TaskId, req.ExpectedGeneration, req.Operator, req.Reason) != nil {
		return nil, status.Error(codes.InvalidArgument, "bounded recovery identity required")
	}
	if e := s.taskMode(); e != nil {
		return nil, e
	}
	var err error
	switch req.TaskKind {
	case "fulfillment":
		err = s.store.RequeueTask(ctx, req.TaskId, req.ExpectedGeneration, req.Operator, req.Reason)
	case "deadline":
		err = s.store.RequeueDeadlineTask(ctx, req.TaskId, req.ExpectedGeneration, req.Operator, req.Reason)
	case "failed_message":
		err = s.store.RequeueFailedMessage(ctx, req.TaskId, req.ExpectedGeneration, req.Operator, req.Reason)
	case "message_outbox":
		err = s.store.RequeueMessageOutbox(ctx, req.TaskId, req.ExpectedGeneration, req.Operator, req.Reason)
	case "provider_refund":
		err = s.store.RequeueProviderRefund(ctx, req.TaskId, req.ExpectedGeneration, req.Operator, req.Reason)
	}
	if err != nil {
		return nil, mapTaskRPCError(err)
	}
	return &mallv1.OrderTaskReply{}, nil
}
func (s *orderServer) IsolateOrderMessage(ctx context.Context, req *mallv1.IsolateOrderMessageReq) (*mallv1.OrderTaskReply, error) {
	if e := s.requireSeckillToken(ctx); e != nil {
		return nil, e
	}
	if req == nil || !taskASCII(req.Source, 127) || !taskASCII(req.MessageId, 128) || len(req.Body) > 4*1024*1024 || strings.TrimSpace(req.Error) == "" || len(req.Error) > 512 || (req.Source != "mall_order_work_v1" && req.Source != "mall_order_deadlines_v1" && req.Source != "mall_order_events_v1") {
		return nil, status.Error(codes.InvalidArgument, "bounded isolation evidence required")
	}
	if e := s.taskMode(); e != nil {
		return nil, e
	}
	if e := s.store.IsolateOrderMessage(ctx, req.Source, req.MessageId, req.Body, req.Error); e != nil {
		return nil, mapTaskRPCError(e)
	}
	return &mallv1.OrderTaskReply{}, nil
}

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// FailedTask is the durable, kind-scoped failed-work view (one table's ID
// keyset at a time; mixed-table pagination is forbidden).
type FailedTask struct {
	TaskKind           string
	TaskID, Generation uint64
	OrderNo            string
	LineNo             int32
	TaskType           string
	RetryCount         uint32
	DependencyAttempts uint64
	EffectState        uint32
	LastError          string
	OriginalPayload    []byte
	Source, MessageID  string
}

func (s *Store) ListFailedTasks(ctx context.Context, after uint64, limit int) ([]FailedTask, error) {
	return s.listFailedTasksKind(ctx, "fulfillment", after, limit)
}

func (s *Store) listFailedTasksKind(ctx context.Context, kind string, after uint64, limit int) ([]FailedTask, error) {
	if !s.rocketMQTasks || limit < 1 || limit > 100 {
		return nil, errors.New("mall-order: MQ failed list limit 1..100 required")
	}
	result := make([]FailedTask, 0)
	switch kind {
	case "fulfillment":
		var rows []executionTaskRow
		if err := s.db.WithContext(ctx).Where("id>? AND status=?", after, taskStatusFailed).Order("id").Limit(limit).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			result = append(result, FailedTask{TaskKind: kind, TaskID: r.ID, Generation: r.Generation, OrderNo: r.OrderNo, LineNo: r.LineNo, TaskType: strconv.Itoa(int(r.TaskType)), RetryCount: uint32(r.RetryCount), DependencyAttempts: r.DependencyAttempts, EffectState: uint32(r.EffectState), LastError: r.LastError, OriginalPayload: r.ExecutionPayload})
		}
	case "deadline":
		var rows []deadlineRow
		if err := s.db.WithContext(ctx).Where("id>? AND status=?", after, deadlineFailed).Order("id").Limit(limit).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			raw, _ := json.Marshal(r.task())
			result = append(result, FailedTask{TaskKind: kind, TaskID: r.ID, Generation: r.Generation, OrderNo: r.OrderNo, TaskType: r.TaskType, DependencyAttempts: r.AttemptCount, LastError: r.LastError, OriginalPayload: raw})
		}
	case "failed_message":
		var rows []failedMessageRow
		if err := s.db.WithContext(ctx).Where("id>? AND status=?", after, messagePending).Order("id").Limit(limit).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			result = append(result, FailedTask{TaskKind: kind, TaskID: r.ID, Generation: r.Generation, LastError: r.LastError, OriginalPayload: r.Body, Source: r.Source, MessageID: r.MessageID})
		}
	case "provider_refund":
		return s.listFailedProviderRefunds(ctx, after, limit)
	case "message_outbox":
		var rows []messageOutboxRow
		if err := s.db.WithContext(ctx).Where("id>? AND status=?", after, messageFailed).Order("id").Limit(limit).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			result = append(result, FailedTask{TaskKind: kind, TaskID: r.ID, Generation: r.Generation, OrderNo: r.AggregateID, TaskType: r.EventType, DependencyAttempts: r.AttemptCount, LastError: r.LastError, OriginalPayload: r.PayloadRaw, Source: r.Topic, MessageID: r.EventID})
		}
	default:
		return nil, errors.New("mall-order: unsupported task kind")
	}
	return result, nil
}

func recoveryInput(id, generation uint64, operator, reason string) error {
	if id == 0 || generation == ^uint64(0) || strings.TrimSpace(operator) == "" || len([]rune(operator)) > 128 || strings.TrimSpace(reason) == "" || len([]rune(reason)) > 512 {
		return fmt.Errorf("%w: bounded recovery identity/operator/reason required", ErrTaskUnsafeRecovery)
	}
	return nil
}

// scanCursorState is a consistent read→select→advance unit for one sub-scan.
// runSelect must execute the SELECT while holding the per-Store mutex and return
// the highest ID actually selected (0 for an empty batch). Advancing under the
// same lock keeps concurrent scans on one Store from duplicating a batch, and
// an empty batch always wraps the cursor to 0 so a failed item below the cursor
// is retried on the next pass instead of being stranded forever.
func (s *Store) scanCursorState(key string, runSelect func(after uint64) (last uint64, err error)) error {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	if s.scanCursors == nil {
		s.scanCursors = make(map[string]uint64)
	}
	last, err := runSelect(s.scanCursors[key])
	if last == 0 {
		// Empty tail (or only skipped items): wrap so the next pass rescans from
		// the start. A failed row that a prior saturated pass advanced past is
		// therefore revisited, never stranded.
		s.scanCursors[key] = 0
	} else {
		s.scanCursors[key] = last
	}
	return err
}

// RequeueTask safely requeues one failed fulfillment task (only fulfillment;
// other kinds use their named helpers). It validates expected generation, that
// the effect never started (state 0), the paid order and the frozen evidence,
// appends an audit, bumps generation and re-emits exactly the selected task's
// next-generation message. Billing refs are never changed.
func (s *Store) RequeueTask(ctx context.Context, id, expectedGeneration uint64, operator, reason string) error {
	if !s.rocketMQTasks {
		return errors.New("mall-order: MQ recovery disabled")
	}
	if err := recoveryInput(id, expectedGeneration, operator, reason); err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, taskAction)
	defer cancel()
	var identity executionTaskRow
	if err := s.db.WithContext(callCtx).Where("id=?", id).First(&identity).Error; err != nil {
		return err
	}
	return s.db.WithContext(callCtx).Transaction(func(tx *gorm.DB) error {
		var o orderRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", identity.OrderNo).First(&o).Error; err != nil {
			return err
		}
		var t executionTaskRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", id).First(&t).Error; err != nil {
			return err
		}
		if t.OrderNo != o.OrderNo || t.Generation != expectedGeneration || t.Status != taskStatusFailed || o.Status != orderStatusPaid || t.EffectState != 0 || t.LeaseUntil > s.clock().UnixMilli() {
			return fmt.Errorf("%w: unsafe/stale fulfillment requeue", ErrTaskUnsafeRecovery)
		}
		// Legacy generation-0 funds tasks with empty evidence are operator-blocked:
		// backfilled evidence cannot prove the effect never executed.
		if t.Generation == 0 && len(t.ExecutionPayload) == 0 && (t.TaskType == taskTypeCredit || t.TaskType == taskTypeSubscribe) {
			return fmt.Errorf("%w: legacy unknown funds task is operator-blocked", ErrTaskUnsafeRecovery)
		}
		var item orderItemRow
		if err := tx.Where("order_id=? AND line_no=?", o.ID, t.LineNo).First(&item).Error; err != nil {
			return fmt.Errorf("%w: missing immutable order line", ErrTaskUnsafeRecovery)
		}
		p, err := snapshotExecution(o, item, t.FulfillmentTaskRow)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrTaskUnsafeRecovery, err)
		}
		if err := validateExecution(t.ExecutionPayload, p); err != nil {
			return fmt.Errorf("%w: %v", ErrTaskUnsafeRecovery, err)
		}
		if o.PaidAt == nil {
			return fmt.Errorf("%w: missing immutable paid instant", ErrTaskUnsafeRecovery)
		}
		next := t.Generation + 1
		now := s.clock()
		if err := appendAuditTx(tx, "fulfillment", strconv.FormatUint(id, 10), t.Generation, next, operator, reason, t.LastError, now); err != nil {
			return err
		}
		res := tx.Model(&executionTaskRow{}).Where("id=? AND status=? AND generation=? AND effect_state=?", id, taskStatusFailed, t.Generation, 0).Updates(map[string]any{"status": taskStatusPending, "generation": next, "lease_owner": "", "lease_until": 0, "next_run_at": now, "retry_count": 0, "last_error": ""})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return fmt.Errorf("%w: fulfillment requeue raced", ErrTaskUnsafeRecovery)
		}
		return s.enqueueFulfillmentTaskTx(callCtx, tx, o, t.FulfillmentTaskRow, next, *o.PaidAt)
	})
}

// IsolateOrderMessage durably stores raw poison bytes (unmodified) before ACK.
func (s *Store) IsolateOrderMessage(ctx context.Context, source, messageID string, body []byte, cause string) error {
	if !s.rocketMQTasks || !taskASCII(source, 127) || !taskASCII(messageID, 128) || len(body) > 4*1024*1024 || strings.TrimSpace(cause) == "" {
		return errors.New("mall-order: bounded message isolation evidence required")
	}
	switch source {
	case "mall_order_work_v1", "mall_order_deadlines_v1", "mall_order_events_v1":
	default:
		return errors.New("mall-order: unsupported isolation source")
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return s.isolateMessageTx(tx, source, messageID, body, cause) })
}

func (s *Store) isolateMessageTx(tx *gorm.DB, source, messageID string, body []byte, cause string) error {
	now := s.clock().UnixMilli()
	r := failedMessageRow{Source: source, MessageID: messageID, Body: append([]byte(nil), body...), Status: messagePending, LastError: taskError(errors.New(cause)), CreatedAt: now, UpdatedAt: now}
	err := tx.Create(&r).Error
	if !taskDuplicate(err) {
		return err
	}
	var old failedMessageRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("source=? AND message_id=?", source, messageID).First(&old).Error; err != nil {
		return err
	}
	if string(old.Body) != string(body) {
		return ErrTaskConflict
	}
	return nil
}

// failMessage marks an outbox row failed and durably isolates its raw bytes in
// one transaction; callers must not ACK before this commits.
func (s *Store) failMessage(ctx context.Context, r TaskReceipt, raw messageOutboxRow, cause error) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current messageOutboxRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", r.ID).First(&current).Error; err != nil {
			return err
		}
		now := s.clock().UnixMilli()
		if current.Generation != r.Generation || current.LeaseOwner != r.LeaseOwner || current.LeaseUntil <= now || current.Status != messagePending {
			return ErrTaskLeaseLost
		}
		if err := s.isolateMessageTx(tx, raw.Topic, raw.EventID, raw.PayloadRaw, cause.Error()); err != nil {
			return err
		}
		res := tx.Model(&messageOutboxRow{}).Where("id=? AND status=? AND generation=? AND lease_owner=?", r.ID, messagePending, r.Generation, r.LeaseOwner).Updates(map[string]any{"status": messageFailed, "last_error": taskError(cause), "lease_owner": "", "lease_until": 0, "updated_at": now})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrTaskLeaseLost
		}
		return nil
	})
}

// RequeueDeadlineTask requeues a failed ordinary deadline only when it is a
// legal ordinary_payment_timeout v1 task on a non-terminal order; due/version
// are preserved (no recomputation) and an audit is appended.
func (s *Store) RequeueDeadlineTask(ctx context.Context, id, generation uint64, operator, reason string) error {
	if !s.rocketMQTasks {
		return errors.New("mall-order: MQ recovery disabled")
	}
	if err := recoveryInput(id, generation, operator, reason); err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, taskAction)
	defer cancel()
	var identity deadlineRow
	if err := s.db.WithContext(callCtx).Where("id=?", id).First(&identity).Error; err != nil {
		return err
	}
	if knownManagedDeadline(identity.TaskType, identity.Version) {
		return s.requeueManagedDeadlineTask(callCtx, &identity, generation, operator, reason)
	}
	return s.db.WithContext(callCtx).Transaction(func(tx *gorm.DB) error {
		var o orderRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", identity.OrderNo).First(&o).Error; err != nil {
			return err
		}
		var d deadlineRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", id).First(&d).Error; err != nil {
			return err
		}
		if d.OrderNo != o.OrderNo || d.Generation != generation || d.Status != deadlineFailed || d.LeaseUntil > s.clock().UnixMilli() {
			return fmt.Errorf("%w: unsafe/stale deadline requeue", ErrTaskUnsafeRecovery)
		}
		if d.TaskType != ordinaryPaymentTimeout || d.Version != 1 {
			return fmt.Errorf("%w: deadline policy not ready", ErrTaskNotReady)
		}
		if o.Status != orderStatusCreated {
			return fmt.Errorf("%w: deadline order is terminal", ErrTaskUnsafeRecovery)
		}
		if d.DueAt != o.CreatedAt.Add(orderTimeout).UnixMilli() {
			return fmt.Errorf("%w: deadline due does not match original creation", ErrTaskUnsafeRecovery)
		}
		next := d.Generation + 1
		now := s.clock()
		if err := appendAuditTx(tx, "deadline", strconv.FormatUint(id, 10), d.Generation, next, operator, reason, d.LastError, now); err != nil {
			return err
		}
		res := tx.Model(&deadlineRow{}).Where("id=? AND status=? AND generation=?", id, deadlineFailed, d.Generation).Updates(map[string]any{"status": deadlinePending, "generation": next, "lease_owner": "", "lease_until": 0, "next_run_at": d.DueAt, "last_error": "", "updated_at": now.UnixMilli()})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return fmt.Errorf("%w: deadline requeue raced", ErrTaskUnsafeRecovery)
		}
		return nil
	})
}

// requeueManagedDeadlineTask safely requeues one failed managed deadline. It
// takes the same goods→activity→order→task lock prefix as managed execution,
// validates the immutable quote-history due and marker/current state, and only
// then appends an audit and bumps generation→pending. done/terminal rows cannot
// be revived; the due/version/raw are never changed.
func (s *Store) requeueManagedDeadlineTask(ctx context.Context, identity *deadlineRow, generation uint64, operator, reason string) error {
	if !s.managedReady() {
		return ErrQuoteNotReady
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row, _, _, _, _, err := s.lockManagedQuotePrefixTx(ctx, tx, identity.OrderNo, s.clock, nil)
		if err != nil {
			return err
		}
		var d deadlineRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", identity.ID).First(&d).Error; err != nil {
			return err
		}
		if d.OrderNo != row.OrderNo || d.TaskType != identity.TaskType || d.Version != identity.Version {
			return fmt.Errorf("%w: unsafe/stale deadline requeue", ErrTaskUnsafeRecovery)
		}
		if d.Generation != generation || d.Status != deadlineFailed || d.LeaseUntil > s.clock().UnixMilli() {
			return fmt.Errorf("%w: unsafe/stale deadline requeue", ErrTaskUnsafeRecovery)
		}
		if !knownManagedDeadline(d.TaskType, d.Version) {
			return fmt.Errorf("%w: deadline policy not ready", ErrTaskNotReady)
		}
		if row.Status != orderStatusCreated {
			return fmt.Errorf("%w: deadline order is terminal", ErrTaskUnsafeRecovery)
		}
		if _, err := managedDeadlineAnchor(tx, &d); err != nil {
			return fmt.Errorf("%w: %v", ErrTaskUnsafeRecovery, err)
		}
		next := d.Generation + 1
		now := s.clock()
		if err := appendAuditTx(tx, "deadline", strconv.FormatUint(d.ID, 10), d.Generation, next, operator, reason, d.LastError, now); err != nil {
			return err
		}
		res := tx.Model(&deadlineRow{}).Where("id=? AND status=? AND generation=?", d.ID, deadlineFailed, d.Generation).Updates(map[string]any{"status": deadlinePending, "generation": next, "lease_owner": "", "lease_until": 0, "next_run_at": d.DueAt, "last_error": "", "updated_at": now.UnixMilli()})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return fmt.Errorf("%w: deadline requeue raced", ErrTaskUnsafeRecovery)
		}
		return nil
	})
}

// RequeueFailedMessage re-emits a known, valid work/deadline envelope whose raw
// bytes are unchanged and whose referenced task still exists in a live state.
// Invalid/unknown records stay operator-blocked and the raw is never edited.
func (s *Store) RequeueFailedMessage(ctx context.Context, id, generation uint64, operator, reason string) error {
	if !s.rocketMQTasks {
		return errors.New("mall-order: MQ recovery disabled")
	}
	if err := recoveryInput(id, generation, operator, reason); err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, taskAction)
	defer cancel()
	// Unlocked identity read decides the order; the locked path then re-reads
	// everything in order→task→inbox/outbox sequence (no lock-order inversion).
	var ident failedMessageRow
	if err := s.db.WithContext(callCtx).Where("id=?", id).First(&ident).Error; err != nil {
		return err
	}
	env, err := decodeKnownEnvelope(ident.Source, ident.Body)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrTaskUnsafeRecovery, err)
	}
	anchor, err := anchorFromEnvelope(env)
	if err != nil {
		return err
	}
	return s.db.WithContext(callCtx).Transaction(func(tx *gorm.DB) error {
		if err := s.lockEnvelopeAnchorTx(callCtx, tx, anchor); err != nil {
			return err
		}
		var m failedMessageRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", id).First(&m).Error; err != nil {
			return err
		}
		if m.Generation != generation || m.Status != messagePending {
			return fmt.Errorf("%w: unsafe/stale failed-message requeue", ErrTaskUnsafeRecovery)
		}
		if m.Source != ident.Source || string(m.Body) != string(ident.Body) {
			return fmt.Errorf("%w: failed-message raw changed", ErrTaskUnsafeRecovery)
		}
		if err := s.validateEnvelopeAnchorTx(tx, env, anchor); err != nil {
			return err
		}
		next := m.Generation + 1
		now := s.clock()
		if err := appendAuditTx(tx, m.Source, m.MessageID, m.Generation, next, operator, reason, m.LastError, now); err != nil {
			return err
		}
		res := tx.Model(&failedMessageRow{}).Where("id=? AND status=? AND generation=?", id, messagePending, m.Generation).Updates(map[string]any{"status": messageDelivered, "generation": next, "last_error": "", "updated_at": now.UnixMilli()})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return fmt.Errorf("%w: failed-message requeue raced", ErrTaskUnsafeRecovery)
		}
		return s.republishEnvelopeTx(callCtx, tx, m.Source, env, anchor)
	})
}

// RequeueMessageOutbox requeues a failed outbox row only when its authoritative
// raw still maps to a known, live task of the same kind; the raw is unchanged
// and the business event id (not a broker id) is preserved.
func (s *Store) RequeueMessageOutbox(ctx context.Context, id, generation uint64, operator, reason string) error {
	if !s.rocketMQTasks {
		return errors.New("mall-order: MQ recovery disabled")
	}
	if err := recoveryInput(id, generation, operator, reason); err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, taskAction)
	defer cancel()
	// Unlocked identity read decides the order; the locked path then re-reads
	// everything in order→task→inbox/outbox sequence (no lock-order inversion).
	var ident messageOutboxRow
	if err := s.db.WithContext(callCtx).Where("id=?", id).First(&ident).Error; err != nil {
		return err
	}
	if err := ident.validateRaw(); err != nil {
		return fmt.Errorf("%w: %v", ErrTaskUnsafeRecovery, err)
	}
	env := ident.envelope()
	anchor, err := anchorFromEnvelope(env)
	if err != nil {
		return err
	}
	return s.db.WithContext(callCtx).Transaction(func(tx *gorm.DB) error {
		if err := s.lockEnvelopeAnchorTx(callCtx, tx, anchor); err != nil {
			return err
		}
		var m messageOutboxRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", id).First(&m).Error; err != nil {
			return err
		}
		if m.Generation != generation || m.Status != messageFailed {
			return fmt.Errorf("%w: unsafe/stale outbox requeue", ErrTaskUnsafeRecovery)
		}
		if m.EventID != ident.EventID || string(m.PayloadRaw) != string(ident.PayloadRaw) || m.Topic != ident.Topic {
			return fmt.Errorf("%w: outbox raw changed", ErrTaskUnsafeRecovery)
		}
		if err := s.validateEnvelopeAnchorTx(tx, env, anchor); err != nil {
			return err
		}
		next := m.Generation + 1
		now := s.clock().UnixMilli()
		if err := appendAuditTx(tx, m.Topic, m.EventID, m.Generation, next, operator, reason, m.LastError, time.UnixMilli(now)); err != nil {
			return err
		}
		res := tx.Model(&messageOutboxRow{}).Where("id=? AND status=? AND generation=?", id, messageFailed, m.Generation).Updates(map[string]any{"status": messagePending, "generation": next, "lease_owner": "", "lease_until": 0, "next_run_at": now, "last_error": "", "updated_at": now})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return fmt.Errorf("%w: outbox requeue raced", ErrTaskUnsafeRecovery)
		}
		return nil
	})
}

// appendAuditTx appends one immutable audit row (no historical UPDATE).
func appendAuditTx(tx *gorm.DB, source, messageID string, from, to uint64, operator, reason, lastError string, now time.Time) error {
	audit := taskAuditRow{Source: source, MessageID: messageID, FromGeneration: from, ToGeneration: to, Operator: operator, Reason: reason, Error: lastError, CreatedAt: now.UnixMilli()}
	return tx.Create(&audit).Error
}

// decodeKnownEnvelope accepts only the two fixed work/deadline envelope shapes
// whose identity and payload fields map to a real task of the same kind.
func decodeKnownEnvelope(source string, body []byte) (mallmq.Envelope, error) {
	var env mallmq.Envelope
	if len(body) == 0 || len(body) > 4*1024*1024 {
		return env, errors.New("missing/bounded envelope body")
	}
	d := json.NewDecoder(strings.NewReader(string(body)))
	d.DisallowUnknownFields()
	if err := d.Decode(&env); err != nil {
		return env, fmt.Errorf("invalid envelope: %w", err)
	}
	if err := env.Validate(); err != nil {
		return env, err
	}
	if !taskASCII(env.EventID, 128) || !taskASCII(env.EventType, 64) || !taskASCII(env.AggregateID, 128) {
		return env, errors.New("invalid bounded envelope identity")
	}
	switch {
	case env.EventType == "order.fulfillment":
		if source != "mall_order_work_v1" || env.SchemaVersion != 1 || env.AggregateVersion != 1 {
			return env, errors.New("fulfillment envelope does not match its source")
		}
	case env.EventType == "order.deadline":
		// A past-due deadline travels on the NORMAL work channel after its DELAY
		// window; it stays a deadline by event_type (never treated as fulfillment).
		if (source != "mall_order_deadlines_v1" && source != "mall_order_work_v1") || env.SchemaVersion != 1 || env.AggregateVersion != 1 {
			return env, errors.New("deadline envelope does not match its source")
		}
	case env.EventType == "order.provider_refund":
		// The refund wake is NORMAL work only, schema1/aggregate1.
		if source != "mall_order_work_v1" || env.SchemaVersion != 1 || env.AggregateVersion != 1 {
			return env, errors.New("provider refund envelope does not match its source")
		}
	default:
		return env, errors.New("unsupported envelope event type")
	}
	return env, nil
}

// envelopeAnchor is the business identity a poison envelope must map onto: the
// order it belongs to plus the fulfillment task or deadline it wakes.
type envelopeAnchor struct {
	eventType string
	orderNo   string
	taskID    uint64
	deadline  bool
	// refund marks a provider-refund task. It is a separate table/kind from
	// fulfillment/deadline and must never be queried as a fulfillment task id.
	refund bool
}

// anchorFromEnvelope strictly decodes the payload per event type. Fulfillment
// carries exactly task_id/generation; deadline carries exactly
// task_id/generation/task_type/version. All fields are required (generation 0
// is legal), and null/unknown/trailing JSON is rejected.
func anchorFromEnvelope(env mallmq.Envelope) (envelopeAnchor, error) {
	switch env.EventType {
	case "order.fulfillment":
		p, err := decodeTaskPayload(env.Payload, []string{"task_id", "generation"})
		if err != nil {
			return envelopeAnchor{}, err
		}
		if p.TaskID == 0 {
			return envelopeAnchor{}, fmt.Errorf("%w: zero task id", ErrTaskUnsafeRecovery)
		}
		return envelopeAnchor{eventType: env.EventType, orderNo: env.AggregateID, taskID: p.TaskID}, nil
	case "order.deadline":
		p, err := decodeTaskPayload(env.Payload, []string{"task_id", "generation", "task_type", "version"})
		if err != nil {
			return envelopeAnchor{}, err
		}
		// Accept the ordinary policy and the two known managed policies. Unknown
		// types or a zero version stay operator-blocked; the SQL current row is the
		// final version/due authority.
		ordinary := p.TaskType == ordinaryPaymentTimeout && p.Version == 1
		managed := knownManagedDeadline(p.TaskType, p.Version)
		if p.TaskID == 0 || (!ordinary && !managed) {
			return envelopeAnchor{}, fmt.Errorf("%w: unsupported deadline payload", ErrTaskUnsafeRecovery)
		}
		return envelopeAnchor{eventType: env.EventType, orderNo: env.AggregateID, taskID: p.TaskID, deadline: true}, nil
	case "order.provider_refund":
		p, err := decodeTaskPayload(env.Payload, []string{"task_id", "generation"})
		if err != nil {
			return envelopeAnchor{}, err
		}
		if p.TaskID == 0 {
			return envelopeAnchor{}, fmt.Errorf("%w: zero refund task id", ErrTaskUnsafeRecovery)
		}
		if env.EventID != fmt.Sprintf("order.provider_refund:%d:%d", p.TaskID, p.Generation) {
			return envelopeAnchor{}, fmt.Errorf("%w: refund event id mismatch", ErrTaskUnsafeRecovery)
		}
		return envelopeAnchor{eventType: env.EventType, orderNo: env.AggregateID, taskID: p.TaskID, refund: true}, nil
	default:
		return envelopeAnchor{}, fmt.Errorf("%w: unsupported envelope event type", ErrTaskUnsafeRecovery)
	}
}

type taskPayload struct {
	TaskID     uint64 `json:"task_id"`
	Generation uint64 `json:"generation"`
	TaskType   string `json:"task_type"`
	Version    uint64 `json:"version"`
}

// decodeTaskPayload requires the exact field set (presence of every field,
// including zero-valued generation), rejects null/unknown/trailing JSON.
func decodeTaskPayload(raw []byte, required []string) (taskPayload, error) {
	var out taskPayload
	if len(raw) == 0 || len(raw) > 65536 {
		return out, fmt.Errorf("%w: missing/bounded task payload", ErrTaskUnsafeRecovery)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return out, fmt.Errorf("%w: invalid task payload", ErrTaskUnsafeRecovery)
	}
	if len(fields) != len(required) {
		return out, fmt.Errorf("%w: task payload field set mismatch", ErrTaskUnsafeRecovery)
	}
	for _, key := range required {
		v, ok := fields[key]
		if !ok || len(v) == 0 || string(v) == "null" {
			return out, fmt.Errorf("%w: task payload missing field %q", ErrTaskUnsafeRecovery, key)
		}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&out); err != nil {
		return out, fmt.Errorf("%w: invalid task payload", ErrTaskUnsafeRecovery)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return out, fmt.Errorf("%w: trailing task payload", ErrTaskUnsafeRecovery)
	}
	return out, nil
}

// lockOrderTaskTx takes the order→task locks for a requeue in that fixed order.
// A missing order is a definite unsafe anchor (not a silent skip).
func lockOrderTaskTx(tx *gorm.DB, orderNo string, taskID uint64, deadline bool) error {
	var o orderRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", orderNo).First(&o).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("%w: anchor order missing", ErrTaskUnsafeRecovery)
		}
		return err
	}
	var err error
	if deadline {
		var d deadlineRow
		err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", taskID).First(&d).Error
	} else {
		var t executionTaskRow
		err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", taskID).First(&t).Error
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("%w: anchor task missing", ErrTaskUnsafeRecovery)
	}
	return err
}

// lockEnvelopeAnchorTx locks the anchor for one poison-envelope requeue in the
// lock order its policy requires. A managed deadline takes the shared
// goods→activity→order→origin prefix BEFORE the deadline row (never order-then-
// goods); fulfillment and ordinary deadlines keep the original order→task order.
// The policy is chosen by an unlocked identity pre-read only to establish lock
// order; validateEnvelopeAnchorTx re-reads the row under lock as the authority.
// Every query runs on the caller's bounded context so a contended row lock cannot
// block past the caller deadline; a ctx error stays in the chain (multi-%w).
func (s *Store) lockEnvelopeAnchorTx(ctx context.Context, tx *gorm.DB, anchor envelopeAnchor) error {
	if anchor.refund {
		// Refund lock order: managed goods/activity → order → payment → refund row
		// LAST. The unlocked probe only establishes the payment id for ordering; the
		// locked validate re-reads everything as authority.
		if err := s.lockRefundAnchorPrefixTx(ctx, tx, anchor.orderNo, s.clock); err != nil {
			return fmt.Errorf("%w: %w", ErrTaskUnsafeRecovery, err)
		}
		var o managedOrderRow
		if err := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", anchor.orderNo).Take(&o).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("%w: anchor order missing", ErrTaskUnsafeRecovery)
			}
			return err
		}
		var probe providerRefundRow
		if err := tx.WithContext(ctx).Where("id=?", anchor.taskID).Take(&probe).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("%w: anchor refund missing", ErrTaskUnsafeRecovery)
			}
			return err
		}
		if probe.PaymentRecordID != 0 {
			var pay managedPaymentRow
			if err := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", probe.PaymentRecordID).Take(&pay).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return fmt.Errorf("%w: anchor payment missing", ErrTaskUnsafeRecovery)
				}
				return err
			}
		}
		var row providerRefundRow
		if err := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", anchor.taskID).Take(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("%w: anchor refund missing", ErrTaskUnsafeRecovery)
			}
			return err
		}
		return nil
	}
	if anchor.deadline && s.managedReady() {
		var probe deadlineRow
		if err := tx.WithContext(ctx).Where("id=?", anchor.taskID).Take(&probe).Error; err == nil && knownManagedDeadline(probe.TaskType, probe.Version) {
			if _, _, _, _, _, err := s.lockManagedQuotePrefixTx(ctx, tx, anchor.orderNo, s.clock, nil); err != nil {
				return fmt.Errorf("%w: %w", ErrTaskUnsafeRecovery, err)
			}
			var d deadlineRow
			if err := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", anchor.taskID).Take(&d).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return fmt.Errorf("%w: anchor task missing", ErrTaskUnsafeRecovery)
				}
				return err
			}
			return nil
		}
	}
	return lockOrderTaskTx(tx, anchor.orderNo, anchor.taskID, anchor.deadline)
}

// validateEnvelopeAnchorTx re-reads the anchor task and order under the lock and
// verifies identity, current generation (payload + event id), deadline
// type/version/due and a non-terminal order. It does not re-lock (already held).
func (s *Store) validateEnvelopeAnchorTx(tx *gorm.DB, env mallmq.Envelope, anchor envelopeAnchor) error {
	if anchor.refund {
		return s.validateRefundEnvelopeAnchorTx(tx, env, anchor)
	}
	var o orderRow
	if err := tx.Where("order_no=?", anchor.orderNo).First(&o).Error; err != nil {
		return fmt.Errorf("%w: anchor order missing", ErrTaskUnsafeRecovery)
	}
	if o.Status != orderStatusCreated && o.Status != orderStatusPaid {
		return fmt.Errorf("%w: anchor order is terminal", ErrTaskUnsafeRecovery)
	}
	if !anchor.deadline {
		p, err := decodeTaskPayload(env.Payload, []string{"task_id", "generation"})
		if err != nil {
			return err
		}
		var t executionTaskRow
		if err := tx.Where("id=?", anchor.taskID).First(&t).Error; err != nil {
			return fmt.Errorf("%w: referenced task missing", ErrTaskUnsafeRecovery)
		}
		if t.OrderNo != anchor.orderNo || t.Status == taskStatusDone || t.Status == taskStatusVoided {
			return fmt.Errorf("%w: task terminal/mismatched", ErrTaskUnsafeRecovery)
		}
		if p.Generation != t.Generation {
			return fmt.Errorf("%w: payload generation is not current", ErrTaskUnsafeRecovery)
		}
		if env.EventID != fmt.Sprintf("order.fulfillment:%d:%d", t.ID, t.Generation) {
			return fmt.Errorf("%w: event id does not match current generation", ErrTaskUnsafeRecovery)
		}
		return nil
	}
	p, err := decodeTaskPayload(env.Payload, []string{"task_id", "generation", "task_type", "version"})
	if err != nil {
		return err
	}
	var d deadlineRow
	if err := tx.Where("id=?", anchor.taskID).First(&d).Error; err != nil {
		return fmt.Errorf("%w: referenced deadline missing", ErrTaskUnsafeRecovery)
	}
	if d.OrderNo != anchor.orderNo || d.Status == deadlineDone {
		return fmt.Errorf("%w: deadline terminal/mismatched", ErrTaskUnsafeRecovery)
	}
	managed := knownManagedDeadline(d.TaskType, d.Version)
	if !managed && (d.TaskType != ordinaryPaymentTimeout || d.Version != 1) {
		return fmt.Errorf("%w: deadline terminal/mismatched", ErrTaskUnsafeRecovery)
	}
	if p.Generation != d.Generation || p.TaskType != d.TaskType || p.Version != d.Version {
		return fmt.Errorf("%w: payload does not match current deadline", ErrTaskUnsafeRecovery)
	}
	if env.EventID != fmt.Sprintf("order.deadline:%d:%d", d.ID, d.Generation) {
		return fmt.Errorf("%w: deadline event id does not match current generation", ErrTaskUnsafeRecovery)
	}
	if managed {
		// Managed deadlines are anchored to immutable quote history, never to the
		// mutable order creation instant.
		if _, err := managedDeadlineAnchor(tx, &d); err != nil {
			return fmt.Errorf("%w: %v", ErrTaskUnsafeRecovery, err)
		}
		return nil
	}
	if d.DueAt != o.CreatedAt.Add(orderTimeout).UnixMilli() {
		return fmt.Errorf("%w: deadline due does not match original creation", ErrTaskUnsafeRecovery)
	}
	return nil
}

// republishEnvelopeTx re-emits the exact business event (same event id) into the
// durable outbox; a deadline keeps its original due time, NORMAL work stays
// NORMAL (a past-due deadline work message is not silently refused here).
func (s *Store) republishEnvelopeTx(ctx context.Context, tx *gorm.DB, source string, env mallmq.Envelope, anchor envelopeAnchor) error {
	var deliverAt time.Time
	// A deadline keeps its original due only on the DELAY topic; once past due it
	// travels as NORMAL work (zero deliverAt) and stays a deadline by event_type.
	if anchor.deadline && source == "mall_order_deadlines_v1" {
		var d deadlineRow
		if err := tx.Where("id=?", anchor.taskID).First(&d).Error; err != nil {
			return err
		}
		deliverAt = time.UnixMilli(d.DueAt).UTC()
	}
	return s.EnqueueMessageTx(ctx, tx, env, source, deliverAt)
}

// validateRefundEnvelopeAnchorTx re-reads the refund task, order, payment and raw
// under the held lock. A refund may target a closed/paid/fulfilled/refunded parent
// order, so it is validated against its OWN pending/failed status, payment status
// 6 and current generation — never the generic order-created restriction. A
// confirmed/manual/unsafe row or a generation/event-id mismatch is refused.
func (s *Store) validateRefundEnvelopeAnchorTx(tx *gorm.DB, env mallmq.Envelope, anchor envelopeAnchor) error {
	p, err := decodeTaskPayload(env.Payload, []string{"task_id", "generation"})
	if err != nil {
		return err
	}
	var order managedOrderRow
	if err := tx.Where("order_no=?", anchor.orderNo).Take(&order).Error; err != nil {
		return fmt.Errorf("%w: anchor order missing", ErrTaskUnsafeRecovery)
	}
	var row providerRefundRow
	if err := tx.Where("id=?", anchor.taskID).Take(&row).Error; err != nil {
		return fmt.Errorf("%w: referenced refund missing", ErrTaskUnsafeRecovery)
	}
	if row.OrderNo != anchor.orderNo || row.TenantID != order.TenantID {
		return fmt.Errorf("%w: refund identity mismatched", ErrTaskUnsafeRecovery)
	}
	if row.Status != providerRefundPending && row.Status != providerRefundFailed {
		return fmt.Errorf("%w: refund is terminal", ErrTaskUnsafeRecovery)
	}
	if row.LastError == taskError(ErrProviderRefundUnsafe) {
		return fmt.Errorf("%w: refund unsafe", ErrTaskUnsafeRecovery)
	}
	if p.Generation != row.Generation {
		return fmt.Errorf("%w: payload generation is not current", ErrTaskUnsafeRecovery)
	}
	if env.EventID != fmt.Sprintf("order.provider_refund:%d:%d", row.ID, row.Generation) {
		return fmt.Errorf("%w: refund event id does not match current generation", ErrTaskUnsafeRecovery)
	}
	if row.PaymentRecordID == 0 {
		return fmt.Errorf("%w: refund has no payment anchor", ErrTaskUnsafeRecovery)
	}
	var payment managedPaymentRow
	if err := tx.Where("id=?", row.PaymentRecordID).Take(&payment).Error; err != nil {
		return fmt.Errorf("%w: refund payment missing", ErrTaskUnsafeRecovery)
	}
	if payment.OrderNo != row.OrderNo || payment.Provider != row.Provider ||
		payment.ProviderTradeNo != row.ProviderTradeNo || payment.QuoteVersion != row.QuoteVersion {
		return fmt.Errorf("%w: refund payment anchor drifted", ErrTaskUnsafeRecovery)
	}
	if payment.Status != paymentStatusRefundPending {
		return fmt.Errorf("%w: payment is not refund_pending", ErrTaskUnsafeRecovery)
	}
	if err := s.verifyProviderRefundAnchor(tx, &row, &order, &payment); err != nil {
		return fmt.Errorf("%w: %v", ErrTaskUnsafeRecovery, err)
	}
	return nil
}

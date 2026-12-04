package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
	mysqldrv "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	messagePending   int8 = 1
	messageDelivered int8 = 2
	messageFailed    int8 = 3
	taskLease             = 30 * time.Second
	taskAction            = 5 * time.Second
	messageWindow         = 24 * time.Hour
)

var ErrTaskConflict = errors.New("mall-order: immutable message/task conflict")
var ErrTaskLeaseLost = errors.New("mall-order: task lease lost")

// Epoch milliseconds intentionally bypass time.Time driver bindings. loc=Local
// affects legacy DATETIME, but must not shift these new durable task instants.
type TaskReceipt struct {
	ID           uint64
	Status       int8
	AttemptCount uint64
	NextRunAt    int64
	LeaseOwner   string
	LeaseUntil   int64
	Generation   uint64
	LastError    string
	CreatedAt    int64 `gorm:"autoCreateTime:false"`
	UpdatedAt    int64 `gorm:"autoUpdateTime:false"`
}
type messageOutboxRow struct {
	TaskReceipt               `gorm:"embedded"`
	EventID, Topic, EventType string
	SchemaVersion             uint32
	AggregateID               string
	AggregateVersion          uint64
	OccurredAtMs              int64
	Payload                   string
	PayloadRaw                []byte
	DeliverAt                 int64
}

func (messageOutboxRow) TableName() string { return "mall_message_outbox" }

// Layout only: isolation/requeue APIs and append-only audit writes belong to Task4.
type failedMessageRow struct {
	ID                uint64
	Source, MessageID string
	Body              []byte
	Status            int8
	Generation        uint64
	LastError         string
	CreatedAt         int64 `gorm:"autoCreateTime:false"`
	UpdatedAt         int64 `gorm:"autoUpdateTime:false"`
}

func (failedMessageRow) TableName() string { return "mall_failed_messages" }

type taskAuditRow struct {
	ID                           uint64
	Source, MessageID            string
	FromGeneration, ToGeneration uint64
	Operator, Reason, Error      string
	CreatedAt                    int64 `gorm:"autoCreateTime:false"`
}

func (taskAuditRow) TableName() string { return "mall_task_audits" }

func taskASCII(s string, max int) bool {
	if len(s) == 0 || len(s) > max || strings.TrimSpace(s) != s {
		return false
	}
	for _, b := range []byte(s) {
		if b < 33 || b > 126 {
			return false
		}
	}
	return true
}

// The passed instant is normalized to UTC milliseconds, without changing
// driver/session timezone. Zero remains reserved for NORMAL message delivery.
func taskInstant(t time.Time) (int64, error) {
	if t.IsZero() || t.UTC().Year() < 1970 || t.UTC().Year() > 9999 || t.UnixMilli() <= 0 {
		return 0, errors.New("mall-order: positive UTC millisecond instant required")
	}
	return t.UnixMilli(), nil
}
func taskLimit(now time.Time, limit int) error {
	if _, err := taskInstant(now); err != nil {
		return err
	}
	if limit < 1 || limit > 100 {
		return errors.New("mall-order: task limit must be 1..100")
	}
	return nil
}
func taskDuplicate(err error) bool {
	var e *mysqldrv.MySQLError
	return errors.As(err, &e) && e.Number == mysqlErrDupEntry
}

// JSON equality is semantic (including exact decimal numbers, not float64).
// Token/exponent bounds are checked BEFORE big.Rat allocates expanded integers.
func jsonSemantic(v string) (any, error) {
	d := json.NewDecoder(strings.NewReader(v))
	d.UseNumber()
	var x any
	if err := d.Decode(&x); err != nil {
		return nil, err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return nil, errors.New("mall-order: trailing JSON")
	}
	var normalize func(any) (any, error)
	normalize = func(v any) (any, error) {
		switch x := v.(type) {
		case json.Number:
			token := string(x)
			if len(token) > 1024 {
				return nil, errors.New("mall-order: JSON number token exceeds 1024 characters")
			}
			if i := strings.IndexAny(token, "eE"); i >= 0 {
				exponent, err := strconv.ParseInt(token[i+1:], 10, 64)
				if err != nil || exponent < -4096 || exponent > 4096 {
					return nil, errors.New("mall-order: JSON exponent exceeds +/-4096")
				}
			}
			r, ok := new(big.Rat).SetString(token)
			if !ok {
				return nil, errors.New("mall-order: invalid exact JSON number")
			}
			return r, nil
		case map[string]any:
			for k, v := range x {
				n, err := normalize(v)
				if err != nil {
					return nil, err
				}
				x[k] = n
			}
		case []any:
			for i, v := range x {
				n, err := normalize(v)
				if err != nil {
					return nil, err
				}
				x[i] = n
			}
		}
		return v, nil
	}
	return normalize(x)
}
func equalPayload(a, b string) bool {
	x, err := jsonSemantic(a)
	if err != nil {
		return false
	}
	y, err := jsonSemantic(b)
	if err != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}
func (s *Store) EnqueueMessageTx(ctx context.Context, tx *gorm.DB, event mallmq.Envelope, topic string, deliverAt time.Time) error {
	if err := event.Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(string(event.Payload)) == "null" {
		return errors.New("mall-order: JSON payload must not be null")
	}
	if _, err := jsonSemantic(string(event.Payload)); err != nil {
		return err
	}
	if !taskASCII(event.EventID, 128) || !taskASCII(event.EventType, 64) || !taskASCII(event.AggregateID, 128) {
		return errors.New("mall-order: invalid bounded ASCII envelope identity")
	}
	var at int64
	switch topic {
	case "mall_order_work_v1", "mall_order_events_v1":
		if !deliverAt.IsZero() {
			return errors.New("mall-order: NORMAL requires zero deliverAt")
		}
	case "mall_order_deadlines_v1":
		var err error
		at, err = taskInstant(deliverAt)
		if err != nil {
			return err
		}
	default:
		return errors.New("mall-order: unsupported ordinary message topic")
	}
	if tx == nil {
		return errors.New("mall-order: transaction required")
	}
	now := time.Now().UnixMilli()
	// Earliest valid epoch millisecond means immediately eligible (not a
	// second zero sentinel). Delayed work becomes eligible at its 24h window.
	next := int64(1)
	if at-messageWindow.Milliseconds() > next {
		next = at - messageWindow.Milliseconds()
	}
	row := messageOutboxRow{TaskReceipt: TaskReceipt{Status: messagePending, NextRunAt: next, CreatedAt: now, UpdatedAt: now}, EventID: event.EventID, Topic: topic, EventType: event.EventType, SchemaVersion: event.SchemaVersion, AggregateID: event.AggregateID, AggregateVersion: event.AggregateVersion, OccurredAtMs: event.OccurredAtMs, Payload: string(event.Payload), PayloadRaw: append([]byte(nil), event.Payload...), DeliverAt: at}
	err := tx.WithContext(ctx).Create(&row).Error
	if !taskDuplicate(err) {
		return err
	}
	var old messageOutboxRow
	if err := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("event_id = ?", event.EventID).First(&old).Error; err != nil {
		return err
	}
	if err := old.validateRaw(); err != nil {
		return err
	}
	if old.EventID != row.EventID || old.Topic != row.Topic || old.EventType != row.EventType || old.SchemaVersion != row.SchemaVersion || old.AggregateID != row.AggregateID || old.AggregateVersion != row.AggregateVersion || old.OccurredAtMs != row.OccurredAtMs || old.DeliverAt != row.DeliverAt || !equalPayload(string(old.PayloadRaw), string(row.PayloadRaw)) {
		return ErrTaskConflict
	}
	return nil
}
func receiptOwner() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// Each short transaction claims only one row. SKIP LOCKED prevents a busy row
// starving other work; no Send/handler runs with SQL locks held.
func (s *Store) claimTask(ctx context.Context, table string, now int64, extra string, args []any, dest any) (*TaskReceipt, error) {
	owner, err := receiptOwner()
	if err != nil {
		return nil, err
	}
	var receipt *TaskReceipt
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		q := tx.Table(table).Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).Where("status = ? AND next_run_at <= ? AND lease_until <= ?", messagePending, now, now)
		if extra != "" {
			q = q.Where(extra, args...)
		}
		err := q.Order("next_run_at, id").Take(dest).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		switch row := dest.(type) {
		case *messageOutboxRow:
			receipt = &row.TaskReceipt
		case *deadlineRow:
			receipt = &row.TaskReceipt
		default:
			return errors.New("invalid task model")
		}
		if receipt.Generation == ^uint64(0) || receipt.AttemptCount == ^uint64(0) {
			return errors.New("mall-order: task counter overflow")
		}
		receipt.Generation++
		receipt.AttemptCount++
		receipt.LeaseOwner = owner
		receipt.LeaseUntil = now + taskLease.Milliseconds()
		result := tx.Table(table).Where("id = ? AND status = ? AND generation = ? AND lease_until <= ?", receipt.ID, messagePending, receipt.Generation-1, now).Updates(map[string]any{"generation": receipt.Generation, "attempt_count": receipt.AttemptCount, "lease_owner": owner, "lease_until": receipt.LeaseUntil, "updated_at": now})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrTaskLeaseLost
		}
		return nil
	})
	return receipt, err
}
func retryDelay(attempt uint64) int64 {
	if attempt > 8 {
		attempt = 8
	}
	if attempt == 0 {
		attempt = 1
	}
	return int64(1<<(attempt-1)) * 1000
}
func taskError(err error) string {
	if err == nil {
		return ""
	}
	v := []rune(err.Error())
	if len(v) > 512 {
		v = v[:512]
	}
	return string(v)
}
func (s *Store) finishTask(ctx context.Context, table string, r TaskReceipt, now int64, actionErr error) error {
	status := messageDelivered
	next := now
	if actionErr != nil {
		status = messagePending
		next += retryDelay(r.AttemptCount)
	}
	result := s.db.WithContext(ctx).Table(table).Where("id = ? AND status = ? AND lease_owner = ? AND generation = ? AND lease_until > ?", r.ID, messagePending, r.LeaseOwner, r.Generation, now).Updates(map[string]any{"status": status, "next_run_at": next, "lease_owner": "", "lease_until": 0, "last_error": taskError(actionErr), "updated_at": now})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrTaskLeaseLost
	}
	return nil
}

// Explicit renewal fences the current receipt; an expired/old generation cannot
// resurrect its lease. Current public actions are bounded to 5s, not long jobs.
func (s *Store) renewTaskLease(ctx context.Context, table string, r TaskReceipt, now int64) error {
	if table != "mall_message_outbox" && table != "mall_deadline_tasks" {
		return errors.New("invalid task table")
	}
	result := s.db.WithContext(ctx).Table(table).Where("id = ? AND status = ? AND lease_owner = ? AND generation = ? AND lease_until > ?", r.ID, messagePending, r.LeaseOwner, r.Generation, now).Updates(map[string]any{"lease_until": now + taskLease.Milliseconds(), "updated_at": now})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrTaskLeaseLost
	}
	return nil
}
func (r messageOutboxRow) validateRaw() error {
	if len(r.PayloadRaw) == 0 || strings.TrimSpace(string(r.PayloadRaw)) == "null" {
		return errors.New("mall-order: missing/invalid authoritative payload_raw")
	}
	if _, err := jsonSemantic(string(r.PayloadRaw)); err != nil {
		return fmt.Errorf("mall-order: invalid authoritative payload_raw: %w", err)
	}
	return r.envelope().Validate()
}
func (r messageOutboxRow) envelope() mallmq.Envelope {
	return mallmq.Envelope{EventID: r.EventID, EventType: r.EventType, SchemaVersion: r.SchemaVersion, AggregateID: r.AggregateID, AggregateVersion: r.AggregateVersion, OccurredAtMs: r.OccurredAtMs, Payload: json.RawMessage(r.PayloadRaw)}
}

// At-least-once: even successful Send can be repeated after a crash/mark failure.
// Same EventID is retained; publisher and handlers must use business idempotency.
func (s *Store) RelayMessages(ctx context.Context, publisher mallmq.Publisher, now time.Time, limit int) error {
	if err := taskLimit(now, limit); err != nil {
		return err
	}
	if publisher == nil {
		return errors.New("mall-order: publisher required")
	}
	start := time.Now()
	clock := func() int64 { return now.UnixMilli() + time.Since(start).Milliseconds() }
	var failures []error
	for i := 0; i < limit; i++ {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		callCtx, cancel := context.WithTimeout(ctx, taskAction)
		var row messageOutboxRow
		n := clock()
		// Shared outbox rows belonging to seckill/promotions remain untouched until
		// their owning relay is implemented. Filter before claim, not after leasing;
		// foreign low IDs must never consume the bounded ordinary scan budget.
		r, err := s.claimTask(callCtx, "mall_message_outbox", n, "deliver_at <= ? AND topic IN ?", []any{n + messageWindow.Milliseconds(), []string{"mall_order_work_v1", "mall_order_deadlines_v1", "mall_order_events_v1"}}, &row)
		if err != nil {
			cancel()
			return errors.Join(append(failures, err)...)
		}
		if r == nil {
			cancel()
			break
		}
		topic := row.Topic
		at := time.Time{}
		if row.DeliverAt > 0 {
			if row.DeliverAt <= clock() {
				topic = "mall_order_work_v1"
			} else {
				at = time.UnixMilli(row.DeliverAt).UTC()
			}
		}
		sendErr := row.validateRaw()
		if sendErr == nil {
			sendErr = publisher.Publish(callCtx, topic, row.envelope(), at)
		}
		if sendErr == nil {
			sendErr = callCtx.Err()
		}
		cancel()
		// Poison is a definite pre-send validation failure: durably isolate the
		// unmodified raw bytes BEFORE acknowledging the row failed. A send error
		// (possibly accepted by the broker) stays a retryable unknown.
		poison := sendErr != nil && row.validateRaw() != nil
		markCtx, markCancel := context.WithTimeout(ctx, taskAction)
		if poison {
			err = s.failMessage(markCtx, *r, row, sendErr)
		} else {
			err = s.finishTask(markCtx, "mall_message_outbox", *r, clock(), sendErr)
		}
		markCancel()
		if err != nil {
			failures = append(failures, fmt.Errorf("mark message: %w", err))
		}
		if sendErr != nil {
			failures = append(failures, fmt.Errorf("publish message: %w", sendErr))
		}
	}
	return errors.Join(failures...)
}

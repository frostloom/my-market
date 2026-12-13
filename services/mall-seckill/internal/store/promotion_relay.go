package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	promotionLease   = 30 * time.Second
	promotionAction  = 5 * time.Second
	promotionLimit   = 100
	promotionRetries = 8
)

var (
	// ErrPromotionEnvelope rejects a promotion.prepare delivery whose envelope does
	// not match its frozen intent. It is a deterministic malformed message.
	ErrPromotionEnvelope = errors.New("seckill promotion: prepare envelope does not match durable intent")
)

// promotionOutboxRow is the shared mall_message_outbox row viewed through the
// Task2 task fields (owner/generation/lease) without importing the order service.
type promotionOutboxRow struct {
	ID                                          uint64
	EventID, Topic, EventType                   string
	SchemaVersion                               uint32
	AggregateID                                 string
	AggregateVersion                            uint64
	OccurredAtMs                                int64
	PayloadRaw                                  []byte
	DeliverAt                                   int64
	Status                                      int8
	AttemptCount, Generation                    uint64
	LeaseOwner                                  string
	LeaseUntil, NextRunAt, CreatedAt, UpdatedAt int64
	LastError                                   string
}

func (promotionOutboxRow) TableName() string { return "mall_message_outbox" }

func promotionOwner() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func promotionError(err error) string {
	if err == nil {
		return ""
	}
	v := []rune(err.Error())
	if len(v) > 512 {
		v = v[:512]
	}
	return string(v)
}

func promotionBackoff(attempt uint64) int64 {
	if attempt > promotionRetries {
		attempt = promotionRetries
	}
	if attempt == 0 {
		attempt = 1
	}
	return int64(1<<(attempt-1)) * 1000
}

// claimPromotionIntent claims at most one due Go→Trade promotion lifecycle row
// for one bounded action. Only the two owned NORMAL event types are eligible:
// other topics/types are filtered BEFORE leasing so foreign low IDs never
// consume this relay's bounded budget.
func (s *Store) claimPromotionIntent(ctx context.Context, now int64) (*promotionOutboxRow, error) {
	owner, err := promotionOwner()
	if err != nil {
		return nil, err
	}
	var claimed *promotionOutboxRow
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row promotionOutboxRow
		err := tx.Table("mall_message_outbox").
			Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			Where("status=1 AND next_run_at<=? AND lease_until<=? AND deliver_at=0 AND topic=? AND event_type IN ?",
				now, now, seckill.PromotionTopic, []string{seckill.PromotionPrepareEventType, seckill.CampaignEndRequestedType}).
			Order("next_run_at, id").Take(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if row.Generation == ^uint64(0) || row.AttemptCount == ^uint64(0) {
			return errors.New("seckill promotion: counter overflow")
		}
		next := row.Generation + 1
		attempt := row.AttemptCount + 1
		result := tx.Table("mall_message_outbox").
			Where("id=? AND status=1 AND generation=? AND lease_until<=?", row.ID, row.Generation, now).
			Updates(map[string]any{"generation": next, "attempt_count": attempt, "lease_owner": owner, "lease_until": now + promotionLease.Milliseconds(), "updated_at": now})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrOutboxState
		}
		row.Generation, row.AttemptCount, row.LeaseOwner, row.LeaseUntil = next, attempt, owner, now+promotionLease.Milliseconds()
		claimed = &row
		return nil
	})
	return claimed, err
}

func (s *Store) finishPromotion(ctx context.Context, row promotionOutboxRow, now int64, actionErr error) error {
	status := int8(2)
	next := now
	if actionErr != nil {
		status = 1
		next = now + promotionBackoff(row.AttemptCount)
	}
	result := s.db.WithContext(ctx).Table("mall_message_outbox").
		Where("id=? AND status=1 AND lease_owner=? AND generation=? AND lease_until>?", row.ID, row.LeaseOwner, row.Generation, now).
		Updates(map[string]any{"status": status, "next_run_at": next, "lease_owner": "", "lease_until": 0, "last_error": promotionError(actionErr), "updated_at": now})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrOutboxState
	}
	return nil
}

// failPromotion quarantines a deterministic malformed intent immediately, without
// reviving a done row or overwriting a concurrent claim.
func (s *Store) failPromotion(ctx context.Context, row promotionOutboxRow, cause error) error {
	result := s.db.WithContext(ctx).Table("mall_message_outbox").
		Where("id=? AND status=1 AND lease_owner=? AND generation=?", row.ID, row.LeaseOwner, row.Generation).
		Updates(map[string]any{"status": 3, "lease_owner": "", "lease_until": 0, "last_error": promotionError(cause), "updated_at": time.Now().UnixMilli()})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrOutboxState
	}
	return nil
}

// RelayPromotionIntents publishes up to limit due promotion.prepare or campaign
// end intents. The raw payload is authoritative; the envelope identity/version
// must match the frozen row. A send error leaves the row retryable
// (at-least-once); a malformed row is quarantined durably. Other services' rows
// are never touched.
func (s *Store) RelayPromotionIntents(ctx context.Context, publisher mallmq.Publisher, now time.Time, limit int) error {
	if limit < 1 || limit > promotionLimit {
		return errors.New("seckill promotion: relay limit must be 1..100")
	}
	if now.IsZero() || now.UnixMilli() <= 0 {
		return errors.New("seckill promotion: relay requires a positive timestamp")
	}
	if publisher == nil {
		return errors.New("seckill promotion: publisher required")
	}
	start := time.Now()
	clock := func() int64 { return now.UnixMilli() + time.Since(start).Milliseconds() }
	var failures []error
	for i := 0; i < limit; i++ {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		callCtx, cancel := context.WithTimeout(ctx, promotionAction)
		row, err := s.claimPromotionIntent(callCtx, clock())
		if err != nil {
			cancel()
			return errors.Join(append(failures, err)...)
		}
		if row == nil {
			cancel()
			break
		}
		sendErr := validatePromotionRow(*row)
		if sendErr == nil {
			env := mallmq.Envelope{EventID: row.EventID, EventType: row.EventType, SchemaVersion: row.SchemaVersion, AggregateID: row.AggregateID, AggregateVersion: row.AggregateVersion, OccurredAtMs: row.OccurredAtMs, Payload: json.RawMessage(row.PayloadRaw)}
			sendErr = publisher.Publish(callCtx, row.Topic, env, time.Time{})
		}
		if sendErr == nil {
			sendErr = callCtx.Err()
		}
		cancel()
		markCtx, markCancel := context.WithTimeout(ctx, promotionAction)
		poison := sendErr != nil && validatePromotionRow(*row) != nil
		if poison {
			err = s.failPromotion(markCtx, *row, sendErr)
		} else {
			err = s.finishPromotion(markCtx, *row, clock(), sendErr)
		}
		markCancel()
		if err != nil {
			failures = append(failures, fmt.Errorf("mark promotion intent %d: %w", row.ID, err))
		}
		if sendErr != nil {
			failures = append(failures, fmt.Errorf("publish promotion intent %d: %w", row.ID, sendErr))
		}
	}
	return errors.Join(failures...)
}

// validatePromotionRow checks the frozen envelope identity and raw payload.
func validatePromotionRow(row promotionOutboxRow) error {
	if row.Topic != seckill.PromotionTopic || row.DeliverAt != 0 || row.AggregateVersion == 0 {
		return fmt.Errorf("%w: row identity", ErrPromotionEnvelope)
	}
	if len(row.PayloadRaw) == 0 || strings.TrimSpace(string(row.PayloadRaw)) == "null" || !json.Valid(row.PayloadRaw) {
		return fmt.Errorf("%w: payload raw", ErrPromotionEnvelope)
	}
	switch row.EventType {
	case seckill.PromotionPrepareEventType:
		if row.SchemaVersion != 1 {
			return fmt.Errorf("%w: prepare schema", ErrPromotionEnvelope)
		}
		var p PreparePayload
		if err := json.Unmarshal(row.PayloadRaw, &p); err != nil {
			return fmt.Errorf("%w: payload: %v", ErrPromotionEnvelope, err)
		}
		if p.ActivityID == 0 || strconv.FormatUint(p.ActivityID, 10) != row.AggregateID || p.PromotionVersion != row.AggregateVersion || row.EventID != prepareIntentID(p.ActivityID, p.PromotionVersion) {
			return fmt.Errorf("%w: prepare aggregate identity", ErrPromotionEnvelope)
		}
	case seckill.CampaignEndRequestedType:
		if row.SchemaVersion != 2 {
			return fmt.Errorf("%w: campaign-end schema", ErrPromotionEnvelope)
		}
		var p CampaignEndPayload
		if err := json.Unmarshal(row.PayloadRaw, &p); err != nil {
			return fmt.Errorf("%w: campaign-end payload: %v", ErrPromotionEnvelope, err)
		}
		expectedID := fmt.Sprintf("%s:%d:%d", seckill.CampaignEndRequestedType, p.ActivityID, p.PromotionVersion)
		if p.ActivityID == 0 || p.AllocationID == 0 || p.PromotionVersion != row.AggregateVersion ||
			strconv.FormatUint(p.ActivityID, 10) != row.AggregateID || row.EventID != expectedID {
			return fmt.Errorf("%w: campaign-end aggregate identity", ErrPromotionEnvelope)
		}
	default:
		return fmt.Errorf("%w: unsupported event type", ErrPromotionEnvelope)
	}
	return nil
}

// HandlePromotionPrepare validates a delivered promotion.prepare envelope against
// the frozen intent, then applies the same Prepare core. A dependency error must
// remain unacknowledged; a malformed/foreign message is a deterministic error the
// caller durably isolates before ACK.
func (s *Store) HandlePromotionPrepare(ctx context.Context, env mallmq.Envelope) error {
	if env.EventType != seckill.PromotionPrepareEventType || env.SchemaVersion != 1 || env.AggregateVersion == 0 || env.OccurredAtMs <= 0 {
		return fmt.Errorf("%w: envelope identity", ErrPromotionEnvelope)
	}
	var p PreparePayload
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		return fmt.Errorf("%w: payload: %v", ErrPromotionEnvelope, err)
	}
	return s.handlePromotionPrepare(ctx, env, p)
}

// handlePromotionPrepare matches the delivered envelope against the frozen SQL
// intent (raw payload, event/aggregate identity, schema/version) and then runs
// PreparePromotion. A dependency error propagates unacknowledged.
func (s *Store) handlePromotionPrepare(ctx context.Context, env mallmq.Envelope, p PreparePayload) error {
	if p.ActivityID == 0 || p.PromotionVersion == 0 {
		return fmt.Errorf("%w: payload identity", ErrPromotionEnvelope)
	}
	intent, found, err := loadPrepareIntent(ctx, s.db, p.ActivityID, p.PromotionVersion, false)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: no durable intent for activity %d version %d", ErrPromotionEnvelope, p.ActivityID, p.PromotionVersion)
	}
	if string(env.Payload) != intent.PayloadRaw || env.EventID != prepareIntentID(p.ActivityID, p.PromotionVersion) || env.EventType != intent.EventType || env.AggregateID != intent.Aggregate || env.SchemaVersion != intent.Schema || env.AggregateVersion != intent.Version {
		return fmt.Errorf("%w: envelope does not match frozen intent", ErrPromotionEnvelope)
	}
	return s.PreparePromotion(ctx, p.ActivityID)
}

// IsPromotionMalformed reports a deterministic, non-retryable promotion message
// that the broker adapter must durably isolate before ACK: a malformed envelope
// or a durable-state rejection (stopped/foreign version, snapshot drift, missing
// intent). Dependency, context and recovery-blocked errors are NOT classified
// here and stay unacknowledged for redelivery after repair.
func IsPromotionMalformed(err error) bool {
	return errors.Is(err, ErrPromotionEnvelope) || errors.Is(err, ErrPromotionRejected)
}

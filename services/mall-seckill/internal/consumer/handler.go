package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/redis/go-redis/v9"
	"github.com/segmentio/kafka-go"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

type Stats struct {
	Persisted            uint64 `json:"persisted"`
	AlreadyPersisted     uint64 `json:"already_persisted"`
	Conflicts            uint64 `json:"conflicts"`
	Poison               uint64 `json:"poison"`
	Quarantined          uint64 `json:"quarantined"`
	StockAnomalies       uint64 `json:"stock_anomalies"`
	PendingCleanupErrors uint64 `json:"pending_cleanup_errors"`
	ProcessingErrors     uint64 `json:"processing_errors"`
	CommitErrors         uint64 `json:"commit_errors"`
	OutboxErrors         uint64 `json:"outbox_errors"`
}
type Handler struct {
	// Incremental SCAN/HSCAN state bounds republish work without retaining keyspace.
	republishMu sync.Mutex
	pendingScan uint64
	pendingKeys []string
	pendingHash uint64
	st          *store.Store
	rdb         redis.Cmdable
	log         *slog.Logger
	releases    seckill.ReleaseRequestPublisher
	// managedClock returns the current instant for managed create leases/backoff.
	// nil means time.Now; tests inject a deterministic fake clock.
	managedClock func() time.Time
	// managedDeadline is set at startup when the natural-deadline worker is on;
	// the NORMAL receiver then fetches one delivery at a time.
	managedDeadline                                                                                                        bool
	persisted, already, conflicts, poison, quarantined, stock, pendingErrors, processingErrors, commitErrors, outboxErrors atomic.Uint64
}

func NewHandler(st *store.Store, rdb redis.Cmdable, log *slog.Logger) *Handler {
	if log == nil {
		log = slog.Default()
	}
	return &Handler{st: st, rdb: rdb, log: log}
}

// SetReleaseRequestPublisher installs the managed compensation → Trade release
// command. A managed compensation without it stays pending instead of returning
// only the local unit while Trade still holds the allocation.
func (h *Handler) SetReleaseRequestPublisher(publisher seckill.ReleaseRequestPublisher) {
	h.releases = publisher
}

// SetManagedClock injects the managed create-clock (nil restores time.Now). It is
// a startup/test-only seam; production leaves it unset.
func (h *Handler) SetManagedClock(clock func() time.Time) { h.managedClock = clock }

// SetManagedDeadlineWorker records the explicit natural-deadline deployment
// switch. When on, the NORMAL receiver fetches one delivery at a time so a
// past-due deadline wake cannot share a 30s lease with a batch.
func (h *Handler) SetManagedDeadlineWorker(enabled bool) { h.managedDeadline = enabled }

// now returns a fresh business instant for one managed item; the clock advances
// per call so late items never inherit an already-expired lease/backoff.
func (h *Handler) now() time.Time {
	if h.managedClock != nil {
		return h.managedClock()
	}
	return time.Now()
}
func (h *Handler) Stats() Stats {
	return Stats{Persisted: h.persisted.Load(), AlreadyPersisted: h.already.Load(), Conflicts: h.conflicts.Load(), Poison: h.poison.Load(), Quarantined: h.quarantined.Load(), StockAnomalies: h.stock.Load(), PendingCleanupErrors: h.pendingErrors.Load(), ProcessingErrors: h.processingErrors.Load(), CommitErrors: h.commitErrors.Load(), OutboxErrors: h.outboxErrors.Load()}
}

// Legacy Kafka retains its intentional-commit structured-log audit semantics.
func (h *Handler) quarantine(msg kafka.Message, category string, cause error) {
	h.quarantined.Add(1)
	h.log.Error("seckill event quarantined", "category", category, "topic", msg.Topic, "partition", msg.Partition, "offset", msg.Offset, "payload", string(msg.Value), "error", cause)
}
func (h *Handler) Handle(ctx context.Context, msg kafka.Message) error {
	ev, err := store.DecodeOrderEvent(msg.Value)
	if err != nil && errors.Is(err, seckill.ErrPolicyNotReady) {
		// The typed event could not be decoded because its policy2 window is absent.
		// A foreign transport (transport2 on the legacy Kafka channel) is still a
		// deterministic wrong-channel record: audit and commit without persisting.
		if transport, ok := rawTransportVersion(msg.Value); ok && transport != seckill.TransportKafka {
			h.quarantine(msg, "transport_mismatch", errors.New("legacy Kafka adapter rejects transport2"))
			return nil
		}
		return err
	}
	if err == nil && ev.TransportVersion != seckill.TransportKafka {
		// Deterministic wrong-channel records retain legacy audit-before-commit
		// semantics; never persist, clean pending, or republish them to RocketMQ.
		h.quarantine(msg, "transport_mismatch", errors.New("legacy Kafka adapter rejects transport2"))
		return nil
	}
	err = h.HandleEvent(ctx, msg.Value)
	var isolated *isolationError
	if errors.As(err, &isolated) {
		h.quarantine(msg, isolated.category, isolated.cause)
		return nil
	}
	return err
}

// rawTransportVersion reads only the transport_version field from a raw payload
// so the wrong-channel check survives a typed-decode failure.
func rawTransportVersion(raw []byte) (uint32, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return 0, false
	}
	value, ok := fields["transport_version"]
	if !ok || string(value) == "null" {
		return 0, false
	}
	var transport uint32
	if err := json.Unmarshal(value, &transport); err != nil {
		return 0, false
	}
	return transport, true
}

type isolationError struct {
	category string
	cause    error
}

func (e *isolationError) Error() string { return e.category + ": " + e.cause.Error() }
func (e *isolationError) Unwrap() error { return e.cause }

// HandleEvent is the sole persistence path. Only deterministic malformed/conflict
// errors carry an isolation classification; dependencies and policy2 remain retryable.
func (h *Handler) HandleEvent(ctx context.Context, raw []byte) error {
	ev, err := store.DecodeOrderEvent(raw)
	if err != nil {
		if errors.Is(err, seckill.ErrPolicyNotReady) {
			// A policy2 source missing its frozen window is retryable, not poison.
			return err
		}
		h.poison.Add(1)
		return &isolationError{"poison", err}
	}
	if ev.PolicyVersion == seckill.PolicyPromotionDeadline {
		return h.handleManagedEvent(ctx, ev)
	}
	result, err := h.st.PersistOrder(ctx, ev)
	switch {
	case errors.Is(err, store.ErrInvalidEvent):
		h.poison.Add(1)
		return &isolationError{"poison", err}
	case errors.Is(err, store.ErrStockCeiling):
		h.stock.Add(1)
		return &isolationError{"stock_ceiling", err}
	case errors.Is(err, store.ErrVoucherConflict), errors.Is(err, store.ErrOutboxPayloadConflict):
		h.conflicts.Add(1)
		return &isolationError{"voucher_conflict", err}
	case err != nil:
		h.processingErrors.Add(1)
		return err
	}
	switch result {
	case store.BuyerConflict:
		h.conflicts.Add(1)
		return &isolationError{"buyer_conflict", errors.New("activity/tenant already owns another ticket")}
	case store.Persisted:
		h.persisted.Add(1)
	case store.AlreadyPersisted:
		h.already.Add(1)
	default:
		return errors.New("seckill persist returned unknown result")
	}
	// SQL commit is durable. Cleanup failure is recoverable, never a stock release.
	if err := h.clearPersistedPending(ctx, ev); err != nil {
		h.pendingErrors.Add(1)
		h.log.Error("seckill pending cleanup failed", "category", "pending_cleanup", "voucher", ev.Voucher, "activity_id", ev.ActivityID, "error", err)
	}
	return nil
}

// handleManagedEvent routes an accepted policy2 source to PersistManagedOrder.
// The managed task switch defaults off and remains a retryable not-ready state:
// the accepted source stays visible and is never downgraded to the legacy path.
func (h *Handler) handleManagedEvent(ctx context.Context, ev seckill.OrderEvent) error {
	if !h.st.ManagedTasksEnabled() {
		return seckill.ErrPolicyNotReady
	}
	result, err := h.st.PersistManagedOrder(ctx, ev)
	switch {
	case errors.Is(err, store.ErrManagedDisabled):
		return seckill.ErrPolicyNotReady
	case errors.Is(err, store.ErrInvalidEvent):
		h.poison.Add(1)
		return &isolationError{"poison", err}
	case errors.Is(err, store.ErrStockCeiling):
		h.stock.Add(1)
		return &isolationError{"stock_ceiling", err}
	case errors.Is(err, store.ErrVoucherConflict), errors.Is(err, store.ErrOutboxPayloadConflict):
		h.conflicts.Add(1)
		return &isolationError{"voucher_conflict", err}
	case errors.Is(err, store.ErrManagedPayloadConflict):
		h.conflicts.Add(1)
		return &isolationError{"managed_payload_conflict", err}
	case err != nil:
		// Not-ready/dependency/context/state4 stay unacknowledged for redelivery.
		h.processingErrors.Add(1)
		return err
	}
	switch result {
	case store.BuyerConflict:
		h.conflicts.Add(1)
		return &isolationError{"buyer_conflict", errors.New("activity/tenant already owns another ticket")}
	case store.Persisted:
		h.persisted.Add(1)
	case store.AlreadyPersisted:
		h.already.Add(1)
	default:
		return errors.New("seckill managed persist returned unknown result")
	}
	if err := h.clearPersistedPending(ctx, ev); err != nil {
		h.pendingErrors.Add(1)
		h.log.Error("seckill pending cleanup failed", "category", "pending_cleanup", "voucher", ev.Voucher, "activity_id", ev.ActivityID, "error", err)
	}
	return nil
}

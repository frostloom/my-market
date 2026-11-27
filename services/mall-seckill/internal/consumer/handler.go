package consumer

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/redis/go-redis/v9"
	"github.com/segmentio/kafka-go"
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
	republishMu                                                                                                            sync.Mutex
	pendingScan                                                                                                            uint64
	pendingKeys                                                                                                            []string
	pendingHash                                                                                                            uint64
	st                                                                                                                     *store.Store
	rdb                                                                                                                    redis.Cmdable
	log                                                                                                                    *slog.Logger
	persisted, already, conflicts, poison, quarantined, stock, pendingErrors, processingErrors, commitErrors, outboxErrors atomic.Uint64
}

func NewHandler(st *store.Store, rdb redis.Cmdable, log *slog.Logger) *Handler {
	if log == nil {
		log = slog.Default()
	}
	return &Handler{st: st, rdb: rdb, log: log}
}
func (h *Handler) Stats() Stats {
	return Stats{Persisted: h.persisted.Load(), AlreadyPersisted: h.already.Load(), Conflicts: h.conflicts.Load(), Poison: h.poison.Load(), Quarantined: h.quarantined.Load(), StockAnomalies: h.stock.Load(), PendingCleanupErrors: h.pendingErrors.Load(), ProcessingErrors: h.processingErrors.Load(), CommitErrors: h.commitErrors.Load(), OutboxErrors: h.outboxErrors.Load()}
}

// quarantine is an intentional-commit audit: complete original payload and Kafka
// coordinates are emitted as structured JSON before returning success. Operations
// must retain these logs for reconciliation; neither pending nor stock is changed.
func (h *Handler) quarantine(msg kafka.Message, category string, cause error) {
	h.quarantined.Add(1)
	h.log.Error("seckill event quarantined", "category", category, "topic", msg.Topic, "partition", msg.Partition, "offset", msg.Offset, "payload", string(msg.Value), "error", cause)
}
func (h *Handler) Handle(ctx context.Context, msg kafka.Message) error {
	ev, err := store.DecodeOrderEvent(msg.Value)
	if err != nil {
		h.poison.Add(1)
		h.quarantine(msg, "poison", err)
		return nil
	}
	result, err := h.st.PersistOrder(ctx, ev)
	switch {
	case errors.Is(err, store.ErrInvalidEvent):
		h.poison.Add(1)
		h.quarantine(msg, "poison", err)
		return nil
	case errors.Is(err, store.ErrStockCeiling):
		h.stock.Add(1)
		h.quarantine(msg, "stock_ceiling", err)
		return nil
	case errors.Is(err, store.ErrVoucherConflict), errors.Is(err, store.ErrOutboxPayloadConflict):
		h.conflicts.Add(1)
		h.quarantine(msg, "voucher_conflict", err)
		return nil
	case err != nil:
		h.processingErrors.Add(1)
		h.log.Error("seckill persist failed", "voucher", ev.Voucher, "error", err)
		return err
	}
	switch result {
	case store.BuyerConflict:
		h.conflicts.Add(1)
		h.quarantine(msg, "buyer_conflict", errors.New("activity/tenant already owns another ticket"))
		return nil
	case store.Persisted:
		h.persisted.Add(1)
	case store.AlreadyPersisted:
		h.already.Add(1)
	default:
		return errors.New("seckill persist returned unknown result")
	}
	// The SQL transaction has committed durably. HDEL failure is recoverable and
	// observable, but must not hold this offset forever or release uncertain stock.
	if err := h.clearPersistedPending(ctx, ev); err != nil {
		h.pendingErrors.Add(1)
		h.log.Error("seckill pending cleanup failed", "category", "pending_cleanup", "voucher", ev.Voucher, "activity_id", ev.ActivityID, "error", err)
	}
	return nil
}

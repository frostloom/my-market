package consumer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/segmentio/kafka-go"
)

type Fetcher interface {
	FetchMessage(context.Context) (kafka.Message, error)
	CommitMessages(context.Context, ...kafka.Message) error
}

func waitRetry(ctx context.Context) error {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Run holds the SAME fetched message through processing and commit retries.
// kafka-go advances its fetch position even without commits; fetching again after
// failure would allow a later commit to skip the failed offset. No prefetch here.
func (h *Handler) Run(ctx context.Context, f Fetcher) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		msg, err := f.FetchMessage(ctx)
		if err != nil {
			return err
		}
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := h.Handle(ctx, msg); err == nil {
				break
			}
			if err := waitRetry(ctx); err != nil {
				return err
			}
		}
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := f.CommitMessages(ctx, msg); err == nil {
				break
			} else {
				h.commitErrors.Add(1)
				h.log.Error("seckill commit failed", "topic", msg.Topic, "partition", msg.Partition, "offset", msg.Offset, "error", err)
			}
			if err := waitRetry(ctx); err != nil {
				return err
			}
		}
	}
}

// ProcessOutbox is one deterministic pass over create-order intents only. Remote
// creation is idempotent, and every local done/backoff/failure transition is guarded.
// Reservation age never decides expiry: mall-order CreatedAt+15min is authority.
func (h *Handler) ProcessOutbox(ctx context.Context, orders store.OrderStateClient, now time.Time) error {
	rows, err := h.st.PullOutbox(ctx, store.OutboxCreateOrder, now, 100)
	if err != nil {
		h.outboxErrors.Add(1)
		return fmt.Errorf("pull create outbox: %w", err)
	}
	var result error
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		ev, err := store.DecodeOrderEvent(row.Payload)
		if err == nil && ev.Voucher != row.VoucherNo {
			err = errors.New("outbox voucher does not match payload")
		}
		if err != nil {
			h.quarantined.Add(1)
			h.outboxErrors.Add(1)
			h.log.Error("seckill outbox quarantined", "category", "outbox_payload", "id", row.ID, "payload", string(row.Payload), "error", err)
			markErr := h.st.FailOutbox(ctx, row, err)
			result = errors.Join(result, fmt.Errorf("outbox %d: %w", row.ID, errors.Join(err, markErr)))
			continue
		}
		rpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		reply, rpcErr := orders.CreateSeckillOrder(rpcCtx, &mallv1.CreateSeckillOrderReq{TenantId: ev.TenantID, Voucher: ev.Voucher, GoodsId: ev.GoodsID, PriceCent: ev.PriceCent, FaceValueCent: ev.FaceCent, BonusCent: ev.BonusCent, ItemType: int32(ev.ItemType)})
		cancel()
		if rpcErr == nil && (reply == nil || reply.GetOrderNo() != ev.Voucher) {
			rpcErr = errors.New("authority returned empty or mismatched order")
		}
		if rpcErr != nil {
			err = errors.Join(rpcErr, h.st.BackoffOutbox(ctx, row, rpcErr))
		} else {
			err = h.st.MarkOutboxDone(ctx, row.ID)
		}
		if err != nil {
			h.outboxErrors.Add(1)
			h.log.Error("seckill outbox processing failed", "id", row.ID, "voucher", row.VoucherNo, "error", err)
			result = errors.Join(result, fmt.Errorf("outbox %d: %w", row.ID, err))
		}
	}
	return result
}
func (h *Handler) RunOutboxLoop(ctx context.Context, orders store.OrderStateClient, interval time.Duration) {
	if interval <= 0 {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return
		}
		if err := h.ProcessOutbox(ctx, orders, time.Now()); err != nil {
			h.log.Error("seckill outbox pass failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

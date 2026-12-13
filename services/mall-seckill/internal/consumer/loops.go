package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/redis/go-redis/v9"

	"github.com/frostloom/my-market/gen/go/commerce"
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
	if store.NilClient(orders) {
		return errors.New("seckill outbox: order client required")
	}
	rows, err := h.st.PullOutbox(ctx, store.OutboxCreateOrder, now, 100)
	if err != nil {
		h.outboxErrors.Add(1)
		return fmt.Errorf("pull create outbox: %w", err)
	}
	var result error
	for _, candidate := range rows {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		var actionErr error
		transactionErr := h.st.WithPendingOutbox(ctx, candidate, now, func(ctx context.Context, st *store.Store, row store.OutboxRow) error {
			ev, err := store.DecodeOrderEvent(row.Payload)
			if err == nil && ev.Voucher != row.VoucherNo {
				err = errors.New("outbox voucher does not match payload")
			}
			if err != nil && errors.Is(err, seckill.ErrPolicyNotReady) {
				// A policy2 source missing its frozen window stays a typed pending
				// deferral; it is never quarantined as a bad raw.
				actionErr = err
				return st.DeferCreateIntentNotReady(ctx, row, now, err)
			}
			if err != nil {
				h.quarantined.Add(1)
				h.log.Error("seckill outbox quarantined", "category", "outbox_payload", "id", row.ID, "payload", string(row.Payload), "error", err)
				actionErr = err
				return st.FailOutbox(ctx, row, err)
			}
			if ev.PolicyVersion == seckill.PolicyPromotionDeadline {
				actionErr = seckill.ErrPolicyNotReady
				// Commit a bounded pending deferral, then surface not-ready outside
				// the transaction. No legacy RPC or dependency retry budget spent.
				return st.DeferCreateIntentNotReady(ctx, row, now, actionErr)
			}
			rpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			reply, rpcErr := orders.CreateSeckillOrder(rpcCtx, &mallv1.CreateSeckillOrderReq{TenantId: ev.TenantID, Voucher: ev.Voucher, GoodsId: ev.GoodsID, PriceCent: ev.PriceCent, FaceValueCent: ev.FaceCent, BonusCent: ev.BonusCent, ItemType: int32(ev.ItemType)})
			cancel()
			if rpcErr == nil && (reply == nil || reply.GetOrderNo() != ev.Voucher) {
				rpcErr = errors.New("authority returned empty or mismatched order")
			}
			if rpcErr != nil {
				actionErr = rpcErr
				return st.BackoffOutbox(ctx, row, rpcErr)
			}
			return st.MarkOutboxDone(ctx, row.ID)
		})
		if err := errors.Join(actionErr, transactionErr); err != nil {
			h.outboxErrors.Add(1)
			h.log.Error("seckill outbox processing failed", "id", candidate.ID, "voucher", candidate.VoucherNo, "error", err)
			result = errors.Join(result, fmt.Errorf("outbox %d: %w", candidate.ID, err))
		}
	}
	return result
}

var errInvalidRestock = errors.New("seckill restock: invalid payload or authorization")

// decodeRestock validates numeric fields and ties the durable intent back to the
// timeout ticket before Redis is touched. Only corruption spends the retry budget;
// operational GetTicket errors propagate unchanged for recovery next pass.
func (h *Handler) decodeRestock(ctx context.Context, row store.OutboxRow) (store.RestockIntent, error) {
	return decodeRestock(ctx, h.st, row)
}

func decodeRestock(ctx context.Context, st *store.Store, row store.OutboxRow) (store.RestockIntent, error) {
	var intent store.RestockIntent
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(row.Payload, &fields); err != nil {
		return intent, fmt.Errorf("%w: %v", errInvalidRestock, err)
	}
	for _, key := range []string{"activity_id", "tenant_id", "voucher"} {
		if b, ok := fields[key]; !ok || string(b) == "null" {
			return intent, fmt.Errorf("%w: missing field %s", errInvalidRestock, key)
		}
	}
	if err := json.Unmarshal(row.Payload, &intent); err != nil {
		return intent, fmt.Errorf("%w: %v", errInvalidRestock, err)
	}
	if intent.ActivityID == 0 || intent.ActivityID > 1<<53-1 || intent.TenantID == 0 || intent.TenantID > 1<<53-1 || intent.Voucher != row.VoucherNo {
		return intent, fmt.Errorf("%w: invalid identity", errInvalidRestock)
	}
	ticket, err := st.GetTicket(ctx, intent.Voucher)
	if err != nil {
		return intent, err
	}
	if ticket == nil || ticket.ActivityID != intent.ActivityID || ticket.TenantID != intent.TenantID || ticket.Status != store.SeckillTimeout {
		return intent, fmt.Errorf("%w: not authorized by timeout ticket", errInvalidRestock)
	}
	return intent, nil
}

// ProcessRestock is a deterministic pass. Redis' stable voucher Set is the
// exactly-once anchor when applying Redis succeeds but SQL MarkDone fails.
func (h *Handler) ProcessRestock(ctx context.Context, now time.Time) error {
	rows, err := h.st.PullOutbox(ctx, store.OutboxRestock, now, 100)
	if err != nil {
		return err
	}
	var result error
	for _, candidate := range rows {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		var actionErr error
		transactionErr := h.st.WithPendingOutbox(ctx, candidate, now, func(ctx context.Context, st *store.Store, row store.OutboxRow) error {
			intent, err := decodeRestock(ctx, st, row)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return errors.Join(err, ctxErr)
			}
			if err != nil {
				actionErr = err
				if errors.Is(err, errInvalidRestock) {
					return st.BackoffOutbox(ctx, row, err)
				}
				return err
			}
			applyCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			managed, decisionErr := st.ManagedRestockDecision(applyCtx, intent.ActivityID, intent.Voucher, time.Now())
			if decisionErr != nil {
				cancel()
				actionErr = decisionErr
				if !errors.Is(decisionErr, context.Canceled) && !errors.Is(decisionErr, context.DeadlineExceeded) && ctx.Err() == nil {
					return st.BackoffOutbox(ctx, row, decisionErr)
				}
				return nil
			}
			if managed.Suppress {
				// The unit's budget was already terminally returned (unit return or
				// stop). Restocking Redis now would return it twice.
				cancel()
				return st.MarkOutboxDone(ctx, row.ID)
			}
			_, err = seckill.Restock(applyCtx, h.rdb, intent.ActivityID, intent.Voucher)
			cancel()
			if err != nil {
				actionErr = err
				if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
					return st.BackoffOutbox(ctx, row, err)
				}
				return nil
			}
			return st.MarkOutboxDone(ctx, row.ID)
		})
		if err := errors.Join(actionErr, transactionErr); err != nil {
			h.outboxErrors.Add(1)
			h.log.Error("seckill restock failed", "id", candidate.ID, "voucher", candidate.VoucherNo, "error", err)
			result = errors.Join(result, err)
		}
	}
	return result
}

// Atomic compare-and-delete prevents post-commit cleanup from erasing a
// colliding/replaced pending snapshot. Attempts live in their own Hash. The
// per-prefix index field is removed only when it still maps this exact voucher
// to this activity, so a wrong/foreign mapping is never erased.
var cleanupPending = redis.NewScript(`
 if redis.call('TYPE',KEYS[1]).ok ~= 'hash' then return 0 end
 local t=redis.call('TYPE',KEYS[2]).ok
 if t ~= 'none' and t ~= 'hash' then return redis.error_reply('pending tries wrong type') end
 if redis.call('HGET',KEYS[1],ARGV[1]) ~= ARGV[2] then return 0 end
 local indexKey=KEYS[3]
 local it='none'
 if indexKey then it=redis.call('TYPE',indexKey).ok end
 if it ~= 'none' and it ~= 'hash' then return redis.error_reply('voucher index wrong type') end
 if it == 'hash' then
   local mapped=redis.call('HGET',KEYS[3],ARGV[1])
   if mapped and mapped ~= ARGV[3] then return -1 end
 end
 redis.call('HDEL',KEYS[1],ARGV[1]);redis.call('HDEL',KEYS[2],ARGV[1])
 if it == 'hash' then redis.call('HDEL',KEYS[3],ARGV[1]) end
 return 1
`)

func (h *Handler) clearPersistedPending(ctx context.Context, ev seckill.OrderEvent) error {
	payload, err := h.rdb.HGet(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher).Result()
	if errors.Is(err, redis.Nil) {
		return nil
	}
	if err != nil {
		return err
	}
	pending, err := store.DecodeOrderEvent([]byte(payload))
	if err != nil {
		return err
	}
	if pending != ev {
		return store.ErrVoucherConflict
	}
	keys := []string{seckill.PendingKey(ev.ActivityID), seckill.PendingTriesKey(ev.ActivityID), seckill.VoucherIndexKey(ev.Voucher[:15])}
	code, err := cleanupPending.Run(ctx, h.rdb, keys, ev.Voucher, payload, strconv.FormatUint(ev.ActivityID, 10)).Int64()
	if err != nil {
		return err
	}
	if code < 0 {
		// The index maps this voucher to another activity. Refusing leaves both the
		// foreign mapping and the pending raw untouched; the operator reconciles.
		return errors.New("seckill pending cleanup: voucher index maps another activity")
	}
	return nil
}

// The claim verifies ownership, exact snapshot, key types and a bounded attempt
// counter BEFORE Publish. Concurrent workers collectively make at most 3 sends.
var claimPending = redis.NewScript(`
 if redis.call('TYPE',KEYS[1]).ok ~= 'hash' then return 0 end
 if redis.call('HGET',KEYS[1],ARGV[1]) ~= ARGV[2] then return 0 end
 local t=redis.call('TYPE',KEYS[2]).ok
 if t ~= 'none' and t ~= 'hash' then return redis.error_reply('pending tries wrong type') end
 if redis.call('TYPE',KEYS[3]).ok ~= 'hash' or redis.call('HGET',KEYS[3],ARGV[3]) ~= ARGV[1] then return redis.error_reply('pending buyer owner mismatch') end
 local raw=redis.call('HGET',KEYS[2],ARGV[1]);local n=0
 if raw then n=tonumber(raw);if not n or n<0 or n~=math.floor(n) then return redis.error_reply('pending tries corrupt') end end
 if n>=3 then return 0 end
 return redis.call('HINCRBY',KEYS[2],ARGV[1],1)
`)

// ProcessRepublish visits one SCAN page (COUNT 100) and at most 10 pending Hash
// pages (COUNT 100) per pass. Redis COUNT is a hint; a returned page is handled
// whole so cursor progress never drops entries. No KEYS, HGETALL, blind release,
// regenerated timestamps or reservation-age expiry decisions are used.
func (h *Handler) ProcessRepublish(ctx context.Context, prod seckill.Producer, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if store.NilClient(prod) {
		return errors.New("seckill republish: producer required")
	}
	h.republishMu.Lock()
	defer h.republishMu.Unlock()
	if len(h.pendingKeys) == 0 {
		keys, next, err := h.rdb.Scan(ctx, h.pendingScan, "seckill:pending:*", 100).Result()
		if err != nil {
			return err
		}
		h.pendingScan = next
		h.pendingKeys = keys
	}
	var result error
	for page := 0; page < 10 && len(h.pendingKeys) > 0; page++ {
		key := h.pendingKeys[0]
		id, err := strconv.ParseUint(strings.TrimPrefix(key, "seckill:pending:"), 10, 64)
		if err != nil || id == 0 || key != seckill.PendingKey(id) {
			h.pendingKeys = h.pendingKeys[1:]
			h.pendingHash = 0
			result = errors.Join(result, errors.New("invalid pending activity key"))
			continue
		}
		values, next, err := h.rdb.HScan(ctx, key, h.pendingHash, "*", 100).Result()
		if err != nil {
			h.pendingKeys = h.pendingKeys[1:]
			h.pendingHash = 0
			result = errors.Join(result, err)
			continue
		}
		h.pendingHash = next
		vouchers := make([]string, 0, len(values)/2)
		for i := 0; i+1 < len(values); i += 2 {
			vouchers = append(vouchers, values[i])
		}
		// A voucher with a durable compensation intent is being unwound by an
		// operator; republishing would race the compare-delete.
		compensating, err := h.st.UnfinishedCompensations(ctx, vouchers)
		if err != nil {
			h.pendingKeys = h.pendingKeys[1:]
			h.pendingHash = 0
			result = errors.Join(result, err)
			continue
		}
		for i := 0; i+1 < len(values); i += 2 {
			if err := ctx.Err(); err != nil {
				return errors.Join(result, err)
			}
			voucher, payload := values[i], values[i+1]
			if compensating[voucher] {
				continue
			}
			ev, err := store.DecodeOrderEvent([]byte(payload))
			if err == nil && (ev.ActivityID != id || ev.Voucher != voucher) {
				err = errors.New("pending key does not match snapshot")
			}
			if err != nil {
				h.quarantined.Add(1)
				h.log.Error("seckill pending retained", "voucher", voucher, "payload", payload, "error", err)
				result = errors.Join(result, err)
				continue
			}
			// Missing metadata remains Kafka. Skip foreign transport BEFORE SQL
			// matching, cleanup or attempts; never migrate implicitly.
			transport := seckill.TransportKafka
			if selected, ok := prod.(interface{ TransportVersion() uint32 }); ok {
				transport = selected.TransportVersion()
			}
			if ev.TransportVersion != transport {
				continue
			}
			persisted, err := h.st.MatchesPersistedEvent(ctx, ev)
			if err == nil && persisted {
				cleanupKeys := []string{key, seckill.PendingTriesKey(id)}
				if seckill.ValidManagedVoucher(voucher) {
					cleanupKeys = append(cleanupKeys, seckill.VoucherIndexKey(voucher[:15]))
				}
				_, err = cleanupPending.Run(ctx, h.rdb, cleanupKeys, voucher, payload, strconv.FormatUint(id, 10)).Result()
				if err != nil {
					// A refused cleanup (foreign index mapping or wrong type) must be
					// surfaced, not silently dropped.
					h.pendingErrors.Add(1)
					h.log.Error("seckill republish cleanup failed", "voucher", voucher, "activity_id", id, "error", err)
				}
			} else if err == nil && ev.CreatedAtMs <= now.Add(-60*time.Second).UnixMilli() {
				var attempt int64
				attempt, err = claimPending.Run(ctx, h.rdb, []string{key, seckill.PendingTriesKey(id), seckill.BuyerKey(id)}, voucher, payload, strconv.FormatUint(ev.TenantID, 10)).Int64()
				if err == nil && attempt > 0 {
					publishCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
					err = prod.Publish(publishCtx, strconv.FormatUint(id, 10), []byte(payload))
					cancel()
				}
			}
			if err != nil {
				h.processingErrors.Add(1)
				h.log.Error("seckill republish failed", "voucher", voucher, "error", err)
				result = errors.Join(result, err)
			}
		}
		if next == 0 {
			h.pendingKeys = h.pendingKeys[1:]
			h.pendingHash = 0
		}
	}
	return result
}

// ProcessCompensate is a deterministic pass over operator-authorized conflict
// compensation intents. It is deliberately separate from ProcessRestock: a
// restock is authorized by a timeout ticket, while this path is authorized by
// the durable intent itself (kind=3) and requires the exact original pending
// snapshot. The stable restocked Set makes a crash between Redis apply and
// MarkDone replay-safe, so the unit is returned exactly once.
func (h *Handler) ProcessCompensate(ctx context.Context, now time.Time) error {
	rows, err := h.st.PullOutbox(ctx, store.OutboxCompensate, now, 100)
	if err != nil {
		return err
	}
	var result error
	for _, candidate := range rows {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		var actionErr error
		transactionErr := h.st.WithPendingOutbox(ctx, candidate, now, func(ctx context.Context, st *store.Store, row store.OutboxRow) error {
			intent, err := store.DecodeCompensation(row)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return errors.Join(err, ctxErr)
			}
			if err != nil {
				actionErr = err
				if errors.Is(err, store.ErrInvalidEvent) {
					return st.BackoffOutbox(ctx, row, err)
				}
				return err
			}
			ev, err := store.DecodeOrderEvent([]byte(intent.PendingEvent))
			if err != nil {
				actionErr = err
				return st.BackoffOutbox(ctx, row, err)
			}
			if ev.PolicyVersion == seckill.PolicyPromotionDeadline && seckill.ValidManagedVoucher(intent.Voucher) {
				if h.releases == nil {
					actionErr = errors.New("managed compensation requires a release request publisher")
					return st.BackoffOutbox(ctx, row, actionErr)
				}
				publishCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				err = h.releases.PublishReleaseRequested(publishCtx, intent.Voucher, seckill.ReleaseReasonActiveCampaign, now)
				cancel()
				if err != nil {
					actionErr = err
					if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
						return st.BackoffOutbox(ctx, row, err)
					}
					return nil
				}
			}
			applyCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, err = seckill.Compensate(applyCtx, h.rdb, intent.ActivityID, intent.TenantID, intent.Voucher, []byte(intent.PendingEvent))
			cancel()
			if err != nil {
				actionErr = err
				if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
					return st.BackoffOutbox(ctx, row, err)
				}
				return nil
			}
			return st.MarkOutboxDone(ctx, row.ID)
		})
		if err := errors.Join(actionErr, transactionErr); err != nil {
			h.outboxErrors.Add(1)
			h.log.Error("seckill compensation failed", "id", candidate.ID, "voucher", candidate.VoucherNo, "error", err)
			result = errors.Join(result, err)
		}
	}
	return result
}

func (h *Handler) runTaskLoop(ctx context.Context, interval, fallback time.Duration, name string, pass func(context.Context, time.Time) error) {
	if interval <= 0 {
		interval = fallback
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		if err := pass(ctx, time.Now()); err != nil {
			h.log.Error(name, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// ProcessManagedOutbox is one deterministic pass over the managed create-lease
// intents. It is a no-op unless the explicit deployment switch is on. Claim
// commits before the authority RPC; finish is a separate short transaction.
func (h *Handler) ProcessManagedOutbox(ctx context.Context, orders store.OrderStateClient, now time.Time) error {
	if !h.st.ManagedTasksEnabled() {
		return nil
	}
	if store.NilClient(orders) {
		return errors.New("seckill managed outbox: order client required")
	}
	rows, err := h.st.PullManagedCreate(ctx, now, 100)
	if err != nil {
		h.outboxErrors.Add(1)
		return fmt.Errorf("pull managed create outbox: %w", err)
	}
	var result error
	for _, candidate := range rows {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		// Fresh business clock per item: a later item must never inherit an expired
		// lease/backoff from the pass start.
		claimNow := h.now()
		receipt, claimErr := h.st.ClaimManagedCreate(ctx, candidate, claimNow)
		if claimErr != nil {
			if errors.Is(claimErr, store.ErrManagedNotReady) {
				// Not-ready intents are deferred inside Claim; surface visibly.
				result = errors.Join(result, claimErr)
				continue
			}
			if errors.Is(claimErr, store.ErrManagedPayloadConflict) {
				h.quarantined.Add(1)
				h.log.Error("seckill managed outbox quarantined", "category", "managed_payload", "id", candidate.ID, "voucher", candidate.VoucherNo, "error", claimErr)
				result = errors.Join(result, claimErr)
				continue
			}
			// Lost lease/state is expected under contention; not a poison.
			if !errors.Is(claimErr, store.ErrOutboxState) && !errors.Is(claimErr, store.ErrNotFound) {
				h.outboxErrors.Add(1)
				result = errors.Join(result, fmt.Errorf("managed claim %d: %w", candidate.ID, claimErr))
			}
			continue
		}
		if receipt == nil {
			// Resolved by the ticket's authoritative state; no RPC needed.
			continue
		}
		rpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		reply, rpcErr := orders.CreateSeckillOrder(rpcCtx, managedCreateRequest(receipt.Event))
		cancel()
		// Fresh clock for the finish/backoff, sampled after the RPC so an expired
		// lease is judged against real elapsed time, not the pass start.
		if finishErr := h.st.FinishManagedCreate(ctx, receipt, reply, rpcErr, h.now()); finishErr != nil {
			h.outboxErrors.Add(1)
			h.log.Error("seckill managed outbox finish failed", "id", candidate.ID, "voucher", candidate.VoucherNo, "error", finishErr)
			result = errors.Join(result, fmt.Errorf("managed finish %d: %w", candidate.ID, finishErr))
		}
	}
	return result
}

// managedCreateRequest builds the complete policy2 authority request from the
// frozen source event; no field is re-read from current goods.
func managedCreateRequest(ev seckill.OrderEvent) *mallv1.CreateSeckillOrderReq {
	return &mallv1.CreateSeckillOrderReq{
		TenantId: ev.TenantID, Voucher: ev.Voucher, GoodsId: ev.GoodsID,
		PriceCent: ev.PriceCent, FaceValueCent: ev.FaceCent, BonusCent: ev.BonusCent, ItemType: int32(ev.ItemType),
		PolicyVersion: ev.PolicyVersion, EventId: ev.EventID, ActivityId: ev.ActivityID,
		AllocationId: ev.AllocationID, PromotionVersion: ev.PromotionVersion, AcceptedAtMs: ev.CreatedAtMs,
		StartAtMs: ev.StartAtMs, EndAtMs: ev.EndAtMs, OrdinaryPriceCent: ev.OrdinaryPriceCent,
	}
}

func (h *Handler) RunManagedOutboxLoop(ctx context.Context, orders store.OrderStateClient, interval time.Duration) {
	h.runTaskLoop(ctx, interval, time.Second, "seckill managed outbox pass failed", func(ctx context.Context, now time.Time) error {
		return h.ProcessManagedOutbox(ctx, orders, now)
	})
}

func (h *Handler) RunManagedSyncLoop(ctx context.Context, orders store.OrderStateClient, interval time.Duration) {
	h.runTaskLoop(ctx, interval, 10*time.Second, "seckill managed sync pass failed", func(ctx context.Context, now time.Time) error {
		_, err := h.st.SyncManagedTicketStates(ctx, orders, now, 100)
		return err
	})
}

func (h *Handler) RunManagedTimeoutLoop(ctx context.Context, orders store.OrderStateClient, interval time.Duration) {
	h.runTaskLoop(ctx, interval, 60*time.Second, "seckill managed timeout pass failed", func(ctx context.Context, now time.Time) error {
		_, err := h.st.CloseManagedTimedOutSeckill(ctx, orders, now, 100)
		return err
	})
}

func (h *Handler) RunRestockLoop(ctx context.Context, _ store.OrderStateClient, interval time.Duration) {
	h.runTaskLoop(ctx, interval, time.Second, "seckill restock pass failed", h.ProcessRestock)
}
func (h *Handler) RunSyncLoop(ctx context.Context, orders store.OrderStateClient, interval time.Duration) {
	h.runTaskLoop(ctx, interval, 10*time.Second, "seckill sync pass failed", func(ctx context.Context, now time.Time) error {
		_, err := h.st.SyncTicketStates(ctx, orders, now, 100)
		return err
	})
}
func (h *Handler) RunTimeoutLoop(ctx context.Context, orders store.OrderStateClient, interval time.Duration) {
	h.runTaskLoop(ctx, interval, 60*time.Second, "seckill timeout pass failed", func(ctx context.Context, now time.Time) error {
		_, err := h.st.CloseTimedOutSeckill(ctx, orders, now, 100)
		return err
	})
}
func (h *Handler) RunRepublishLoop(ctx context.Context, prod seckill.Producer, interval time.Duration) {
	h.runTaskLoop(ctx, interval, 30*time.Second, "seckill republish pass failed", func(ctx context.Context, now time.Time) error { return h.ProcessRepublish(ctx, prod, now) })
}

// RunCompensateLoop applies operator-authorized conflict compensation intents.
func (h *Handler) RunCompensateLoop(ctx context.Context, interval time.Duration) {
	h.runTaskLoop(ctx, interval, time.Second, "seckill compensation pass failed", h.ProcessCompensate)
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

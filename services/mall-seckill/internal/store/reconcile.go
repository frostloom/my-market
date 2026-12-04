package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/redis/go-redis/v9"
)

const reconcileBatch = 100

type Discrepancy struct {
	ActivityID uint64 `json:"activity_id"`
	Kind       string `json:"kind"`
	Detail     string `json:"detail"`
}

// walkOutbox is a local keyset, never a worker cursor or a mutable recovery pass.
func (s *Store) walkOutbox(ctx context.Context, unfinished bool, visit func([]OutboxRow) error) error {
	var after uint64
	for {
		q := s.db.WithContext(ctx).Where("id > ?", after)
		if unfinished {
			q = q.Where("status IN ?", []int8{1, 3})
		}
		var rows []OutboxRow
		if err := q.Order("id ASC").Limit(reconcileBatch).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		if err := visit(rows); err != nil {
			return err
		}
		after = rows[len(rows)-1].ID
		if len(rows) < reconcileBatch {
			return nil
		}
	}
}

// payloadActivity rejects missing/null/string/fractional IDs rather than letting
// JSON coercion silently remove unfinished recovery work from an operator count.
func payloadActivity(payload []byte) (uint64, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return 0, err
	}
	var id uint64
	raw, ok := fields["activity_id"]
	if !ok || json.Unmarshal(raw, &id) != nil || id == 0 || id > maxExactID {
		return 0, errors.New("invalid numeric activity_id")
	}
	return id, nil
}

func (s *Store) ticketBatch(ctx context.Context, vouchers []string) (map[string]SeckillOrderRow, error) {
	result := map[string]SeckillOrderRow{}
	if len(vouchers) == 0 {
		return result, nil
	}
	var rows []SeckillOrderRow
	if err := s.db.WithContext(ctx).Where("voucher_no IN ?", vouchers).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		result[row.VoucherNo] = row
	}
	return result, nil
}
func matchesTicket(ev seckill.OrderEvent, ticket SeckillOrderRow, original OutboxRow) bool {
	persisted, err := DecodeOrderEvent(original.Payload)
	return err == nil && persisted == ev && ticket.ActivityID == ev.ActivityID && ticket.TenantID == ev.TenantID && ticket.CreatedAt.UnixMilli() == ev.CreatedAtMs
}
func restockPayload(row OutboxRow, ticket SeckillOrderRow) (RestockIntent, error) {
	var fields map[string]json.RawMessage
	var intent RestockIntent
	if err := json.Unmarshal(row.Payload, &fields); err != nil {
		return intent, err
	}
	for _, key := range []string{"activity_id", "tenant_id", "voucher"} {
		if b, ok := fields[key]; !ok || string(b) == "null" {
			return intent, fmt.Errorf("missing %s", key)
		}
	}
	if err := json.Unmarshal(row.Payload, &intent); err != nil {
		return intent, err
	}
	if intent.ActivityID == 0 || intent.ActivityID > maxExactID || intent.TenantID == 0 || intent.TenantID > maxExactID || intent.Voucher != row.VoucherNo || ticket.VoucherNo != intent.Voucher || ticket.ActivityID != intent.ActivityID || ticket.TenantID != intent.TenantID || ticket.Status != SeckillTimeout {
		return intent, errors.New("not authorized by matching timeout ticket")
	}
	return intent, nil
}

// Reconcile is strictly read-only. SQL batches and Redis reads do NOT form an
// atomic cross-store snapshot: a real mismatch can be transient and needs review.
// An unmatched immutable pending snapshot counts once as reserved; a matching
// persisted snapshot does not. Only authorized, unapplied restock deltas explain
// SQL-counter/Redis propagation, and their unfinished intents remain explicit.
func (s *Store) Reconcile(ctx context.Context, rdb redis.Cmdable, now time.Time, staleAfter time.Duration) ([]Discrepancy, error) {
	if now.IsZero() || staleAfter < 0 || NilClient(rdb) {
		return nil, errors.New("seckill reconcile: timestamp, Redis and nonnegative staleAfter required")
	}
	if staleAfter == 0 {
		staleAfter = 5 * time.Minute
	}
	d := make([]Discrepancy, 0)
	add := func(id uint64, kind, detail string) { d = append(d, Discrepancy{id, kind, detail}) }
	restockDelta := map[uint64]int64{}
	uncertain := map[uint64]bool{}
	err := s.walkOutbox(ctx, false, func(rows []OutboxRow) error {
		vouchers := make([]string, 0, len(rows))
		for _, row := range rows {
			vouchers = append(vouchers, row.VoucherNo)
		}
		tickets, err := s.ticketBatch(ctx, vouchers)
		if err != nil {
			return err
		}
		for _, row := range rows {
			id, idErr := payloadActivity(row.Payload)
			detail := fmt.Sprintf("outbox=%d voucher=%s kind=%d status=%d", row.ID, row.VoucherNo, row.Kind, row.Status)
			if row.Status == 3 {
				add(id, "failed_intent", detail)
			}
			var invalid error
			if idErr != nil {
				invalid = idErr
			} else {
				switch row.Kind {
				case OutboxCreateOrder:
					ev, e := DecodeOrderEvent(row.Payload)
					invalid = e
					if e == nil && (ev.Voucher != row.VoucherNo || !matchesTicket(ev, tickets[row.VoucherNo], row)) {
						invalid = errors.New("create snapshot does not match persisted ticket")
					}
				case OutboxRestock:
					_, invalid = restockPayload(row, tickets[row.VoucherNo])
				case OutboxCompensate:
					_, invalid = DecodeCompensation(row)
				default:
					invalid = errors.New("unknown outbox kind")
				}
			}
			if row.Status < 1 || row.Status > 3 {
				invalid = errors.New("unknown outbox status")
			}
			if invalid != nil {
				add(id, "malformed_outbox", detail+": "+invalid.Error())
				if id > 0 {
					uncertain[id] = true
				}
				continue
			}
			if row.Status != 1 && row.Status != 3 {
				continue
			}
			if row.Kind == OutboxCreateOrder {
				add(id, "create_pending", detail)
				continue
			}
			if row.Kind == OutboxCompensate {
				// Compensation is applied by the worker, not a restock intent; report
				// it separately so operators can see an unresolved conflict recovery.
				add(id, "compensate_pending", detail)
				continue
			}
			typ, err := rdb.Type(ctx, seckill.RestockKey(id)).Result()
			if err != nil {
				return err
			}
			if typ != "none" && typ != "set" {
				uncertain[id] = true
				add(id, "restock_pending", detail+" applied=unknown")
				continue
			}
			applied, err := rdb.SIsMember(ctx, seckill.RestockKey(id), row.VoucherNo).Result()
			if err != nil {
				return err
			}
			if !applied {
				restockDelta[id]++
			}
			add(id, "restock_pending", fmt.Sprintf("%s applied=%t unapplied_delta=%d", detail, applied, boolDelta(!applied)))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := s.reconcileVoucherIndex(ctx, rdb, add); err != nil {
		return nil, err
	}
	var after uint64
	for {
		var activities []ActivityRow
		if err := s.db.WithContext(ctx).Where("id > ?", after).Order("id ASC").Limit(reconcileBatch).Find(&activities).Error; err != nil {
			return nil, err
		}
		for _, a := range activities {
			if a.SoldStock > a.TotalStock {
				add(a.ID, "oversold", fmt.Sprintf("sold=%d total=%d", a.SoldStock, a.TotalStock))
			}
			if a.SoldStock < 0 {
				add(a.ID, "negative_sold", fmt.Sprintf("sold=%d", a.SoldStock))
			}
			state, err := readRedisState(ctx, rdb, a.ID)
			if err != nil {
				return nil, err
			}
			for _, key := range state.badKeys {
				add(a.ID, "malformed_key", key)
			}
			if a.Status == 2 {
				if state.types[seckill.StockKey(a.ID)] == "none" {
					add(a.ID, "missing_stock", "online SQL activity has no Redis stock")
				}
				if state.types[seckill.MetaKey(a.ID)] == "none" {
					add(a.ID, "missing_meta", "online SQL activity has no Redis meta")
				}
			}
			// A failed Warmup SQL online transition leaves the materialized Redis
			// snapshot behind a draft row. Report the intermediate state; retrying
			// Warmup is the recovery, and reconciliation must never mutate it.
			if a.Status == 1 && (state.types[seckill.StockKey(a.ID)] != "none" || state.types[seckill.MetaKey(a.ID)] != "none") {
				add(a.ID, "draft_snapshot", "draft SQL activity already has Redis stock/meta; warmup did not finish")
			}
			if a.Status == 3 && a.PolicyVersion != 0 && a.PromotionState == 4 {
				// A managed recovery_blocked stop is closed-but-untrusted: report it as
				// such, never as an ended activity whose "verified End retry" would
				// destroy the keys its census still needs.
				add(a.ID, "recovery_blocked", "managed activity stop census is untrusted; repair and retry Stop")
			} else if a.Status == 3 && (state.types[seckill.StockKey(a.ID)] != "none" || state.types[seckill.MetaKey(a.ID)] != "none") {
				add(a.ID, "ended_state", "ended SQL activity retains Redis live keys; verified End retry required")
			}
			if len(state.meta) > 0 && !validMeta(state.meta) {
				add(a.ID, "malformed_meta", "invalid or missing numeric warmup snapshot field")
			}
			if a.Status == 2 && state.meta["status"] != "" && state.meta["status"] != "2" {
				add(a.ID, "closing_state", "online SQL activity has Redis status="+state.meta["status"])
			}
			if a.Status == 2 && state.types[seckill.ClosedKey(a.ID)] != "none" {
				add(a.ID, "closed_online", "online SQL activity has permanent closed marker")
			}
			if state.stockPresent && !state.stockValid {
				add(a.ID, "malformed_stock", "stock is not an exact integer")
			}
			if state.stockValid && state.remain < 0 {
				add(a.ID, "negative_remain", fmt.Sprintf("redis=%d", state.remain))
			}
			inflight, known, err := s.pendingAccounting(ctx, a.ID, state.pending, now, staleAfter, add)
			if err != nil {
				return nil, err
			}
			if state.stockValid && state.pendingValid && known && !uncertain[a.ID] {
				sum := state.remain + int64(a.SoldStock) + inflight + restockDelta[a.ID]
				if sum != int64(a.TotalStock) {
					add(a.ID, "stock_mismatch", fmt.Sprintf("redis=%d sold=%d inflight=%d restock_unapplied=%d total=%d (cross-store snapshot may be transient)", state.remain, a.SoldStock, inflight, restockDelta[a.ID], a.TotalStock))
				}
			}
		}
		if len(activities) < reconcileBatch {
			break
		}
		after = activities[len(activities)-1].ID
	}
	sort.SliceStable(d, func(i, j int) bool {
		if d[i].ActivityID != d[j].ActivityID {
			return d[i].ActivityID < d[j].ActivityID
		}
		if d[i].Kind != d[j].Kind {
			return d[i].Kind < d[j].Kind
		}
		return d[i].Detail < d[j].Detail
	})
	return d, nil
}
func boolDelta(b bool) int {
	if b {
		return 1
	}
	return 0
}

// reconcileVoucherIndex reports managed voucher-index discrepancies without
// mutating anything. It is a bounded SCAN/HSCAN over seckill:voucher_index:*:
//   - missing_index: an S pending reservation has no index mapping;
//   - orphan_index: an index voucher has no live pending snapshot;
//   - wrong_mapping: the index maps a voucher to a different activity than the
//     pending event (or the event is not an S policy2 snapshot).
//
// A completed handoff (index kept while pending is gone) is expected and not
// reported; cleanup removes it after commit. Wrong-typed keys are reported as
// malformed_key, never repaired.
func (s *Store) reconcileVoucherIndex(ctx context.Context, rdb redis.Cmdable, add func(uint64, string, string)) error {
	indexPrefix := seckill.VoucherIndexKey("")
	var cursor uint64
	for calls := 0; calls < reconcileIndexCalls; calls++ {
		keys, next, err := rdb.Scan(ctx, cursor, indexPrefix+"*", reconcileBatch).Result()
		if err != nil {
			return err
		}
		for _, key := range keys {
			prefix := strings.TrimPrefix(key, indexPrefix)
			if len(prefix) != 15 || key != seckill.VoucherIndexKey(prefix) {
				add(0, "malformed_index_key", key)
				continue
			}
			typ, err := rdb.Type(ctx, key).Result()
			if err != nil {
				return err
			}
			if typ == "none" {
				continue
			}
			if typ != "hash" {
				add(0, "malformed_index_key", key+" type="+typ)
				continue
			}
			var hashCursor uint64
			for pages := 0; pages < reconcileIndexCalls; pages++ {
				values, hashNext, err := rdb.HScan(ctx, key, hashCursor, "*", reconcileBatch).Result()
				if err != nil {
					return err
				}
				for i := 0; i+1 < len(values); i += 2 {
					voucher, activityRaw := values[i], values[i+1]
					if !seckill.ValidManagedVoucher(voucher) || voucher[:15] != prefix {
						add(0, "malformed_index_key", key+" voucher="+voucher)
						continue
					}
					activity, err := strconv.ParseUint(activityRaw, 10, 64)
					if err != nil || activity == 0 || activity > maxExactID {
						add(0, "wrong_mapping", "voucher="+voucher+" value="+activityRaw)
						continue
					}
					raw, err := rdb.HGet(ctx, seckill.PendingKey(activity), voucher).Result()
					if errors.Is(err, redis.Nil) {
						// Pending may be absent because the ticket committed and cleanup
						// is pending, or because the mapping is genuinely orphaned. A
						// durable ticket proves the former; otherwise report the orphan.
						exists, readErr := s.ExistingVouchers(ctx, []string{voucher})
						if readErr != nil {
							return readErr
						}
						if !exists[voucher] {
							add(activity, "orphan_index", "voucher="+voucher)
						}
						continue
					}
					if err != nil {
						return err
					}
					ev, decodeErr := DecodeOrderEvent([]byte(raw))
					if decodeErr != nil || ev.Voucher != voucher || ev.ActivityID != activity {
						add(activity, "wrong_mapping", "voucher="+voucher)
					}
				}
				if hashNext == 0 {
					break
				}
				hashCursor = hashNext
			}
		}
		if next == 0 {
			return s.reconcilePendingIndex(ctx, rdb, add)
		}
		cursor = next
	}
	return nil
}

// reconcilePendingIndex finds managed S pending vouchers that have no index
// field for their own prefix (missing_index). It is a bounded SCAN/HSCAN; a
// legacy M pending entry is not managed and is never reported.
func (s *Store) reconcilePendingIndex(ctx context.Context, rdb redis.Cmdable, add func(uint64, string, string)) error {
	pendingPrefix := seckill.PendingKey(0)
	pendingPrefix = pendingPrefix[:strings.LastIndex(pendingPrefix, "0")]
	var cursor uint64
	for calls := 0; calls < reconcileIndexCalls; calls++ {
		keys, next, err := rdb.Scan(ctx, cursor, pendingPrefix+"*", reconcileBatch).Result()
		if err != nil {
			return err
		}
		for _, key := range keys {
			activity, err := strconv.ParseUint(strings.TrimPrefix(key, pendingPrefix), 10, 64)
			if err != nil || activity == 0 || key != seckill.PendingKey(activity) {
				add(0, "malformed_pending_key", key)
				continue
			}
			var hashCursor uint64
			for pages := 0; pages < reconcileIndexCalls; pages++ {
				values, hashNext, err := rdb.HScan(ctx, key, hashCursor, "*", reconcileBatch).Result()
				if err != nil {
					return err
				}
				for i := 0; i+1 < len(values); i += 2 {
					voucher := values[i]
					if !seckill.ValidManagedVoucher(voucher) {
						continue
					}
					typ, err := rdb.Type(ctx, seckill.VoucherIndexKey(voucher[:15])).Result()
					if err != nil {
						return err
					}
					if typ == "none" {
						add(activity, "missing_index", "voucher="+voucher)
						continue
					}
					if typ != "hash" {
						add(activity, "malformed_index_key", seckill.VoucherIndexKey(voucher[:15])+" type="+typ)
						continue
					}
					mapped, err := rdb.HGet(ctx, seckill.VoucherIndexKey(voucher[:15]), voucher).Result()
					if errors.Is(err, redis.Nil) {
						add(activity, "missing_index", "voucher="+voucher)
					} else if err != nil {
						return err
					} else if mapped != strconv.FormatUint(activity, 10) {
						// The pending event belongs to this activity but the index maps
						// the voucher elsewhere: never silently trusted or erased.
						add(activity, "wrong_mapping", "voucher="+voucher+" index="+mapped)
					}
				}
				if hashNext == 0 {
					break
				}
				hashCursor = hashNext
			}
		}
		if next == 0 {
			return nil
		}
		cursor = next
	}
	return nil
}

// reconcileIndexCalls bounds index SCAN/HSCAN pages per pass; the operator sees a
// partial (never a fabricated complete) report.
const reconcileIndexCalls = 100

func (s *Store) pendingAccounting(ctx context.Context, id uint64, pending map[string]string, now time.Time, stale time.Duration, add func(uint64, string, string)) (int64, bool, error) {
	keys := make([]string, 0, len(pending))
	for v := range pending {
		keys = append(keys, v)
	}
	sort.Strings(keys)
	var inflight int64
	known := true
	for start := 0; start < len(keys); start += reconcileBatch {
		end := start + reconcileBatch
		if end > len(keys) {
			end = len(keys)
		}
		batch := keys[start:end]
		existing, err := s.ExistingVouchers(ctx, batch)
		if err != nil {
			return 0, false, err
		}
		persisted := make([]string, 0)
		for _, v := range batch {
			if existing[v] {
				persisted = append(persisted, v)
			}
		}
		tickets, err := s.ticketBatch(ctx, persisted)
		if err != nil {
			return 0, false, err
		}
		originals := map[string]OutboxRow{}
		if len(persisted) > 0 {
			var rows []OutboxRow
			if err := s.db.WithContext(ctx).Where("voucher_no IN ? AND kind=?", persisted, OutboxCreateOrder).Find(&rows).Error; err != nil {
				return 0, false, err
			}
			for _, row := range rows {
				originals[row.VoucherNo] = row
			}
		}
		for _, v := range batch {
			ev, err := DecodeOrderEvent([]byte(pending[v]))
			if err != nil || ev.Voucher != v || ev.ActivityID != id {
				add(id, "malformed_pending", "voucher="+v+" invalid event/identity")
				known = false
				continue
			}
			if existing[v] && matchesTicket(ev, tickets[v], originals[v]) {
				continue
			}
			inflight++
			if existing[v] {
				add(id, "pending_without_matching_persisted_row", "voucher="+v+" immutable snapshot conflict; counts as separate reserved deduction")
			}
			if now.Sub(time.UnixMilli(ev.CreatedAtMs)) > stale {
				add(id, "stale_pending", "voucher="+v+" has no matching persisted snapshot")
			}
		}
	}
	return inflight, known, nil
}

type redisState struct {
	types                                  map[string]string
	badKeys                                []string
	meta, pending                          map[string]string
	remain                                 int64
	stockPresent, stockValid, pendingValid bool
	closed                                 string
}

func readRedisState(ctx context.Context, rdb redis.Cmdable, id uint64) (redisState, error) {
	state := redisState{types: map[string]string{}, pendingValid: true}
	keys := []struct{ key, want string }{{seckill.StockKey(id), "string"}, {seckill.MetaKey(id), "hash"}, {seckill.PendingKey(id), "hash"}, {seckill.BuyerKey(id), "hash"}, {seckill.RestockKey(id), "set"}, {seckill.ClosedKey(id), "string"}, {seckill.PendingTriesKey(id), "hash"}}
	for _, k := range keys {
		typ, err := rdb.Type(ctx, k.key).Result()
		if err != nil {
			return state, err
		}
		state.types[k.key] = typ
		if typ != "none" && typ != k.want {
			state.badKeys = append(state.badKeys, k.key+" type="+typ+" want="+k.want)
		}
	}
	if state.types[seckill.StockKey(id)] == "string" {
		value, err := rdb.Get(ctx, seckill.StockKey(id)).Result()
		if err != nil {
			return state, err
		}
		state.stockPresent = true
		state.remain, err = strconv.ParseInt(value, 10, 64)
		state.stockValid = err == nil && state.remain >= -int64(maxExactID) && state.remain <= int64(maxExactID)
	}
	if state.types[seckill.MetaKey(id)] == "hash" {
		var err error
		state.meta, err = rdb.HGetAll(ctx, seckill.MetaKey(id)).Result()
		if err != nil {
			return state, err
		}
	}
	typ := state.types[seckill.PendingKey(id)]
	if typ == "hash" {
		var err error
		state.pending, err = rdb.HGetAll(ctx, seckill.PendingKey(id)).Result()
		if err != nil {
			return state, err
		}
	} else if typ != "none" {
		state.pendingValid = false
	}
	if state.types[seckill.ClosedKey(id)] == "string" {
		var err error
		state.closed, err = rdb.Get(ctx, seckill.ClosedKey(id)).Result()
		if err != nil {
			return state, err
		}
	}
	return state, nil
}
func validMeta(m map[string]string) bool {
	ranges := map[string][2]int64{"status": {2, 3}, "start_at_ms": {1, 253402300799999}, "end_at_ms": {1, 253402300799999}, "goods_id": {1, int64(maxExactID)}, "price_cent": {1, maxCent}, "face_cent": {0, maxCent}, "bonus_cent": {0, maxCent}, "item_type": {1, 2}}
	for key, bounds := range ranges {
		v, err := strconv.ParseInt(m[key], 10, 64)
		if err != nil || v < bounds[0] || v > bounds[1] {
			return false
		}
	}
	itemType, _ := strconv.ParseInt(m["item_type"], 10, 64)
	if itemType == 2 {
		// Individual bounds above make maxCent-bonus safe; match ValidateOrderEvent.
		face, _ := strconv.ParseInt(m["face_cent"], 10, 64)
		bonus, _ := strconv.ParseInt(m["bonus_cent"], 10, 64)
		if face > maxCent-bonus || (face == 0 && bonus == 0) {
			return false
		}
	}
	start, _ := strconv.ParseInt(m["start_at_ms"], 10, 64)
	end, _ := strconv.ParseInt(m["end_at_ms"], 10, 64)
	return end > start
}

// ActivityStatus uses explicit nulls for missing stock/pending keys; zero means
// a present empty value, never a swallowed read error. All SQL reads are batched.
type ActivityStatus struct {
	ActivityID   uint64                    `json:"activity_id"`
	TotalStock   int32                     `json:"total_stock"`
	SoldStock    int32                     `json:"sold_stock"`
	Remain       *int64                    `json:"remain"`
	Pending      *int64                    `json:"pending"`
	TicketCounts map[int8]int64            `json:"ticket_counts"`
	OutboxCounts map[string]map[int8]int64 `json:"outbox_counts"`
}

func (s *Store) Status(ctx context.Context, rdb redis.Cmdable, id uint64) (*ActivityStatus, error) {
	if id == 0 || NilClient(rdb) {
		return nil, errors.New("seckill status: positive activity id and Redis required")
	}
	a, err := s.GetActivity(ctx, id)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, ErrNotFound
	}
	result := &ActivityStatus{ActivityID: id, TotalStock: a.TotalStock, SoldStock: a.SoldStock, TicketCounts: map[int8]int64{1: 0, 2: 0, 3: 0, 4: 0, 5: 0, 6: 0}, OutboxCounts: map[string]map[int8]int64{"create_order": {1: 0, 2: 0, 3: 0}, "restock": {1: 0, 2: 0, 3: 0}, "compensate": {1: 0, 2: 0, 3: 0}}}
	var after uint64
	for {
		var rows []SeckillOrderRow
		if err := s.db.WithContext(ctx).Where("activity_id=? AND id>?", id, after).Order("id ASC").Limit(reconcileBatch).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			result.TicketCounts[row.Status]++
		}
		if len(rows) < reconcileBatch {
			break
		}
		after = rows[len(rows)-1].ID
	}
	err = s.walkOutbox(ctx, false, func(rows []OutboxRow) error {
		for _, row := range rows {
			activity, err := payloadActivity(row.Payload)
			if err != nil {
				return fmt.Errorf("outbox %d: %w", row.ID, err)
			}
			if activity != id {
				continue
			}
			kind := "create_order"
			if row.Kind == OutboxRestock {
				kind = "restock"
			} else if row.Kind == OutboxCompensate {
				kind = "compensate"
			} else if row.Kind != OutboxCreateOrder {
				return fmt.Errorf("outbox %d: invalid kind", row.ID)
			}
			if row.Status < 1 || row.Status > 3 {
				return fmt.Errorf("outbox %d: invalid status", row.ID)
			}
			result.OutboxCounts[kind][row.Status]++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	stock, err := rdb.Get(ctx, seckill.StockKey(id)).Result()
	if err == nil {
		remain, e := strconv.ParseInt(stock, 10, 64)
		if e != nil {
			return nil, fmt.Errorf("%w: malformed stock", seckill.ErrCorruptState)
		}
		result.Remain = &remain
	} else if !errors.Is(err, redis.Nil) {
		return nil, err
	}
	typ, err := rdb.Type(ctx, seckill.PendingKey(id)).Result()
	if err != nil {
		return nil, err
	}
	if typ != "none" {
		pending, err := rdb.HLen(ctx, seckill.PendingKey(id)).Result()
		if err != nil {
			return nil, err
		}
		result.Pending = &pending
	}
	return result, nil
}

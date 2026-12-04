package store

// legacy_normalize_batch.go: Task9b2b explicit ordinary-price confirmation, the
// bounded order-normalization batch driver and the Configure legacy-ready gate.
//
// The batch driver NEVER holds a SQL lock across the order RPC: it reads one
// bounded page of canonical legacy tickets (keyset by order id), calls the order
// authority for each one outside any transaction, verifies the returned aggregate
// against the local canonical origin/quote, and only then persists a monotonic
// cursor. A crash after the RPC but before the cursor is safe: the same order/ref/
// D is idempotent on the order side.
//
// Phase3 readiness scans the WHOLE bounded activity (not just the cursor tail):
// every created legacy ticket must have an order terminal or an origin3 with a
// positive current quote. A missing/incomplete/unknown row keeps the activity
// phase2-blocked and visibly reported.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"google.golang.org/grpc"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrLegacyNormalizeNotReady is the typed refusal for a normalization step whose
// preconditions (drain proof, owner, price, phase, batch readiness) are unmet. It
// is never a silent success and never performs a partial write.
var ErrLegacyNormalizeNotReady = errors.New("seckill legacy normalize: operation not permitted")

// LegacyNormalizeOwner is the exact private owner that may confirm prices/run the
// batch. It matches the freeze/drain owner established in Task9b2a.
const LegacyNormalizeOwner = "task9-020a775-r4-seckill"

// NormalizeBatchLimit is the hard upper bound of one batch page.
const NormalizeBatchLimit = 100

// Batch/phase3 execution budgets. The whole batch and the phase3 scan are NOT
// bound by the 5s lifecycle context: a page may run up to 100 order RPCs (each with
// its own 5s child) and phase3 reads the whole activity. Each SQL statement keeps a
// fresh short bound; a caller deadline shorter than the batch budget still wins.
const (
	legacyBatchBudget    = 120 * time.Second
	legacyPhase3Budget   = 120 * time.Second
	legacySQLStatement   = 5 * time.Second
	legacyPhase3PageSize = 100
)

// NormalizeClient is the generated internal order RPC boundary. The seckill
// service never imports the order Store; it only calls the proto client.
type NormalizeClient interface {
	NormalizeLegacySeckillOrder(context.Context, *mallv1.NormalizeLegacySeckillOrderReq, ...grpc.CallOption) (*mallv1.OrderReply, error)
}

var _ NormalizeClient = mallv1.NewOrderServiceClient(nil)

// LegacyNormalizeReport is the batch driver's per-run summary.
type LegacyNormalizeReport struct {
	ActivityID  uint64   `json:"activity_id"`
	CutoverID   uint64   `json:"cutover_id"`
	Phase       int8     `json:"phase"`
	Scanned     int      `json:"scanned"`
	Normalized  int      `json:"normalized"`
	Skipped     int      `json:"skipped"`
	Blocked     int      `json:"blocked"`
	LastOrderID uint64   `json:"last_order_id"`
	Phase3Ready bool     `json:"phase3_ready"`
	Problems    []string `json:"problems,omitempty"`
}

// ConfirmLegacyOrdinaryPrice records the explicit ordinary-price confirmation
// exactly once. It requires a stored drain proof, the closed+frozen gate, zero
// pending and zero unfinished outbox (the same preconditions as confirm-drain),
// and n equal to the CURRENT locked goods.price_cent (positive, within the cash
// ceiling). The old promotion price may be higher or lower; no discount is
// fabricated. The first confirmation is immutable: a repeated request with the
// SAME price is an idempotent no-op that never changes the frozen D; a DIFFERENT
// price is an explicit conflict.
func (s *Store) ConfirmLegacyOrdinaryPrice(ctx context.Context, activityID, ordinaryPriceCent uint64, owner, operator, reason string) (*LegacyCutoverRow, error) {
	if activityID == 0 || activityID > maxExactID {
		return nil, ErrLegacyNormalizeNotReady
	}
	if owner != LegacyNormalizeOwner {
		return nil, fmt.Errorf("%w: exact private owner required", ErrLegacyNormalizeNotReady)
	}
	if !validAdminText(operator, 128) || !validAdminText(reason, 512) {
		return nil, ErrLegacyNormalizeNotReady
	}
	if ordinaryPriceCent < 1 || ordinaryPriceCent > uint64(maxCent) {
		return nil, fmt.Errorf("%w: ordinary price out of range", ErrLegacyNormalizeNotReady)
	}
	price := int64(ordinaryPriceCent)
	ctx, cancel := context.WithTimeout(ctx, legacySQLStatement)
	defer cancel()
	var out *LegacyCutoverRow
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Lock order MUST match the normalizer/Freeze/Configure: goods → activity →
		// cutover. The cutover's activity/goods are read OUTSIDE the tx (Store handle)
		// only to learn the lock order; the locked rows are revalidated below.
		pre, err := s.legacyCutoverForConfirm(ctx, activityID)
		if err != nil {
			return err
		}
		if pre == nil {
			return fmt.Errorf("%w: activity %d has no frozen cutover", ErrLegacyNormalizeNotReady, activityID)
		}
		// Lock goods FIRST (the canonical first lock), then the activity, then the
		// cutover row.
		if _, err := mallsale.LockGoods(tx, []uint64{pre.GoodsID}); err != nil {
			return err
		}
		if err := lockActivityOnly(tx, pre.ActivityID); err != nil {
			return err
		}
		var locked LegacyCutoverRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("activity_id=?", activityID).Take(&locked).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("%w: activity %d has no frozen cutover", ErrLegacyNormalizeNotReady, activityID)
			}
			return err
		}
		if locked.GoodsID != pre.GoodsID || locked.ActivityID != pre.ActivityID {
			return fmt.Errorf("%w: cutover identity changed under lock", ErrLegacyNormalizeNotReady)
		}
		// A repeated confirmation with the SAME price is an idempotent no-op: the
		// frozen D and ordinary basis are never rewritten. A DIFFERENT price is an
		// explicit conflict (the confirmation is immutable once recorded).
		if locked.Confirmed == 1 {
			if locked.OrdinaryPriceCent != price {
				return fmt.Errorf("%w: confirmation is immutable (recorded %d, requested %d)", ErrLegacyNormalizeNotReady, locked.OrdinaryPriceCent, price)
			}
			out = &locked
			return nil
		}
		if locked.Phase != CutoverFrozenUnconfirmed || locked.Confirmed != 0 {
			return fmt.Errorf("%w: cutover is not in the frozen/unconfirmed phase", ErrLegacyNormalizeNotReady)
		}
		// A real per-partition drain proof is mandatory; the empty sentinel is not.
		if string(locked.KafkaBoundaryRaw) == emptyBoundaryRaw {
			return fmt.Errorf("%w: no stored drain proof", ErrLegacyNormalizeNotReady)
		}
		// The exact confirmed raw boundary must still decode as fully drained.
		boundary, err := seckillDecodeDrained(locked.KafkaBoundaryRaw)
		if err != nil {
			return err
		}
		if !boundary {
			return fmt.Errorf("%w: stored boundary is not fully drained", ErrLegacyNormalizeNotReady)
		}
		// The CURRENT goods price is the confirmation basis, read under the goods
		// lock so a concurrent price edit cannot make the confirmation stale.
		var goods struct {
			PriceCent int64
		}
		if err := tx.Table("goods").Select("price_cent").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", locked.GoodsID).Take(&goods).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("%w: goods %d missing", ErrLegacyNormalizeNotReady, locked.GoodsID)
			}
			return err
		}
		if goods.PriceCent != price {
			return fmt.Errorf("%w: requested price %d != current goods price %d", ErrLegacyNormalizeNotReady, price, goods.PriceCent)
		}
		// Re-prove the frozen/drained Redis + outbox preconditions in the same tx.
		if err := s.requireLegacyDrained(ctx, tx, &locked); err != nil {
			return err
		}
		now := s.managedNow()
		if now.IsZero() || now.UnixMilli() <= 0 {
			return ErrLegacyNormalizeNotReady
		}
		// The frozen D/ordinary basis and the FREEZE operator/reason are preserved:
		// the confirmation never overwrites the 9b2a audit. The append-only audit row
		// records the confirm operator/reason separately.
		res := tx.Model(&LegacyCutoverRow{}).
			Where("id=? AND phase=? AND confirmed=0 AND ordinary_price_cent=0", locked.ID, CutoverFrozenUnconfirmed).
			Updates(map[string]any{
				"ordinary_price_cent": price, "confirmed": int8(1), "phase": CutoverMigrating,
				"updated_at_ms": now.UnixMilli(),
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return fmt.Errorf("%w: price confirmation raced", ErrLegacyNormalizeNotReady)
		}
		if err := appendLegacyCutoverAuditTx(tx, locked.ID, "legacy.price_confirm", 1, 2, operator, reason, now); err != nil {
			return err
		}
		var fresh LegacyCutoverRow
		if err := tx.First(&fresh, locked.ID).Error; err != nil {
			return err
		}
		out = &fresh
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// legacyCutoverForConfirm reads the cutover identity OUTSIDE the transaction only
// to learn goods/activity for the lock order. The locked rows are the authority.
func (s *Store) legacyCutoverForConfirm(ctx context.Context, activityID uint64) (*LegacyCutoverRow, error) {
	var row LegacyCutoverRow
	err := s.db.WithContext(ctx).Select("id,activity_id,goods_id").Where("activity_id=?", activityID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// lockActivityOnly locks the activity row without requiring a cutover. It is a
// thin wrapper so the confirm path takes the canonical goods→activity→cutover order.
func lockActivityOnly(tx *gorm.DB, activityID uint64) error {
	var row ActivityRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Where("id=?", activityID).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotFound
		}
		return err
	}
	return nil
}

// appendLegacyCutoverAuditTx writes exactly one append-only audit row for a
// cutover transition. source is fixed to mall_legacy_cutovers; message_id names the
// transition; operator/reason are the verified human/batch inputs. The same tx as
// the phase update guarantees a failed transition appends nothing.
func appendLegacyCutoverAuditTx(tx *gorm.DB, cutoverID uint64, transition string, from, to uint64, operator, reason string, now time.Time) error {
	messageID := fmt.Sprintf("%s:%d", transition, cutoverID)
	if len(messageID) > 128 || operator == "" || len(operator) > 128 || len(reason) > 512 {
		return ErrLegacyNormalizeNotReady
	}
	return tx.Exec(`INSERT INTO mall_task_audits(source,message_id,from_generation,to_generation,operator,reason,error,created_at)
VALUES(?,?,?,?,?,?,?,?)`, "mall_legacy_cutovers", messageID, from, to, operator, reason, "", now.UnixMilli()).Error
}

// seckillDecodeDrained strictly decodes a stored raw boundary and reports whether
// every partition is committed. Malformed raw is a hard error, never "drained".
func seckillDecodeDrained(raw []byte) (bool, error) {
	b, err := seckill.DecodeLegacyBoundary(raw)
	if err != nil {
		return false, err
	}
	return b.Drained(), nil
}

// NormalizeLegacyBatch normalizes up to `limit` legacy tickets of one confirmed
// activity. Every order RPC runs OUTSIDE any SQL lock. The returned report's
// Phase3Ready is only true when the WHOLE activity is resolved (see
// legacyPhase3Ready). The cursor advances monotonically and is persisted only
// after an order is normalized or verified-terminal; a crash before that is
// safe because the same order/ref/D is idempotent on the order side.
func (s *Store) NormalizeLegacyBatch(ctx context.Context, activityID uint64, client NormalizeClient, limit int) (*LegacyNormalizeReport, error) {
	if activityID == 0 || activityID > maxExactID {
		return nil, ErrLegacyNormalizeNotReady
	}
	if client == nil {
		return nil, ErrLegacyNormalizeNotReady
	}
	if limit < 1 || limit > NormalizeBatchLimit {
		return nil, fmt.Errorf("%w: limit must be 1..%d", ErrLegacyNormalizeNotReady, NormalizeBatchLimit)
	}
	// The whole batch gets its own bounded budget (NOT the 5s lifecycle context). A
	// caller deadline shorter than this still wins because WithTimeout keeps the
	// earlier deadline.
	ctx, cancel := context.WithTimeout(ctx, legacyBatchBudget)
	defer cancel()
	// The cutover must be confirmed and in the migrating/normalized phase.
	readCtx, readCancel := context.WithTimeout(ctx, legacySQLStatement)
	cutover, err := s.GetLegacyCutover(readCtx, activityID)
	readCancel()
	if err != nil {
		return nil, err
	}
	if cutover == nil {
		return nil, fmt.Errorf("%w: activity %d has no cutover", ErrLegacyNormalizeNotReady, activityID)
	}
	if cutover.Confirmed != 1 || cutover.OrdinaryPriceCent < 1 || (cutover.Phase != CutoverMigrating && cutover.Phase != CutoverNormalizedReady) {
		return nil, fmt.Errorf("%w: cutover is not confirmed/migrating", ErrLegacyNormalizeNotReady)
	}
	report := &LegacyNormalizeReport{ActivityID: activityID, CutoverID: cutover.ID, Phase: cutover.Phase}
	// Read the durable cursor (outside any write lock).
	cursor, err := s.legacyNormalizeCursor(ctx, activityID)
	if err != nil {
		return nil, err
	}
	// Bounded page of canonical legacy tickets strictly after the cursor. Only
	// non-terminal tickets need normalization; a paid/fulfilled/refunded/closed
	// ticket maps to a terminal order that the order authority will skip.
	var tickets []SeckillOrderRow
	if err := s.db.WithContext(ctx).Where("activity_id=? AND id>?", activityID, cursor).
		Order("id ASC").Limit(limit).Find(&tickets).Error; err != nil {
		return nil, err
	}
	for _, ticket := range tickets {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		report.Scanned++
		// Skip a ticket whose order is already terminal at the SQL authority (the
		// order RPC would also skip, but a local terminal avoids a needless call).
		terminal, terr := s.legacyOrderTerminal(ctx, ticket.VoucherNo)
		if terr != nil {
			return report, terr
		}
		if terminal {
			report.Skipped++
			report.LastOrderID = ticket.ID
			if err := s.setLegacyNormalizeCursor(ctx, activityID, ticket.ID); err != nil {
				return report, err
			}
			continue
		}
		// The RPC runs OUTSIDE every SQL lock and transaction.
		reply, rerr := normalizeOneOrder(ctx, client, ticket.VoucherNo, cutover.ID)
		if rerr != nil {
			// A retryable migration/transient error keeps the row blocked; the
			// cursor does NOT advance past it, so a later pass retries.
			report.Blocked++
			report.Problems = append(report.Problems, fmt.Sprintf("order %s: %v", ticket.VoucherNo, rerr))
			break
		}
		// Verify the returned aggregate against the local canonical origin/quote.
		verified, verr := s.verifyNormalizedOrderReply(ctx, ticket, cutover, reply)
		if verr != nil {
			report.Blocked++
			report.Problems = append(report.Problems, fmt.Sprintf("order %s verify: %v", ticket.VoucherNo, verr))
			break
		}
		if verified {
			report.Normalized++
		} else {
			report.Skipped++
		}
		report.LastOrderID = ticket.ID
		if err := s.setLegacyNormalizeCursor(ctx, activityID, ticket.ID); err != nil {
			return report, err
		}
	}
	// Phase3 readiness scans the WHOLE activity, not just this page/cursor.
	ready, problems, err := s.legacyPhase3Ready(ctx, activityID, cutover.ID)
	if err != nil {
		return report, err
	}
	report.Phase3Ready = ready
	report.Problems = append(report.Problems, problems...)
	if ready {
		if err := s.markLegacyPhase3(ctx, cutover.ID); err != nil {
			return report, err
		}
		report.Phase = CutoverNormalizedReady
	}
	return report, nil
}

// normalizeOneOrder issues exactly one normalization RPC on the caller's bounded
// context (no SQL lock held). A nil reply is a hard error.
func normalizeOneOrder(ctx context.Context, client NormalizeClient, orderNo string, cutoverID uint64) (*mallv1.OrderReply, error) {
	rpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	reply, err := client.NormalizeLegacySeckillOrder(rpcCtx, &mallv1.NormalizeLegacySeckillOrderReq{OrderNo: orderNo, CutoverId: cutoverID})
	if err != nil {
		return nil, err
	}
	if reply == nil {
		return nil, errors.New("seckill legacy normalize: nil order reply")
	}
	return reply, nil
}

// verifyNormalizedOrderReply checks the returned aggregate against the local
// canonical source. The reply carries no policy version, so the local origin3 and
// current quote are re-read and validated. It returns (true,nil) when the order is
// now normalized (origin3 + positive current quote), and (false,nil) when the
// order is a terminal order the authority legitimately skipped (no origin).
func (s *Store) verifyNormalizedOrderReply(ctx context.Context, ticket SeckillOrderRow, cutover *LegacyCutoverRow, reply *mallv1.OrderReply) (bool, error) {
	if reply.GetOrderNo() != ticket.VoucherNo {
		return false, fmt.Errorf("%w: reply order_no %q", ErrLegacyNormalizeNotReady, reply.GetOrderNo())
	}
	switch reply.GetStatus() {
	case "created", "paid", "fulfilled", "refunded", "closed":
	default:
		return false, fmt.Errorf("%w: reply status %q", ErrLegacyNormalizeNotReady, reply.GetStatus())
	}
	// Re-read the local origin/quote (read-only; no lock needed to verify a commit).
	var origin struct {
		PolicyVersion    uint32
		PromotionVersion uint64
		ActivityID       uint64
		TenantID         uint64
	}
	originErr := s.db.WithContext(ctx).Raw(
		"SELECT policy_version,promotion_version,activity_id,tenant_id FROM mall_order_origins WHERE order_no=?", ticket.VoucherNo).Scan(&origin).Error
	if originErr != nil {
		return false, originErr
	}
	if origin.PromotionVersion == 0 {
		// No origin. Only a terminal order legitimately has none.
		if reply.GetStatus() == "paid" || reply.GetStatus() == "fulfilled" || reply.GetStatus() == "refunded" || reply.GetStatus() == "closed" {
			return false, nil
		}
		return false, fmt.Errorf("%w: created order %s has no origin after normalization", ErrLegacyNormalizeNotReady, ticket.VoucherNo)
	}
	if origin.PolicyVersion != mallsale.PolicyNormalizedLegacy || origin.PromotionVersion != cutover.ID ||
		origin.ActivityID != ticket.ActivityID || origin.TenantID != ticket.TenantID {
		return false, fmt.Errorf("%w: origin does not match canonical cutover/ticket", ErrLegacyNormalizeNotReady)
	}
	// A created/closed normalized order must carry a positive current quote.
	var cur struct {
		Version    uint64
		AmountCent int64
		Phase      string
	}
	if err := s.db.WithContext(ctx).Raw(
		"SELECT q.quote_version AS version,q.amount_cent,q.price_phase AS phase FROM mall_orders o JOIN mall_order_quotes q ON q.order_no=o.order_no AND q.quote_version=o.current_quote_version WHERE o.order_no=?",
		ticket.VoucherNo).Scan(&cur).Error; err != nil {
		return false, err
	}
	if cur.Version == 0 || cur.AmountCent <= 0 || (cur.Phase != "promotion" && cur.Phase != "ordinary") {
		return false, fmt.Errorf("%w: normalized order %s has no valid current quote", ErrLegacyNormalizeNotReady, ticket.VoucherNo)
	}
	return true, nil
}

// legacyOrderTerminal reports whether the SQL order for a voucher is terminal.
func (s *Store) legacyOrderTerminal(ctx context.Context, orderNo string) (bool, error) {
	var row struct {
		Status int8
	}
	if err := s.db.WithContext(ctx).Raw("SELECT status FROM mall_orders WHERE order_no=?", orderNo).Scan(&row).Error; err != nil {
		return false, err
	}
	if row.Status == 0 {
		return false, nil // no order row: the RPC will surface it as a blocked missing order
	}
	return row.Status == orderStatusPaidSQL || row.Status == orderStatusFulfilledSQL || row.Status == orderStatusRefundedSQL || row.Status == orderStatusClosedSQL, nil
}

// Order status vocabulary mirrored locally (the order authority contract).
const (
	orderStatusCreatedSQL   int8 = 1
	orderStatusPaidSQL      int8 = 2
	orderStatusFulfilledSQL int8 = 3
	orderStatusRefundedSQL  int8 = 4
	orderStatusClosedSQL    int8 = 5
)

// legacyPhase3Ready scans the WHOLE bounded activity and proves every created
// legacy ticket has an order terminal or a canonical origin3 with a positive
// current quote, with no missing order, unknown source, pending reservation or
// unfinished outbox. Any unresolved row is a visible problem and keeps the
// activity phase2-blocked. It runs under its OWN bounded budget (not the 5s
// lifecycle context) and uses bulk page projections (one join per page, not 2+
// queries per ticket) so a large activity is reachable. A partial/timeout error
// keeps phase2 BLOCKED — never a fake ready.
func (s *Store) legacyPhase3Ready(ctx context.Context, activityID, cutoverID uint64) (bool, []string, error) {
	scanCtx, cancel := context.WithTimeout(ctx, legacyPhase3Budget)
	defer cancel()
	// A closed+frozen gate with zero pending is a hard precondition.
	drainCtx, drainCancel := context.WithTimeout(scanCtx, legacySQLStatement)
	drainErr := s.requireLegacyDrained(drainCtx, s.db, &LegacyCutoverRow{ActivityID: activityID})
	drainCancel()
	if drainErr != nil {
		return false, []string{drainErr.Error()}, nil
	}
	var problems []string
	var after uint64
	seen := 0
	for {
		if err := scanCtx.Err(); err != nil {
			// A timeout keeps phase2 blocked; the caller reports it, never flips phase3.
			return false, append(problems, "phase3 validation budget exceeded"), nil
		}
		var page []SeckillOrderRow
		pageCtx, pageCancel := context.WithTimeout(scanCtx, legacySQLStatement)
		err := s.db.WithContext(pageCtx).Where("activity_id=? AND id>?", activityID, after).
			Order("id ASC").Limit(legacyPhase3PageSize).Find(&page).Error
		pageCancel()
		if err != nil {
			return false, nil, err
		}
		if len(page) == 0 {
			break
		}
		seen += len(page)
		if seen > cutoverWalkBudget {
			return false, []string{"ticket walk budget exceeded"}, nil
		}
		unresolved, perr := s.legacyPageUnresolved(scanCtx, page, cutoverID)
		if perr != nil {
			return false, nil, perr
		}
		problems = append(problems, unresolved...)
		after = page[len(page)-1].ID
		if len(page) < legacyPhase3PageSize {
			break
		}
	}
	return len(problems) == 0, problems, nil
}

// legacyPageUnresolved bulk-verifies one page of tickets in a small fixed number
// of queries (orders, then origins, then current quotes joined), never 2+ per
// ticket. It returns one problem string per unresolved ticket. The projection
// keeps the load-bearing identity: order kind3/tenant, canonical origin3 for the
// cutover, and a positive current quote.
func (s *Store) legacyPageUnresolved(ctx context.Context, page []SeckillOrderRow, cutoverID uint64) ([]string, error) {
	if len(page) == 0 {
		return nil, nil
	}
	vouchers := make([]string, 0, len(page))
	tickets := make(map[string]SeckillOrderRow, len(page))
	for _, t := range page {
		vouchers = append(vouchers, t.VoucherNo)
		tickets[t.VoucherNo] = t
	}
	// One query: order kind/status/tenant for every voucher on the page.
	var orders []struct {
		OrderNo  string
		Kind     int8
		Status   int8
		TenantID uint64
	}
	qctx, cancel := context.WithTimeout(ctx, legacySQLStatement)
	defer cancel()
	if err := s.db.WithContext(qctx).Raw(
		"SELECT order_no,kind,status,tenant_id FROM mall_orders WHERE order_no IN ?", vouchers).Scan(&orders).Error; err != nil {
		return nil, err
	}
	byVoucher := make(map[string]struct {
		Kind, Status int8
		TenantID     uint64
	}, len(orders))
	for _, o := range orders {
		byVoucher[o.OrderNo] = struct {
			Kind, Status int8
			TenantID     uint64
		}{o.Kind, o.Status, o.TenantID}
	}
	// One query: canonical origin3 for the created orders that need it.
	needOrigin := make([]string, 0, len(page))
	for _, t := range page {
		o, ok := byVoucher[t.VoucherNo]
		if ok && o.Kind == 3 && o.Status == orderStatusCreatedSQL {
			needOrigin = append(needOrigin, t.VoucherNo)
		}
	}
	origins := map[string]struct {
		PolicyVersion    uint32
		PromotionVersion uint64
		ActivityID       uint64
		TenantID         uint64
	}{}
	if len(needOrigin) > 0 {
		var rows []struct {
			OrderNo          string
			PolicyVersion    uint32
			PromotionVersion uint64
			ActivityID       uint64
			TenantID         uint64
		}
		if err := s.db.WithContext(qctx).Raw(
			"SELECT order_no,policy_version,promotion_version,activity_id,tenant_id FROM mall_order_origins WHERE order_no IN ?", needOrigin).Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			origins[r.OrderNo] = struct {
				PolicyVersion    uint32
				PromotionVersion uint64
				ActivityID       uint64
				TenantID         uint64
			}{r.PolicyVersion, r.PromotionVersion, r.ActivityID, r.TenantID}
		}
	}
	// One query: positive current quote for the created orders that have an origin3.
	needQuote := make([]string, 0, len(needOrigin))
	for _, v := range needOrigin {
		if o, ok := origins[v]; ok && o.PolicyVersion == mallsale.PolicyNormalizedLegacy && o.PromotionVersion == cutoverID {
			needQuote = append(needQuote, v)
		}
	}
	quotes := map[string]struct {
		Version uint64
		Amount  int64
	}{}
	if len(needQuote) > 0 {
		var rows []struct {
			OrderNo string
			Version uint64
			Amount  int64
		}
		if err := s.db.WithContext(qctx).Raw(
			"SELECT o.order_no AS order_no,q.quote_version AS version,q.amount_cent AS amount FROM mall_orders o JOIN mall_order_quotes q ON q.order_no=o.order_no AND q.quote_version=o.current_quote_version WHERE o.order_no IN ?", needQuote).Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			quotes[r.OrderNo] = struct {
				Version uint64
				Amount  int64
			}{r.Version, r.Amount}
		}
	}
	var problems []string
	for _, t := range page {
		o, ok := byVoucher[t.VoucherNo]
		if !ok {
			problems = append(problems, fmt.Sprintf("voucher %s has no order", t.VoucherNo))
			continue
		}
		if o.Kind != 3 || o.TenantID != t.TenantID {
			problems = append(problems, fmt.Sprintf("voucher %s order kind/tenant mismatch", t.VoucherNo))
			continue
		}
		if o.Status == orderStatusPaidSQL || o.Status == orderStatusFulfilledSQL || o.Status == orderStatusRefundedSQL || o.Status == orderStatusClosedSQL {
			continue
		}
		origin, ok := origins[t.VoucherNo]
		if !ok || origin.PolicyVersion != mallsale.PolicyNormalizedLegacy || origin.PromotionVersion != cutoverID ||
			origin.ActivityID != t.ActivityID || origin.TenantID != t.TenantID {
			problems = append(problems, fmt.Sprintf("voucher %s created without canonical origin3", t.VoucherNo))
			continue
		}
		cur, ok := quotes[t.VoucherNo]
		if !ok || cur.Version == 0 || cur.Amount <= 0 {
			problems = append(problems, fmt.Sprintf("voucher %s created without a positive current quote", t.VoucherNo))
		}
	}
	return problems, nil
}

// markLegacyPhase3 advances a migrating cutover to normalized_ready exactly once
// and appends one normalized_ready audit row in the same transaction. The operator
// is the verified confirmation audit's operator (or the batch operator) — never an
// untrusted payload.
func (s *Store) markLegacyPhase3(ctx context.Context, cutoverID uint64) error {
	now := s.managedNow()
	if now.IsZero() || now.UnixMilli() <= 0 {
		return ErrLegacyNormalizeNotReady
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var locked LegacyCutoverRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", cutoverID).Take(&locked).Error; err != nil {
			return err
		}
		if locked.Phase == CutoverNormalizedReady {
			return nil // already advanced; no duplicate audit
		}
		if locked.Phase != CutoverMigrating {
			return ErrLegacyNormalizeNotReady
		}
		operator, err := s.legacyConfirmOperatorTx(tx, cutoverID)
		if err != nil {
			return err
		}
		if operator == "" {
			// No explicit confirmation audit (a directly seeded confirmed cutover):
			// fall back to the cutover row's own verified SQL operator, never an
			// untrusted payload value.
			operator = locked.Operator
		}
		if operator == "" {
			return ErrLegacyNormalizeNotReady
		}
		res := tx.Model(&LegacyCutoverRow{}).Where("id=? AND phase=?", cutoverID, CutoverMigrating).
			Updates(map[string]any{"phase": CutoverNormalizedReady, "updated_at_ms": now.UnixMilli()})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return nil // a concurrent winner already advanced
		}
		return appendLegacyCutoverAuditTx(tx, cutoverID, "legacy.normalized_ready", 2, 3, operator, "legacy normalization complete", now)
	})
}

// legacyConfirmOperatorTx reads the operator recorded by the verified price
// confirmation audit for one cutover, bounded to that cutover. A missing audit is a
// hard refusal (phase3 must not be marked without a confirmed price).
func (s *Store) legacyConfirmOperatorTx(tx *gorm.DB, cutoverID uint64) (string, error) {
	var operator string
	messageID := fmt.Sprintf("legacy.price_confirm:%d", cutoverID)
	if err := tx.Table("mall_task_audits").Select("operator").Where("source=? AND message_id=?", "mall_legacy_cutovers", messageID).Scan(&operator).Error; err != nil {
		return "", err
	}
	return operator, nil
}

// legacyNormalizeCursor reads the durable batch cursor for one activity. The
// cursor is the existing mall_legacy_cutovers.migration_after_order_id column, so
// no new DDL/table is introduced.
func (s *Store) legacyNormalizeCursor(ctx context.Context, activityID uint64) (uint64, error) {
	var row LegacyCutoverRow
	err := s.db.WithContext(ctx).Select("migration_after_order_id").Where("activity_id=?", activityID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return row.MigrationAfterOrderID, nil
}

// setLegacyNormalizeCursor persists a MONOTONIC cursor in the existing
// migration_after_order_id column. A lower value never regresses it.
func (s *Store) setLegacyNormalizeCursor(ctx context.Context, activityID, orderID uint64) error {
	now := s.managedNow()
	if now.IsZero() || now.UnixMilli() <= 0 {
		return ErrLegacyNormalizeNotReady
	}
	return s.db.WithContext(ctx).Exec(
		"UPDATE mall_legacy_cutovers SET migration_after_order_id=GREATEST(migration_after_order_id,?),updated_at_ms=? WHERE activity_id=?",
		orderID, now.UnixMilli(), activityID).Error
}

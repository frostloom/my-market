package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	mysqldrv "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/frostloom/my-market/pkg/mallerr"
)

const (
	orderKindSeckill      int8 = 3
	seckillPaymentTimeout      = 15 * time.Minute
	// Match the reservation Lua exact-ID/cash ceilings. No unsafe Lua/credit amounts.
	seckillMaxExactID uint64 = 1<<53 - 1
	seckillMaxCent    int64  = 99999999999999
)

// validSeckillVoucher accepts both reservation shapes for read/replay paths
// (managed S and legacy M). New legacy creation uses requireLegacySeckillVoucher
// below; a random all-zero 000000 suffix is rejected in both.
func validSeckillVoucher(v string) bool {
	if len(v) != 21 || (v[0] != 'M' && v[0] != 'S') {
		return false
	}
	for _, c := range v[1:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	if _, err := time.Parse("20060102150405", v[1:15]); err != nil {
		return false
	}
	if v[15:] == "000000" {
		return false
	}
	if v[0] == 'S' {
		seq := 0
		for _, c := range v[15:] {
			seq = seq*10 + int(c-'0')
		}
		return seq >= 1 && seq <= 999999
	}
	return true
}

// requireLegacySeckillVoucher is the legacy create gate: policy0/1 creation must
// carry an M voucher. An S voucher is managed-only and is refused before SQL so
// it can never anchor a legacy kind3 order that a later managed acceptance
// would collide with.
func requireLegacySeckillVoucher(v string) bool {
	return len(v) == 21 && v[0] == 'M' && validSeckillVoucher(v)
}

func validateSeckillSnapshot(tenantID uint64, voucher string, goodsID uint64, priceCent, faceCent, bonusCent int64, itemType int8) error {
	// This is the legacy (policy0/1) create path: only an M voucher is valid.
	if !requireLegacySeckillVoucher(voucher) || tenantID == 0 || tenantID > seckillMaxExactID || goodsID == 0 || goodsID > seckillMaxExactID {
		return mallerr.E(mallerr.CodeInvalidParam, false, "秒杀凭证或 ID 无效")
	}
	// Free seckill is unsupported because the existing payment contract requires amount > 0.
	if priceCent < 1 || priceCent > seckillMaxCent || faceCent < 0 || faceCent > seckillMaxCent || bonusCent < 0 || bonusCent > seckillMaxCent || (itemType != typeGeneral && itemType != typeCredit) {
		return mallerr.E(mallerr.CodeInvalidParam, false, "秒杀金额或履约类型无效")
	}
	// Subtraction validates the credit total without overflowing signed arithmetic.
	// A payable credit order must also carry positive fulfillment value.
	if itemType == typeCredit && (faceCent > seckillMaxCent-bonusCent || (faceCent == 0 && bonusCent == 0)) {
		return mallerr.E(mallerr.CodeInvalidParam, false, "秒杀入账金额须为正且不越界")
	}
	return nil
}

// CreateSeckillOrder consumes a trusted immutable snapshot; never reads or writes
// goods.stock. A voucher is global, not tenant-scoped: every replay (including a
// concurrent duplicate INSERT winner) must match ownership and the entire snapshot.
// Conservative time policy: persist order creation time, unchanged on replay.
// Queue delays therefore extend, never prematurely shorten, the payment window.
//
// Residual (M2): voucher numbers and ordinary order numbers share the
// M+14+6 format, and this lookup is by order_no alone. If a same-second ordinary
// order happened to take the exact voucher string, the kind guard below would
// keep reporting a snapshot conflict and the create intent would quarantine with
// no automatic convergence. Fixing it means changing the reserved voucher format
// or the global order-number protocol, so it is disclosed, not patched here.
func (s *Store) CreateSeckillOrder(ctx context.Context, tenantID uint64, voucher string, goodsID uint64, priceCent, faceCent, bonusCent int64, itemType int8) (*Order, error) {
	if err := validateSeckillSnapshot(tenantID, voucher, goodsID, priceCent, faceCent, bonusCent, itemType); err != nil {
		return nil, err
	}
	var out *Order
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row orderRow
		err := tx.Where("order_no = ?", voucher).First(&row).Error
		if err == nil {
			out, err = matchSeckillOrder(tx, &row, tenantID, voucher, goodsID, priceCent, faceCent, bonusCent, itemType)
			return err
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("mall-order: load seckill order: %w", err)
		}
		now := time.Now().Truncate(time.Millisecond)
		row = orderRow{OrderNo: voucher, TenantID: tenantID, Status: orderStatusCreated, AmountCent: priceCent, IdemKey: "seckill:" + voucher, Kind: orderKindSeckill, CreatedAt: now, UpdatedAt: now}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		item := orderItemRow{OrderID: row.ID, OrderNo: voucher, LineNo: 1, Type: itemType, GoodsID: goodsID, Qty: 1, PriceSnapshotCent: priceCent, FaceValueCent: faceCent, BonusCent: bonusCent, RefPlanID: 0, CreatedAt: now}
		if err := tx.Create(&item).Error; err != nil {
			return fmt.Errorf("mall-order: insert seckill snapshot: %w", err)
		}
		out = seckillOrderAggregate(&row, []orderItemRow{item})
		return nil
	})
	if err == nil {
		return out, nil
	}
	var duplicate *mysqldrv.MySQLError
	if !errors.As(err, &duplicate) || duplicate.Number != mysqlErrDupEntry {
		return nil, err
	}
	// The failed transaction is rolled back before this new committed-winner read,
	// avoiding REPEATABLE READ's earlier absence snapshot. No overwrite/new voucher.
	var winner orderRow
	if err := s.db.WithContext(ctx).Where("order_no = ?", voucher).First(&winner).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, seckillSnapshotConflict()
		}
		return nil, fmt.Errorf("mall-order: reread seckill winner: %w", err)
	}
	return matchSeckillOrder(s.db.WithContext(ctx), &winner, tenantID, voucher, goodsID, priceCent, faceCent, bonusCent, itemType)
}

func seckillSnapshotConflict() error {
	return mallerr.E(mallerr.CodeIdempotencyConflict, false, "秒杀凭证已绑定不同订单快照")
}

func matchSeckillOrder(db *gorm.DB, row *orderRow, tenantID uint64, voucher string, goodsID uint64, priceCent, faceCent, bonusCent int64, itemType int8) (*Order, error) {
	if row.Kind != orderKindSeckill || row.OrderNo != voucher || row.TenantID != tenantID || row.AmountCent != priceCent || row.IdemKey != "seckill:"+voucher {
		return nil, seckillSnapshotConflict()
	}
	var items []orderItemRow
	if err := db.Where("order_id = ?", row.ID).Find(&items).Error; err != nil {
		return nil, fmt.Errorf("mall-order: read seckill snapshot: %w", err)
	}
	if len(items) != 1 {
		return nil, seckillSnapshotConflict()
	}
	i := items[0]
	if i.OrderID != row.ID || i.OrderNo != voucher || i.LineNo != 1 || i.Type != itemType || i.GoodsID != goodsID || i.Qty != 1 || i.PriceSnapshotCent != priceCent || i.FaceValueCent != faceCent || i.BonusCent != bonusCent || i.RefPlanID != 0 {
		return nil, seckillSnapshotConflict()
	}
	return seckillOrderAggregate(row, items), nil
}

// Snapshot-only assembly deliberately avoids loading mutable goods for authority
// creation/replay. Public GetOrder still provides its existing goods enrichment.
func seckillOrderAggregate(row *orderRow, items []orderItemRow) *Order {
	return assembleOrder(row, itemRowsToFull(items, nil))
}

func (s *Store) SeckillOrderState(ctx context.Context, orderNo string) (exists bool, status string, closedReason string, kind int8, err error) {
	if !validSeckillVoucher(orderNo) {
		return false, "", "", 0, mallerr.E(mallerr.CodeInvalidParam, false, "订单号无效")
	}
	probe, found, perr := s.loadManagedProbe(ctx, "order_no = ?", orderNo)
	if perr != nil {
		return false, "", "", 0, perr
	}
	if found && (probe.managedMarker || probe.CurrentQuoteVersion > 0) {
		if !s.managedReady() {
			return false, "", "", 0, ErrQuoteNotReady
		}
		ord, rerr := s.getOrderManaged(ctx, probe.TenantID, orderNo)
		if rerr != nil {
			return false, "", "", 0, rerr
		}
		row := orderRow{Status: orderStatusByName(ord.Status), ClosedReason: closedReasonCode(ord.ClosedReason)}
		return true, ord.Status, seckillClosedReason(&row), ord.Kind, nil
	}
	var row orderRow
	if err := s.db.WithContext(ctx).Where("order_no = ?", orderNo).First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, "", "", 0, nil
		}
		return false, "", "", 0, fmt.Errorf("mall-order: seckill state: %w", err)
	}
	return true, statusName(row.Status), seckillClosedReason(&row), row.Kind, nil
}

func seckillClosedReason(row *orderRow) string {
	if row.Status == orderStatusClosed {
		return closedReasonName(row.ClosedReason)
	}
	return ""
}

// orderStatusByName is the string -> int8 inverse used when assembling a
// managed status projection for the legacy-shaped helpers above.
func orderStatusByName(name string) int8 {
	switch name {
	case "created":
		return orderStatusCreated
	case "paid":
		return orderStatusPaid
	case "fulfilled":
		return orderStatusFulfilled
	case "refunded":
		return orderStatusRefunded
	case "closed":
		return orderStatusClosed
	default:
		return 0
	}
}

// closedReasonCode is the string -> int8 inverse for closed_reason.
func closedReasonCode(name string) int8 {
	switch name {
	case "timeout":
		return closedReasonTimeout
	case "user":
		return closedReasonUser
	default:
		return 0
	}
}

// ExpireSeckillOrder is the only kind=3 expiry authority. The same order row lock
// as MarkPaidTx serializes payment vs expiry. Never restocks goods here: only the
// downstream seckill timeout outbox may return the reserved Redis unit.
func (s *Store) ExpireSeckillOrder(ctx context.Context, orderNo string) (expired bool, status, closedReason string, err error) {
	if !validSeckillVoucher(orderNo) {
		return false, "", "", mallerr.E(mallerr.CodeInvalidParam, false, "订单号无效")
	}
	// Managed orders use the current quote's D+30min authority; a managed marker
	// seen while the switch is off must not be expired by the legacy 15min rule.
	probe, found, perr := s.loadManagedProbe(ctx, "order_no=?", orderNo)
	if perr != nil {
		return false, "", "", perr
	}
	if found && (probe.managedMarker || probe.CurrentQuoteVersion > 0) {
		if !s.managedReady() {
			return false, "", "", ErrQuoteNotReady
		}
		return s.expireManaged(ctx, orderNo)
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// A legacy kind3 order of a frozen/cutover activity that is not yet
		// normalized must not be expired by the 15-minute scan. The prefix locks
		// goods→activity→cutover BEFORE the order row so a concurrent freeze and
		// this expiry are serialized; the gate is then re-evaluated from CURRENT
		// rows because a normalization may win while the probe looked legacy.
		if _, err := s.lockLegacyTradePrefixTx(ctx, tx, orderNo); err != nil {
			return err
		}
		var row orderRow
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no = ?", orderNo).First(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("mall-order: lock seckill expiry: %w", err)
		}
		status, closedReason = statusName(row.Status), seckillClosedReason(&row)
		if row.Kind != orderKindSeckill {
			return mallerr.E(mallerr.CodeOrderStateInvalid, false, "非秒杀订单不支持秒杀过期")
		}
		if err := s.recheckLegacyMigrationGate(ctx, tx, orderNo); err != nil {
			return err
		}
		now := time.Now()
		// Even a corrupt/early closed(timeout) row must not authorize premature restock.
		if row.CreatedAt.IsZero() || now.Before(row.CreatedAt.Add(seckillPaymentTimeout)) {
			return nil
		}
		if row.Status == orderStatusClosed && row.ClosedReason == closedReasonTimeout {
			expired = true
			return nil
		}
		if row.Status != orderStatusCreated {
			return nil
		}
		res := tx.Exec("UPDATE mall_orders SET status = ?, closed_reason = ?, closed_at = ? WHERE order_no = ? AND kind = ? AND status = ?",
			orderStatusClosed, closedReasonTimeout, now, orderNo, orderKindSeckill, orderStatusCreated)
		if res.Error != nil {
			return fmt.Errorf("mall-order: expire seckill: %w", res.Error)
		}
		if res.RowsAffected != 1 {
			return fmt.Errorf("mall-order: locked seckill expiry did not update one row")
		}
		expired, status, closedReason = true, "closed", "timeout"
		return nil
	})
	if err != nil {
		expired = false
	}
	return
}

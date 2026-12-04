package main

// legacy_migration_gate.go: Task9b2b admission gates for legacy-M kind3 orders
// whose activity has a frozen/cutover record but whose origin has not been
// normalized yet.
//
// The gate is consulted at the START of every legacy trade/payment/expiry path
// for a kind3 order that carries no immutable origin. It reuses MALL_50003
// (HTTP 503 / gRPC Unavailable, retryable=true) with the operator-facing
// "旧秒杀订单迁移中，请稍后重试" message; no new global error code is added.
//
// The lock-free probe is only routing: after the goods→activity→cutover→order
// prefix locks the gate is re-evaluated from CURRENT rows, because a concurrent
// normalization may win between the probe and the lock. A gate that is still
// pending returns a retryable migration error; the caller never processes the
// old amount or a fake callback.

import (
	"context"
	"errors"
	"fmt"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallsale"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrLegacyMigrationPending is the sentinel wrapped by the retryable
// MALL_50003 migration error. Callers/tests match it with errors.Is.
var ErrLegacyMigrationPending = errors.New("mall-order: legacy seckill order migration pending")

// ErrLegacyNotReady is the typed retryable not-ready error for a normalization
// entry whose deployment switches/layout are incomplete. It maps to MALL_50003
// (HTTP 503 / gRPC Unavailable, retryable=true) instead of a plain internal error.
var ErrLegacyNotReady = mallerr.E(mallerr.CodeUpstreamUnavailable, true,
	"旧秒杀订单迁移能力未就绪，请稍后重试")

// legacyMigrationPendingError builds the typed retryable migration error. It
// reuses MALL_50003 so HTTP/gRPC mapping stays the established 503/Unavailable.
func legacyMigrationPendingError(orderNo string) error {
	return fmt.Errorf("%w: %w", ErrLegacyMigrationPending,
		mallerr.E(mallerr.CodeUpstreamUnavailable, true, "旧秒杀订单迁移中，请稍后重试: %s", orderNo))
}

// recheckLegacyMigrationGate re-evaluates the migration gate AFTER the
// goods→activity→cutover prefix and the order row lock are held. The locked order
// row is the authority: a positive current quote version OR any origin appearing
// under a CURRENT (locking) read means a concurrent normalization already moved the
// order onto the controlled core, so the legacy body must NOT continue — it returns
// the retryable migration sentinel and the next call routes to the controlled core.
//
// The origin probe runs on the caller's transaction AFTER the order lock (a locking
// read), never as an unlocked Store-consistent read, so it observes a normalization
// that committed while the unlocked probe still looked legacy.
func (s *Store) recheckLegacyMigrationGate(ctx context.Context, tx *gorm.DB, orderNo string) error {
	var order managedOrderRow
	if err := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", orderNo).Take(&order).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在: %s", orderNo)
		}
		return err
	}
	if order.Kind != orderKindSeckill {
		return nil
	}
	complete, err := s.quoteLayoutComplete(ctx)
	if err != nil {
		return err
	}
	if !complete {
		return nil // old physical layout: no origin possible, keep legacy behaviour
	}
	// A positive current version means the order is already normalized.
	if order.CurrentQuoteVersion > 0 {
		return legacyMigrationPendingError(orderNo)
	}
	// Any origin under a CURRENT locking read also means normalization won.
	var origin quoteOriginRow
	originErr := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", orderNo).Take(&origin).Error
	if originErr == nil {
		return legacyMigrationPendingError(orderNo)
	}
	if !errors.Is(originErr, gorm.ErrRecordNotFound) {
		return originErr
	}
	// Still legacy: gate on the activity's cutover phase.
	activityID, err := s.legacyTicketActivityID(ctx, orderNo)
	if err != nil {
		return err
	}
	if activityID == 0 {
		// No legacy ticket (order-only legacy fixtures). Absence is NOT an invented
		// activity and must not gate: the legacy behavior is preserved exactly.
		return nil
	}
	pending, err := s.pendingLegacyMigration(ctx, activityID)
	if err != nil {
		return err
	}
	if pending {
		return legacyMigrationPendingError(orderNo)
	}
	return nil
}

// orderKindProbe reads an order's kind on the Store's own handle (outside the
// caller transaction), so it never establishes the transaction's REPEATABLE READ
// view before the order row lock. found=false means no such order.
func (s *Store) orderKindProbe(ctx context.Context, orderNo string) (int8, error) {
	var row struct {
		Kind int8
	}
	err := s.db.WithContext(ctx).Raw("SELECT kind FROM mall_orders WHERE order_no=?", orderNo).Scan(&row).Error
	if err != nil {
		return 0, err
	}
	return row.Kind, nil
}

// legacyTicketActivityID is the lock-free variant used to choose the goods→
// activity→cutover lock prefix before taking any order lock.
func (s *Store) legacyTicketActivityID(ctx context.Context, orderNo string) (uint64, error) {
	var row struct {
		ActivityID uint64
	}
	err := s.db.WithContext(ctx).Table("seckill_orders").Select("activity_id").Where("voucher_no=?", orderNo).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return row.ActivityID, nil
}

// lockLegacyTradePrefixTx takes the goods→activity→cutover locks for a legacy
// kind3 order BEFORE the legacy body locks the order row. It is used by
// BeginPayment/MarkPaid/Expire so a freeze and a payment/expiry are serialized on
// the same goods/activity/cutover rows. When the activity has no cutover row the
// goods/activity locks still serialize a future freeze.
//
// Every probe here reads OUTSIDE the caller's transaction (on the Store's own
// handle): issuing a consistent read inside the transaction would establish its
// REPEATABLE READ view BEFORE the order row lock, making a concurrently committed
// in-flight payment/trade invisible and breaking single-in-flight serialization.
// The locked activity is re-read as the authority below.
func (s *Store) lockLegacyTradePrefixTx(ctx context.Context, tx *gorm.DB, orderNo string) (uint64, error) {
	activityID, err := s.legacyTicketActivityID(ctx, orderNo)
	if err != nil {
		return 0, err
	}
	if activityID == 0 {
		return 0, nil
	}
	// A lock-free activity read only learns the goods id for the lock order; the
	// activity is re-read under the goods lock as the authority.
	var pre mallsale.Activity
	if err := s.db.WithContext(ctx).Where("id=?", activityID).Take(&pre).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, fmt.Errorf("%w: activity %d missing", ErrQuoteCorrupt, activityID)
		}
		return 0, err
	}
	// Lock goods first (the same first lock the freeze takes), then the activity,
	// then any cutover row.
	if _, err := mallsale.LockGoodsLean(tx, []uint64{pre.GoodsID}); err != nil {
		return 0, err
	}
	var act mallsale.Activity
	if err := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", activityID).Take(&act).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, fmt.Errorf("%w: activity %d missing", ErrQuoteCorrupt, activityID)
		}
		return 0, err
	}
	if act.GoodsID != pre.GoodsID {
		return 0, fmt.Errorf("%w: activity goods changed under lock", ErrQuoteCorrupt)
	}
	if _, err := s.lockLegacyCutoverByActivityTx(ctx, tx, activityID); err != nil {
		return 0, err
	}
	return activityID, nil
}

// lockLegacyCutoverByActivityTx locks the cutover row for one activity when the
// table exists and the row is present. A missing table/row returns (nil,nil): old
// physical schemas keep working and no missing-table query is issued.
func (s *Store) lockLegacyCutoverByActivityTx(ctx context.Context, tx *gorm.DB, activityID uint64) (*legacyCutoverRow, error) {
	present, err := s.cutoverTablePresent(ctx)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, nil
	}
	var row legacyCutoverRow
	err = tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("activity_id=?", activityID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	mysqldrv "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

type PersistResult int

const (
	Persisted PersistResult = iota + 1
	AlreadyPersisted
	BuyerConflict
)

var (
	ErrInvalidEvent    = errors.New("seckill persist: invalid event")
	ErrVoucherConflict = errors.New("seckill persist: voucher immutable snapshot conflict")
	ErrStockCeiling    = errors.New("seckill persist: activity stock ceiling or missing counter")
)

const maxExactID uint64 = 1<<53 - 1
const maxCent int64 = 99999999999999

// ValidateOrderEvent validates the immutable producer contract without consulting
// mutable goods/activity snapshots. Price >= 1 matches warmup, reservation and
// authority: free seckill is unsupported by the existing payment contract.
func ValidateOrderEvent(ev seckill.OrderEvent) error {
	invalid := func(field string) error { return fmt.Errorf("%w: %s", ErrInvalidEvent, field) }
	if len(ev.Voucher) != 21 || ev.Voucher[0] != 'M' {
		return invalid("voucher")
	}
	for _, c := range ev.Voucher[1:] {
		if c < '0' || c > '9' {
			return invalid("voucher")
		}
	}
	if _, err := time.Parse("20060102150405", ev.Voucher[1:15]); err != nil || ev.Voucher[15:] == "000000" {
		return invalid("voucher timestamp/sequence")
	}
	for _, id := range []uint64{ev.ActivityID, ev.TenantID, ev.GoodsID} {
		if id == 0 || id > maxExactID {
			return invalid("id")
		}
	}
	if ev.PriceCent < 1 || ev.PriceCent > maxCent || ev.FaceCent < 0 || ev.FaceCent > maxCent || ev.BonusCent < 0 || ev.BonusCent > maxCent {
		return invalid("cents")
	}
	if ev.ItemType != 1 && ev.ItemType != 2 {
		return invalid("item_type")
	}
	if ev.ItemType == 2 && ev.FaceCent > maxCent-ev.BonusCent {
		return invalid("credit total")
	}
	// Positive Unix milliseconds within MySQL DATETIME(3)'s representable range.
	if ev.CreatedAtMs <= 0 || ev.CreatedAtMs > 253402300799999 {
		return invalid("created_ms")
	}
	return nil
}

// DecodeOrderEvent requires all nine fields, including zero-valued face/bonus.
// Missing/null fields must not become an accidental different immutable snapshot.
func DecodeOrderEvent(payload []byte) (seckill.OrderEvent, error) {
	var ev seckill.OrderEvent
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return ev, fmt.Errorf("%w: JSON: %v", ErrInvalidEvent, err)
	}
	for _, key := range []string{"voucher", "activity_id", "tenant_id", "goods_id", "price_cent", "face_cent", "bonus_cent", "item_type", "created_ms"} {
		raw, ok := fields[key]
		if !ok || string(raw) == "null" {
			return ev, fmt.Errorf("%w: missing/null %s", ErrInvalidEvent, key)
		}
	}
	if err := json.Unmarshal(payload, &ev); err != nil {
		return ev, fmt.Errorf("%w: JSON fields: %v", ErrInvalidEvent, err)
	}
	return ev, ValidateOrderEvent(ev)
}

// MatchesPersistedEvent checks all immutable snapshot fields, not just voucher
// existence. It is read-only: republishing must never persist/increment stock.
func (s *Store) MatchesPersistedEvent(ctx context.Context, ev seckill.OrderEvent) (bool, error) {
	if err := ValidateOrderEvent(ev); err != nil {
		return false, err
	}
	ticket, err := s.GetTicket(ctx, ev.Voucher)
	if err != nil || ticket == nil {
		return false, err
	}
	var intent OutboxRow
	err = s.db.WithContext(ctx).Where("voucher_no=? AND kind=?", ev.Voucher, OutboxCreateOrder).First(&intent).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, ErrVoucherConflict
	}
	if err != nil {
		return false, err
	}
	original, decodeErr := DecodeOrderEvent(intent.Payload)
	if decodeErr != nil || original != ev || ticket.ActivityID != ev.ActivityID || ticket.TenantID != ev.TenantID || ticket.CreatedAt.UnixMilli() != ev.CreatedAtMs {
		return false, ErrVoucherConflict
	}
	return true, nil
}

// PersistOrder is SQL-only. Any failed statement rolls back ticket, counter and
// outbox together. Redis pending removal belongs to the post-commit handler.
func (s *Store) PersistOrder(ctx context.Context, ev seckill.OrderEvent) (PersistResult, error) {
	if err := ValidateOrderEvent(ev); err != nil {
		return 0, err
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return 0, err
	}
	now := time.Now()
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row := SeckillOrderRow{VoucherNo: ev.Voucher, ActivityID: ev.ActivityID, TenantID: ev.TenantID, Status: SeckillPendingPayment, CreatedAt: time.UnixMilli(ev.CreatedAtMs), UpdatedAt: now}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		counter := tx.Exec("UPDATE seckill_activities SET sold_stock=sold_stock+1 WHERE id=? AND sold_stock>=0 AND sold_stock<total_stock", ev.ActivityID)
		if counter.Error != nil {
			return counter.Error
		}
		if counter.RowsAffected != 1 {
			return ErrStockCeiling
		}
		return s.EnqueueOutboxTx(ctx, tx, ev.Voucher, OutboxCreateOrder, payload, now)
	})
	if err == nil {
		return Persisted, nil
	}
	var duplicate *mysqldrv.MySQLError
	if !errors.As(err, &duplicate) || duplicate.Number != 1062 {
		return 0, err
	}
	// Reread committed winner only after rollback, outside REPEATABLE READ's
	// failed INSERT transaction. Voucher collisions take precedence over buyer conflicts.
	ticket, readErr := s.GetTicket(ctx, ev.Voucher)
	if readErr != nil {
		return 0, readErr
	}
	if ticket != nil {
		matches, readErr := s.MatchesPersistedEvent(ctx, ev)
		if readErr != nil {
			return 0, readErr
		}
		if !matches {
			return 0, ErrVoucherConflict
		}
		return AlreadyPersisted, nil
	}
	var buyer SeckillOrderRow
	readErr = s.db.WithContext(ctx).Where("activity_id=? AND tenant_id=?", ev.ActivityID, ev.TenantID).First(&buyer).Error
	if readErr == nil {
		return BuyerConflict, nil
	}
	if !errors.Is(readErr, gorm.ErrRecordNotFound) {
		return 0, readErr
	}
	return 0, err
}

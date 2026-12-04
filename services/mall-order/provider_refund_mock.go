package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	mysqldrv "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// provider_refund_mock.go: the only in-tree ProviderRefund adapter.
//
// A mock refund has no real funds. Its Refund call nevertheless executes real
// SQL and writes the durable mall_mock_provider_refunds ledger, proving the
// adapter actually ran. The coordinator never fabricates that row: it exists
// only after Refund executes. Same refund_id/trade/amount is idempotent (nil);
// conflicting reuse of either key is a typed permanent error.
type mockProviderRefund struct {
	db *gorm.DB
}

// NewMockProviderRefund builds the mock adapter bound to one database handle.
func NewMockProviderRefund(db *gorm.DB) ProviderRefund {
	if db == nil {
		return nil
	}
	return &mockProviderRefund{db: db}
}

func (m *mockProviderRefund) Refund(ctx context.Context, trade string, amount int64, refundID string) error {
	if m == nil || m.db == nil {
		return errors.New("mall-order: mock provider refund not configured")
	}
	if !taskASCII(refundID, 128) || !taskASCII(trade, 128) || amount <= 0 || amount > seckillMaxCent {
		return fmt.Errorf("%w: mock refund request invalid", ErrProviderRefundPermanent)
	}
	now := time.Now().UnixMilli()
	return m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Lock any existing row for this refund id, then for this trade, so two
		// concurrent executions of the same intent serialize on the ledger.
		var byRef mockProviderRefundRow
		refErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("refund_id=?", refundID).Take(&byRef).Error
		var byTrade mockProviderRefundRow
		tradeErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("provider_trade_no=?", trade).Take(&byTrade).Error
		for _, e := range []error{refErr, tradeErr} {
			if e != nil && !errors.Is(e, gorm.ErrRecordNotFound) {
				return e
			}
		}
		if refErr == nil {
			if byRef.ProviderTradeNo != trade || byRef.AmountCent != amount {
				return fmt.Errorf("%w: mock refund id reused with different trade/amount", ErrProviderRefundPermanent)
			}
			return nil // identical replay
		}
		if tradeErr == nil {
			if byTrade.RefundID != refundID || byTrade.AmountCent != amount {
				return fmt.Errorf("%w: mock trade reused with different refund/amount", ErrProviderRefundPermanent)
			}
			return nil
		}
		row := mockProviderRefundRow{RefundID: refundID, ProviderTradeNo: trade, AmountCent: amount, CreatedAtMS: now}
		err := tx.Create(&row).Error
		if err == nil {
			return nil
		}
		// A concurrent winner may have committed between our SELECT and INSERT.
		var me *mysqldrv.MySQLError
		if !errors.As(err, &me) || me.Number != mysqlErrDupEntry {
			return err
		}
		var existing mockProviderRefundRow
		if e := tx.Where("refund_id=? OR provider_trade_no=?", refundID, trade).Take(&existing).Error; e != nil {
			return e
		}
		if existing.RefundID != refundID || existing.ProviderTradeNo != trade || existing.AmountCent != amount {
			return fmt.Errorf("%w: mock refund duplicate conflict", ErrProviderRefundPermanent)
		}
		return nil
	})
}

type mockProviderRefundRow struct {
	ID              uint64
	RefundID        string `gorm:"column:refund_id"`
	ProviderTradeNo string `gorm:"column:provider_trade_no"`
	AmountCent      int64  `gorm:"column:amount_cent"`
	CreatedAtMS     int64  `gorm:"column:created_at_ms"`
}

func (mockProviderRefundRow) TableName() string { return "mall_mock_provider_refunds" }

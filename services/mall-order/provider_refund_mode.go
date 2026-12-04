package main

// provider_refund_mode.go: the explicit ORDER_PROVIDER_REFUNDS runtime switch
// (Task7b). It is parsed BEFORE any SQL/MQ resource is opened and defaults off.
// On requires rocketmq transport, the complete 20-table refund layout and the
// mock adapter under the exact "mock" key; every other provider stays manual.
// Off fails startup when refund intents or refund_pending payment rows already
// exist, so a flag-off process can never hand them to legacy fake-refund
// semantics. Old schemas without the refund tables stay compatible for ordinary
// payment; a partial layout is rejected read-only.

import (
	"context"
	"errors"
	"fmt"
)

// parseProviderRefundsFlag accepts only the pinned ORDER_PROVIDER_REFUNDS values.
func parseProviderRefundsFlag(value string) (bool, error) {
	switch value {
	case "", "off":
		return false, nil
	case "on":
		return true, nil
	default:
		return false, errors.New("ORDER_PROVIDER_REFUNDS must be off or on")
	}
}

// refundCapability is the read-only startup probe. It distinguishes an old
// schema (neither refund table) from the complete two-table layout and rejects
// anything partial before the core can run. It never runs DDL.
func (s *Store) refundCapability(ctx context.Context) (tables int64, err error) {
	if err := s.db.WithContext(ctx).Raw(
		"SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name IN ('mall_provider_refunds','mall_mock_provider_refunds')").
		Scan(&tables).Error; err != nil {
		return 0, err
	}
	switch tables {
	case 0, 2:
		return tables, nil
	default:
		return tables, errors.New("mall-order: partial provider refund schema layout")
	}
}

// initializeProviderRefunds wires the explicit ORDER_PROVIDER_REFUNDS switch.
// It never migrates the schema. On requires rocketmq plus the complete layout and
// wires only the mock adapter; off refuses to start when durable refund state
// already exists (intents or payment.status6) rather than faking legacy success.
func (s *Store) initializeProviderRefunds(ctx context.Context, on bool, mode string) error {
	tables, err := s.refundCapability(ctx)
	if err != nil {
		return err
	}
	if !on {
		// A refund_pending payment row is durable compensation state even when the
		// refund tables are absent (an old layout cannot have intents, but must not
		// hand a status6 row to legacy fake-refund semantics either).
		var pending int64
		if err := s.db.WithContext(ctx).Raw(
			"SELECT COUNT(*) FROM payment_records WHERE status=?", paymentStatusRefundPending).Scan(&pending).Error; err != nil {
			return err
		}
		var intents int64
		if tables == 2 {
			if err := s.db.WithContext(ctx).Raw("SELECT COUNT(*) FROM mall_provider_refunds").Scan(&intents).Error; err != nil {
				return err
			}
		}
		if intents > 0 || pending > 0 {
			return fmt.Errorf("mall-order: provider refund state exists but ORDER_PROVIDER_REFUNDS is off (intents=%d pending=%d)", intents, pending)
		}
		s.providerRefundEnabled = false
		return nil
	}
	if mode != "rocketmq" {
		return errors.New("mall-order: ORDER_PROVIDER_REFUNDS=on requires ORDER_TASK_TRANSPORT=rocketmq")
	}
	if tables != 2 {
		return errors.New("mall-order: ORDER_PROVIDER_REFUNDS=on requires the complete provider refund schema")
	}
	// ValidateProviderRefundSchema requires both switches; enable them only for
	// the read-only validation, then keep the refund switch on.
	prevEnabled, prevTasks := s.providerRefundEnabled, s.rocketMQTasks
	s.providerRefundEnabled, s.rocketMQTasks = true, true
	check, cancel := context.WithTimeout(ctx, taskAction)
	defer cancel()
	if err := s.ValidateProviderRefundSchema(check); err != nil {
		s.providerRefundEnabled, s.rocketMQTasks = prevEnabled, prevTasks
		return err
	}
	// Only the exact mock provider is wired. No other provider is registered, so
	// an unknown/unwired provider stays manual review with no fallback adapter.
	s.providerRefunds = map[string]ProviderRefund{"mock": NewMockProviderRefund(s.db)}
	return nil
}

// providerRefundDurableFailed reports whether a refund row is a definite durable
// failure (status3) that the worker RPC must report as TASK_POISON. A manual
// row (status4) is a distinct operator condition, not poison.
func (s *Store) providerRefundDurableFailed(ctx context.Context, id, generation uint64, aggregate string) (bool, error) {
	var row struct {
		OrderNo    string
		Status     int8
		Generation uint64
		LastError  string
	}
	if err := s.db.WithContext(ctx).Table("mall_provider_refunds").
		Select("order_no,status,generation,last_error").Where("id=?", id).Take(&row).Error; err != nil {
		return false, err
	}
	// An unsafe post-effect row is TASK_UNSAFE, never a durable poison, regardless
	// of the incoming error text.
	if row.Status != providerRefundFailed || row.OrderNo != aggregate || row.LastError == taskError(ErrProviderRefundUnsafe) {
		return false, nil
	}
	return row.Generation == generation || (generation != ^uint64(0) && row.Generation == generation+1), nil
}

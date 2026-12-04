package main

import (
	"context"
	"errors"
	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/services/mall-order/internal/taskworker"
	"sync"
	"time"
)

func parseOrderTaskMode(value string) (string, error) {
	if value == "" {
		return "legacy", nil
	}
	if value != "legacy" && value != "rocketmq" {
		return "", errors.New("ORDER_TASK_TRANSPORT must be legacy or rocketmq")
	}
	return value, nil
}

// parseManagedQuotesFlag accepts only the pinned ORDER_MANAGED_QUOTES values.
// Anything else (including uppercase or padded variants) is rejected before any
// SQL/MQ resource is opened.
func parseManagedQuotesFlag(value string) (bool, error) {
	switch value {
	case "", "off":
		return false, nil
	case "on":
		return true, nil
	default:
		return false, errors.New("ORDER_MANAGED_QUOTES must be off or on")
	}
}

// initializeManagedQuotes wires the explicit ORDER_MANAGED_QUOTES switch. The
// off path still fails closed when the database already carries managed markers
// (positive current_quote_version or an origin row): a flag-off process must not
// hand those orders to legacy payment/timeout semantics. The on path requires
// rocketmq transport plus a fully valid quote schema; it never runs DDL.
func (s *Store) initializeManagedQuotes(ctx context.Context, on bool, mode string) error {
	complete, err := s.quoteCapability(ctx)
	if err != nil {
		return err
	}
	s.quoteMu.Lock()
	if complete {
		s.quoteLayout = 2
	} else {
		s.quoteLayout = 1
	}
	s.quoteMu.Unlock()
	if !on {
		if complete {
			var markers int64
			if err := s.db.WithContext(ctx).Raw(
				"SELECT (SELECT COUNT(*) FROM mall_orders WHERE current_quote_version > 0) + (SELECT COUNT(*) FROM mall_order_origins)").
				Scan(&markers).Error; err != nil {
				return err
			}
			if markers > 0 {
				return errors.New("mall-order: managed quote rows exist but ORDER_MANAGED_QUOTES is off")
			}
		}
		s.managedQuotes = false
		return nil
	}
	if mode != "rocketmq" {
		return errors.New("mall-order: ORDER_MANAGED_QUOTES=on requires ORDER_TASK_TRANSPORT=rocketmq")
	}
	if !complete {
		return errors.New("mall-order: ORDER_MANAGED_QUOTES=on requires the complete quote schema")
	}
	// ValidateQuoteSchema requires both switches; enable them only for the
	// read-only validation, then keep the managed switch on.
	s.managedQuotes, s.rocketMQTasks = true, true
	check, cancel := context.WithTimeout(ctx, taskAction)
	defer cancel()
	if err := s.ValidateQuoteSchema(check); err != nil {
		s.managedQuotes, s.rocketMQTasks = false, false
		return err
	}
	return nil
}

type taskLoops struct{ legacyFulfillment, legacyTimeout, relay func(context.Context) }

func (t taskLoops) forMode(mode string) []func(context.Context) {
	if mode == "rocketmq" {
		return []func(context.Context){t.relay}
	}
	return []func(context.Context){t.legacyFulfillment, t.legacyTimeout}
}

type taskPublishers struct {
	normal, delay mallmq.Publisher
	once          sync.Once
	closeErr      error
}

func (p *taskPublishers) Publish(ctx context.Context, topic string, e mallmq.Envelope, at time.Time) error {
	switch topic {
	case taskworker.WorkTopic, taskworker.EventsTopic:
		return p.normal.Publish(ctx, topic, e, at)
	case taskworker.DeadlineTopic:
		return p.delay.Publish(ctx, topic, e, at)
	default:
		return errors.New("unsupported order MQ route")
	}
}
func (p *taskPublishers) Close() error {
	p.once.Do(func() { p.closeErr = errors.Join(p.normal.Close(), p.delay.Close()) })
	return p.closeErr
}
func newTaskPublishers(c mallmq.Config) (*taskPublishers, error) {
	normal, e := mallmq.NewPublisher(taskworker.TopicConfig(c, map[string]mallmq.TopicType{taskworker.WorkTopic: mallmq.Normal, taskworker.EventsTopic: mallmq.Normal}))
	if e != nil {
		return nil, e
	}
	delay, e := mallmq.NewPublisher(taskworker.TopicConfig(c, map[string]mallmq.TopicType{taskworker.DeadlineTopic: mallmq.Delay}))
	if e != nil {
		_ = normal.Close()
		return nil, e
	}
	return &taskPublishers{normal: normal, delay: delay}, nil
}
func orderMQReady(ctx context.Context, c mallmq.Config) error {
	for _, topic := range []string{taskworker.WorkTopic, taskworker.DeadlineTopic, taskworker.EventsTopic} {
		if err := mallmq.QueryRoute(ctx, c, topic); err != nil {
			return err
		}
	}
	return nil
}
func runOrderRelay(ctx context.Context, s *Store, p mallmq.Publisher, onFailure func()) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.RelayMessages(ctx, p, s.clock(), 100); err != nil && ctx.Err() == nil && onFailure != nil {
				onFailure()
			}
		}
	}
}

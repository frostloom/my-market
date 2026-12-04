// Package orderquery implements the order_query scenario: one point read by
// order number, tenant-scoped, with no write path.
package orderquery

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	benchv1 "github.com/frostloom/my-market/benchmarks/polyglot/gen"
)

// Config carries the connection and the benchmark schema. Schema is a separate
// field rather than part of the DSN so the service can assert it carries the
// benchmark prefix before issuing a query.
type Config struct {
	DB     *sql.DB
	Schema string
}

type Service struct {
	db     *sql.DB
	schema string
}

func New(cfg Config) *Service {
	return &Service{db: cfg.DB, schema: cfg.Schema}
}

var errNotFound = errors.New("orderquery: order not found")

// GetOrder returns one order only when it belongs to the requesting tenant. A
// cross-tenant read is not-found, never another tenant's row.
func (s *Service) GetOrder(ctx context.Context, req *benchv1.GetOrderRequest) (*benchv1.OrderReply, error) {
	if s.db == nil {
		return nil, errors.New("orderquery: db required")
	}
	if req.GetOrderNo() == "" || req.GetTenantId() == 0 {
		return nil, errors.New("orderquery: order_no and tenant_id required")
	}
	var (
		orderNo   string
		tenantID  uint64
		status    string
		amount    int64
		createdAt int64
	)
	query := "SELECT order_no, tenant_id, status, amount_cent, created_at_ms FROM `" + s.schema + "`.bench_orders WHERE order_no = ? AND tenant_id = ?"
	err := s.db.QueryRowContext(ctx, query, req.GetOrderNo(), req.GetTenantId()).
		Scan(&orderNo, &tenantID, &status, &amount, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("orderquery: query: %w", err)
	}
	return &benchv1.OrderReply{
		OrderNo:     orderNo,
		TenantId:    tenantID,
		Status:      status,
		AmountCent:  amount,
		CreatedAtMs: createdAt,
	}, nil
}

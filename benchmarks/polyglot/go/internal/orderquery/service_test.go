package orderquery_test

// RED first: the Go adapter's order query must return the seeded row exactly,
// be tenant-scoped, and never mutate on read.

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"

	benchv1 "github.com/frostloom/my-market/benchmarks/polyglot/gen"
	"github.com/frostloom/my-market/benchmarks/polyglot/go/internal/orderquery"
)

// These tests need a real MySQL because the query is the thing under test. They
// skip when the benchmark stack is not running, which is the same contract the
// product's own integration tests use: no silent default endpoint.
func newDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("BENCH_MYSQL_DSN")
	if dsn == "" {
		t.Skip("BENCH_MYSQL_DSN not set: order query integration test disabled")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("open mysql: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Skipf("benchmark MySQL unreachable: %v", err)
	}
	return db
}

func seedOrder(t *testing.T, db *sql.DB, schema, orderNo string, tenant uint64, amount int64) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(),
		"CREATE TABLE IF NOT EXISTS `"+schema+"`.bench_orders (order_no VARCHAR(32) PRIMARY KEY, tenant_id BIGINT UNSIGNED NOT NULL, status VARCHAR(16) NOT NULL, amount_cent BIGINT NOT NULL, created_at_ms BIGINT NOT NULL)"); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if _, err := db.ExecContext(context.Background(),
		"REPLACE INTO `"+schema+"`.bench_orders VALUES (?,?,?,?,?)",
		orderNo, tenant, "created", amount, time.Now().UnixMilli()); err != nil {
		t.Fatalf("seed order: %v", err)
	}
}

func TestGetOrderReturnsExactFields(t *testing.T) {
	db := newDB(t)
	schema := "bench_test"
	seedOrder(t, db, schema, "B0001", 7001, 1234)

	svc := orderquery.New(orderquery.Config{DB: db, Schema: schema})
	reply, err := svc.GetOrder(context.Background(), &benchv1.GetOrderRequest{OrderNo: "B0001", TenantId: 7001})
	if err != nil {
		t.Fatalf("GetOrder: %v", err)
	}
	if reply.GetOrderNo() != "B0001" || reply.GetTenantId() != 7001 || reply.GetStatus() != "created" || reply.GetAmountCent() != 1234 {
		t.Fatalf("reply = %+v", reply)
	}
}

// TestGetOrderIsTenantScoped proves another tenant cannot read this order.
func TestGetOrderIsTenantScoped(t *testing.T) {
	db := newDB(t)
	schema := "bench_test"
	seedOrder(t, db, schema, "B0002", 7002, 500)

	svc := orderquery.New(orderquery.Config{DB: db, Schema: schema})
	_, err := svc.GetOrder(context.Background(), &benchv1.GetOrderRequest{OrderNo: "B0002", TenantId: 9999})
	if err == nil {
		t.Fatal("cross-tenant read returned a row")
	}
}

// TestGetOrderDoesNotMutate proves repeated reads leave the row unchanged.
func TestGetOrderDoesNotMutate(t *testing.T) {
	db := newDB(t)
	schema := "bench_test"
	seedOrder(t, db, schema, "B0003", 7003, 777)

	svc := orderquery.New(orderquery.Config{DB: db, Schema: schema})
	for i := 0; i < 3; i++ {
		reply, err := svc.GetOrder(context.Background(), &benchv1.GetOrderRequest{OrderNo: "B0003", TenantId: 7003})
		if err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
		if reply.GetAmountCent() != 777 || reply.GetStatus() != "created" {
			t.Fatalf("read %d changed the row: %+v", i, reply)
		}
	}
}

package e2e_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	mallv1 "github.com/frostloom/my-market/gen/go/commerce"
	_ "github.com/go-sql-driver/mysql"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
)

// TestGoClientUsesJavaSeckillAuthority proves the generated Go client and the
// Java OrderService agree on the complete policy2 request and reply shapes.
func TestGoClientUsesJavaSeckillAuthority(t *testing.T) {
	addr := os.Getenv("MARKET_E2E_TRADE_GRPC_ADDR")
	token := os.Getenv("MARKET_E2E_TRADE_CONTROL_TOKEN")
	dsn := os.Getenv("MARKET_MYSQL_DSN")
	if addr == "" || token == "" || dsn == "" {
		t.Skip("Java seckill authority E2E requires TRADE_GRPC_ADDR, CONTROL_TOKEN and MYSQL_DSN")
	}

	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	suffix := time.Now().UnixNano()
	sku := uint64(9_900_000 + suffix%1_000_000)
	activity := uint64(9_800_000 + suffix%1_000_000)
	voucher := fmt.Sprintf("S%d", suffix)
	defer func() {
		_, _ = db.Exec("DELETE FROM seckill_reservation WHERE reservation_id=?", voucher)
		_, _ = db.Exec("DELETE FROM inventory_allocation WHERE idem_key=?", fmt.Sprintf("java-grpc-%d", suffix))
		_, _ = db.Exec("DELETE FROM inventory_ledger WHERE sku_id=?", sku)
	}()

	_, err = db.Exec(`INSERT INTO inventory_ledger
		(sku_id, ordinary_available, seckill_allocated, order_reserved, sold, returned, traceable_total, version)
		VALUES (?, 0, 5, 0, 0, 0, 5, 0)`, sku)
	if err != nil {
		t.Fatal(err)
	}
	result, err := db.Exec(`INSERT INTO inventory_allocation
		(sku_id, quantity, returned, held, activity_id, campaign_ref, idem_key)
		VALUES (?, 5, 0, 0, ?, ?, ?)`,
		sku, activity, voucher, fmt.Sprintf("java-grpc-%d", suffix))
	if err != nil {
		t.Fatal(err)
	}
	allocation, err := result.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}

	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx := metadata.AppendToOutgoingContext(context.Background(),
		"x-control-token", token)
	client := mallv1.NewOrderServiceClient(conn)
	now := time.Now()
	reply, err := client.CreateSeckillOrder(ctx, &mallv1.CreateSeckillOrderReq{
		TenantId:          7,
		Voucher:           voucher,
		GoodsId:           sku,
		PriceCent:         1990,
		ItemType:          1,
		PolicyVersion:     2,
		EventId:           "seckill.reservation:" + voucher,
		ActivityId:        activity,
		AllocationId:      uint64(allocation),
		PromotionVersion:  1,
		AcceptedAtMs:      now.UnixMilli(),
		StartAtMs:         now.Add(-time.Hour).UnixMilli(),
		EndAtMs:           now.Add(time.Hour).UnixMilli(),
		OrdinaryPriceCent: 2990,
	})
	if err != nil {
		t.Fatal(err)
	}
	if reply.GetOrderNo() != voucher || reply.GetStatus() != "created" {
		t.Fatalf("unexpected create reply: %+v", reply)
	}

	state, err := client.GetSeckillOrderState(ctx, &mallv1.GetSeckillOrderStateReq{
		OrderNo: voucher,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !state.GetExists() || state.GetKind() != 3 || state.GetStatus() != "created" {
		t.Fatalf("unexpected state reply: %+v", state)
	}
	expiry, err := client.ExpireSeckillOrder(ctx, &mallv1.ExpireSeckillOrderReq{
		OrderNo: voucher,
	})
	if err != nil {
		t.Fatal(err)
	}
	if expiry.GetExpired() || expiry.GetStatus() != "created" {
		t.Fatalf("fresh reservation expired early: %+v", expiry)
	}
}

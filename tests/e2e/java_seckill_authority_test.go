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
	cancelledVoucher := fmt.Sprintf("S%d", suffix+1)
	var allocation int64
	defer func() {
		for _, candidate := range []string{voucher, cancelledVoucher} {
			_, _ = db.Exec("DELETE FROM fulfillment_task WHERE order_id IN (SELECT order_id FROM seckill_reservation WHERE reservation_id=?)", candidate)
			_, _ = db.Exec("DELETE FROM seckill_payment_attempt WHERE order_id IN (SELECT order_id FROM seckill_reservation WHERE reservation_id=?)", candidate)
			_, _ = db.Exec("DELETE FROM seckill_refund WHERE order_id IN (SELECT order_id FROM seckill_reservation WHERE reservation_id=?)", candidate)
			_, _ = db.Exec("DELETE FROM outbox_event WHERE aggregate_id IN (SELECT order_id FROM seckill_reservation WHERE reservation_id=?)", candidate)
			_, _ = db.Exec("DELETE FROM seckill_reservation WHERE reservation_id=?", candidate)
		}
		if allocation != 0 {
			_, _ = db.Exec("DELETE FROM inventory_allocation WHERE id=?", allocation)
		}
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
		sku, activity, fmt.Sprintf("activity:%d", activity), fmt.Sprintf("java-grpc-%d", suffix))
	if err != nil {
		t.Fatal(err)
	}
	allocation, err = result.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	// Managed allocations store Go's external allocation id in idem_key:
	// go-seckill:<activity_id>:<external_allocation_id>. The gRPC request
	// carries that external id, so seed the mapping the catalog resolves.
	if _, err := db.Exec(`UPDATE inventory_allocation SET idem_key=? WHERE id=?`,
		fmt.Sprintf("go-seckill:%d:%d", activity, allocation), allocation); err != nil {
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
	begin, err := client.BeginPayment(ctx, &mallv1.BeginPaymentReq{
		TenantId: 7, OrderNo: voucher, Provider: "mock", AmountCent: 1990,
	})
	if err != nil || begin.GetTradeNo() == "" || begin.GetReused() {
		t.Fatalf("unexpected begin payment reply: %+v, %v", begin, err)
	}
	beforePayment, err := client.GetOrder(ctx, &mallv1.GetOrderReq{
		TenantId: 7, OrderNo: voucher,
	})
	if err != nil || beforePayment.GetStatus() != "created" || beforePayment.GetAmountCent() != 1990 {
		t.Fatalf("unexpected pre-payment order: %+v, %v", beforePayment, err)
	}
	paid, err := client.MarkPaid(ctx, &mallv1.MarkPaidReq{
		TenantId: 7, OrderNo: voucher, Provider: "mock",
		ProviderTradeNo: begin.GetTradeNo(), AmountCent: 1990,
		Paid: true, SignatureVerified: true,
	})
	if err != nil || paid.GetStatus() != "paid" {
		t.Fatalf("unexpected paid reply: %+v, %v", paid, err)
	}
	afterPayment, err := client.GetOrder(ctx, &mallv1.GetOrderReq{
		TenantId: 7, OrderNo: voucher,
	})
	items := afterPayment.GetItems()
	if err != nil || afterPayment.GetStatus() != "paid" || len(items) != 1 || items[0].GetQty() != 1 {
		t.Fatalf("unexpected paid order: %+v, %v", afterPayment, err)
	}
	var sold int64
	if err := db.QueryRow(`SELECT sold FROM inventory_allocation WHERE id=?`, allocation).Scan(&sold); err != nil || sold != 1 {
		t.Fatalf("paid allocation sold=%d err=%v", sold, err)
	}
	expiry, err := client.ExpireSeckillOrder(ctx, &mallv1.ExpireSeckillOrderReq{
		OrderNo: voucher,
	})
	if err != nil || expiry.GetExpired() || expiry.GetStatus() != "paid" {
		t.Fatalf("paid reservation changed by expiry: %+v, %v", expiry, err)
	}
	refund, err := client.RefundOrder(ctx, &mallv1.RefundOrderReq{
		TenantId: 7, OrderNo: voucher,
	})
	if err != nil || refund.GetStatus() != "refunding" || refund.GetRefundCent() != 1990 {
		t.Fatalf("unexpected refund reply: %+v, %v", refund, err)
	}
	refunding, err := client.GetOrder(ctx, &mallv1.GetOrderReq{TenantId: 7, OrderNo: voucher})
	if err != nil || refunding.GetStatus() != "refunding" {
		t.Fatalf("unexpected refunding order: %+v, %v", refunding, err)
	}
	var taskState string
	if err := db.QueryRow(`SELECT f.state FROM fulfillment_task f
		JOIN seckill_reservation r ON r.order_id=f.order_id WHERE r.reservation_id=?`, voucher).
		Scan(&taskState); err != nil || taskState != "CANCELLED" {
		t.Fatalf("refund task state=%q err=%v", taskState, err)
	}

	_, err = client.CreateSeckillOrder(ctx, &mallv1.CreateSeckillOrderReq{
		TenantId: 7, Voucher: cancelledVoucher, GoodsId: sku, PriceCent: 1990, ItemType: 1,
		PolicyVersion: 2, EventId: "seckill.reservation:" + cancelledVoucher,
		ActivityId: activity, AllocationId: uint64(allocation), PromotionVersion: 1,
		AcceptedAtMs: now.UnixMilli(), StartAtMs: now.Add(-time.Hour).UnixMilli(),
		EndAtMs: now.Add(time.Hour).UnixMilli(), OrdinaryPriceCent: 2990,
	})
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := client.CancelOrder(ctx, &mallv1.CancelOrderReq{
		TenantId: 7, OrderNo: cancelledVoucher,
	})
	if err != nil || cancelled.GetStatus() != "closed" || cancelled.GetClosedReason() != "released" {
		t.Fatalf("unexpected cancelled order: %+v, %v", cancelled, err)
	}
	var cancelledSold, cancelledReturned int64
	if err := db.QueryRow(`SELECT sold, returned FROM inventory_allocation WHERE id=?`, allocation).
		Scan(&cancelledSold, &cancelledReturned); err != nil || cancelledSold != 1 || cancelledReturned != 1 {
		t.Fatalf("cancelled allocation sold=%d returned=%d err=%v",
			cancelledSold, cancelledReturned, err)
	}
	listed, err := client.ListOrders(ctx, &mallv1.ListOrdersReq{
		TenantId: 7,
		Page:     &mallv1.PageReq{PageSize: 10},
	})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, item := range listed.GetItems() {
		seen[item.GetOrderNo()] = true
	}
	if !seen[voucher] || !seen[cancelledVoucher] {
		t.Fatalf("tenant order list omitted managed orders: %+v", listed.GetItems())
	}
	foreign, err := client.ListOrders(ctx, &mallv1.ListOrdersReq{
		TenantId: 8,
		Page:     &mallv1.PageReq{PageSize: 10},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range foreign.GetItems() {
		if item.GetOrderNo() == voucher || item.GetOrderNo() == cancelledVoucher {
			t.Fatalf("foreign tenant saw managed order %s", item.GetOrderNo())
		}
	}
}

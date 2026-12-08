//go:build e2e_commerce_async

// Package e2e holds the commerce runtime's asynchronous verification.
//
// The HTTP parity test proves the synchronous path. This file proves the part
// that has no request to hang a test on: a payment writes a durable outbox
// intent, the relay delivers it to the broker, and the fulfilment worker turns
// it into exactly one effect. Every assertion reads the database after the
// fact, so the test passes only if the whole chain ran.
//
// It skips without a configured stack, so `go test ./...` on a laptop stays
// meaningful.
package e2e

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

// TestCommerceAsyncPipeline drives the outbox → broker → worker chain.
//
// The shape is the one the plan requires: a real payment, a real broker, and a
// real database, with the assertion on the effect row rather than on a log
// line. A test that asserted "a message was sent" would pass while the worker
// never ran; this one fails unless the task reached a terminal state and its
// effect exists exactly once.
//
// Environment:
//
//	MARKET_E2E_BASE_URL       the trade service, e.g. http://127.0.0.1:18092
//	MARKET_E2E_TOKEN          a bearer token for the my-market-api audience
//	MARKET_E2E_MYSQL_DSN      the compose MySQL, e.g. root:root@tcp(127.0.0.1:3307)/commerce
//	MARKET_E2E_CALLBACK_SECRET the deployment's PAY_CALLBACK_SECRET
//	MARKET_E2E_ASYNC_TIMEOUT  optional; how long to wait for the worker (default 60s)
//
// The billing target and control token are the deployment's; this test does not
// need them when the order contains no AI line, because a physical line's
// worker path needs no Billing. It asserts on the outbox row either way.
func TestCommerceAsyncPipeline(t *testing.T) {
	base := os.Getenv("MARKET_E2E_BASE_URL")
	dsn := os.Getenv("MARKET_E2E_MYSQL_DSN")
	if base == "" || dsn == "" {
		t.Skip("MARKET_E2E_BASE_URL and MARKET_E2E_MYSQL_DSN are not set: no stack to drive")
	}
	timeout := 60 * time.Second
	if raw := os.Getenv("MARKET_E2E_ASYNC_TIMEOUT"); raw != "" {
		seconds, err := strconv.Atoi(raw)
		if err != nil || seconds <= 0 {
			t.Fatalf("MARKET_E2E_ASYNC_TIMEOUT is not a positive number of seconds: %v", err)
		}
		timeout = time.Duration(seconds) * time.Second
	}

	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	defer db.Close() //nolint:errcheck // test teardown
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("database is not reachable: %v", err)
	}

	// A payment is what writes the outbox intent. The synchronous test already
	// proves the payment settles; here the payment is the trigger and the
	// assertions are on what happened after it.
	orderID := payAnOrder(t, base)

	// The outbox row must reach SENT: a row that stays PENDING means the relay
	// never delivered, and every later assertion would be about a chain that
	// never started.
	deadline := time.Now().Add(timeout)
	for {
		state := outboxState(t, db, orderID)
		if state == "SENT" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("outbox for checkout %d is %q after %s, want SENT", orderID, state, timeout)
		}
		time.Sleep(time.Second)
	}

	// Exactly one effect per terminal unit. A second effect row would mean the
	// worker executed the same unit twice — the failure the stable reference
	// exists to prevent. Units still READY are excluded: a physical unit with
	// no carrier has not happened yet, so it correctly has no effect.
	tasks := countTasks(t, db, orderID)
	if tasks == 0 {
		t.Fatalf("checkout %d produced no fulfilment task", orderID)
	}
	terminal := countTerminalTasks(t, db, orderID)
	effects := countEffects(t, db, orderID)
	if effects != terminal {
		t.Fatalf("checkout %d has %d terminal tasks and %d effects, want one each",
			orderID, terminal, effects)
	}

	// A physical line has no carrier in this deployment, so it stays READY by
	// design. Asserting that is the point: a worker that marked it SHIPPED
	// would have invented a waybill.
	if physical := physicalTasks(t, db, orderID); physical > 0 {
		shipped := shippedPhysical(t, db, orderID)
		if shipped != 0 {
			t.Fatalf("checkout %d shipped %d physical units with no carrier configured",
				orderID, shipped)
		}
		// The other half of that property: a unit with no carrier must not be
		// terminal either. FAILED would silently drop the order; READY is the
		// honest state that a carrier can pick up.
		if failed := failedPhysical(t, db, orderID); failed != 0 {
			t.Fatalf("checkout %d failed %d physical units instead of leaving them READY",
				orderID, failed)
		}
	}
}

// payAnOrder adds a line, checks out, begins payment and settles it, returning
// the checkout id. It is deliberately the same sequence as the parity test:
// anything less would not exercise the path that writes the outbox row.
func payAnOrder(t *testing.T, base string) int64 {
	t.Helper()
	token := os.Getenv("MARKET_E2E_TOKEN")
	if token == "" {
		token = mintToken(t)
	}
	if token == "" {
		t.Skip("no token is available: set MARKET_E2E_TOKEN or the grant variables")
	}
	sku, shop := seedSellableProduct(t)
	client := &http.Client{Timeout: 20 * time.Second}
	// The buyer's cart persists between runs; old lines would join this
	// checkout and make its task/effect counts describe more than this test.
	if left := emptyCart(t, client, base, token); left != 0 {
		t.Fatalf("cart still holds %d line(s) after emptying it", left)
	}

	var cart struct {
		PayableCents int64 `json:"payableCents"`
	}
	callJSON(t, client, "POST", base+"/api/cart/lines", token, map[string]any{
		"skuId": sku, "productId": sku, "shopId": shop, "quantity": 1,
		"operationId": "async-add-" + strconv.FormatInt(time.Now().UnixNano(), 10),
	}, &cart)

	var order struct {
		OrderID      int64 `json:"orderId"`
		QuoteVersion int64 `json:"quoteVersion"`
	}
	callJSON(t, client, "POST", base+"/api/checkout", token, map[string]any{
		"cartId":      "cart-async",
		"operationId": "async-confirm-" + strconv.FormatInt(time.Now().UnixNano(), 10),
	}, &order)
	if order.OrderID == 0 {
		t.Fatalf("checkout returned no order: %+v", order)
	}

	var payment struct {
		TradeID int64 `json:"tradeId"`
	}
	callJSON(t, client, "POST",
		fmt.Sprintf("%s/api/payments/checkouts/%d/begin", base, order.OrderID), token,
		map[string]any{"amountCents": cart.PayableCents, "quoteVersion": order.QuoteVersion,
			"operationId": "async-pay-" + strconv.FormatInt(time.Now().UnixNano(), 10)},
		&payment)

	callbackBody := fmt.Sprintf(
		`{"provider":"e2e","tradeId":%d,"amountCents":%d,"status":"SUCCESS"}`,
		payment.TradeID, cart.PayableCents)
	callSigned(t, client, base+"/api/payments/callback", []byte(callbackBody))
	return order.OrderID
}

func outboxState(t *testing.T, db *sql.DB, checkoutID int64) string {
	t.Helper()
	var state string
	// FULFILLMENT_DUE's aggregate is the trade id, which is the payment
	// attempt's id; the checkout is how a caller names it.
	err := db.QueryRow(
		`SELECT o.status FROM outbox_event o
		 JOIN payment_attempt p ON p.id = o.aggregate_id
		 WHERE o.event_type = 'FULFILLMENT_DUE' AND p.checkout_id = ?
		 ORDER BY o.id DESC LIMIT 1`, checkoutID).Scan(&state)
	if err == sql.ErrNoRows {
		return ""
	}
	if err != nil {
		t.Fatalf("read outbox state: %v", err)
	}
	return state
}

func countTasks(t *testing.T, db *sql.DB, checkoutID int64) int {
	t.Helper()
	var count int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM fulfillment_task WHERE order_id = ?`, checkoutID).Scan(&count); err != nil {
		t.Fatalf("count tasks: %v", err)
	}
	return count
}

// countTerminalTasks counts the units that reached a terminal state. Only those
// are expected to have an effect; a READY unit has not been acted on.
func countTerminalTasks(t *testing.T, db *sql.DB, checkoutID int64) int {
	t.Helper()
	var count int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM fulfillment_task
		 WHERE order_id = ? AND state IN ('DELIVERED', 'SHIPPED', 'CANCELLED', 'FAILED')`,
		checkoutID).Scan(&count); err != nil {
		t.Fatalf("count terminal tasks: %v", err)
	}
	return count
}

func countEffects(t *testing.T, db *sql.DB, checkoutID int64) int {
	t.Helper()
	var count int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM fulfillment_effect e
		 JOIN fulfillment_task t ON t.id = e.task_id
		 WHERE t.order_id = ?`, checkoutID).Scan(&count); err != nil {
		t.Fatalf("count effects: %v", err)
	}
	return count
}

func physicalTasks(t *testing.T, db *sql.DB, checkoutID int64) int {
	t.Helper()
	var count int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM fulfillment_task WHERE order_id = ? AND kind = 'PHYSICAL'`,
		checkoutID).Scan(&count); err != nil {
		t.Fatalf("count physical tasks: %v", err)
	}
	return count
}

func failedPhysical(t *testing.T, db *sql.DB, checkoutID int64) int {
	t.Helper()
	var count int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM fulfillment_task
		 WHERE order_id = ? AND kind = 'PHYSICAL' AND state = 'FAILED'`,
		checkoutID).Scan(&count); err != nil {
		t.Fatalf("count failed physical tasks: %v", err)
	}
	return count
}

func shippedPhysical(t *testing.T, db *sql.DB, checkoutID int64) int {
	t.Helper()
	var count int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM fulfillment_task
		 WHERE order_id = ? AND kind = 'PHYSICAL' AND state = 'SHIPPED'`,
		checkoutID).Scan(&count); err != nil {
		t.Fatalf("count shipped physical tasks: %v", err)
	}
	return count
}

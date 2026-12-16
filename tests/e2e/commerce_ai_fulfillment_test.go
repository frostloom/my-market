//go:build e2e_commerce_async

// The AI grant half of the asynchronous chain.
//
// TestCommerceAsyncPipeline pays an order whose only line is physical, so in
// this deployment (no carrier) its terminal count is zero and the "one effect
// per terminal unit" assertion holds vacuously. The worker's real job — call
// Billing once, record exactly one effect — is never exercised by it.
//
// This file pays an order with an AI credit line and asserts the grant actually
// happened: the task reaches DELIVERED, one effect exists, and Billing's ledger
// holds one topup for the reference. Re-running the same checkout must not
// grant twice; the stable reference is what makes that true.
//
// It skips unless the deployment has a Billing target and control token wired
// (MARKET_E2E_BILLING_TARGET is not needed by the test — the worker has it),
// because without them Trade deliberately does not run AI fulfilment at all.
package e2e

import (
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"
)

// TestCommerceAsyncGrantsAnAiCredit is the non-vacuous version of the effect
// assertion: a unit that must be acted on is acted on exactly once.
func TestCommerceAsyncGrantsAnAiCredit(t *testing.T) {
	base := os.Getenv("MARKET_E2E_BASE_URL")
	dsn := os.Getenv("MARKET_E2E_MYSQL_DSN")
	if base == "" || dsn == "" {
		t.Skip("MARKET_E2E_BASE_URL and MARKET_E2E_MYSQL_DSN are not set: no stack to drive")
	}
	// Without a wired Billing the worker is absent by design; the physical test
	// is the one to run. Skipping here keeps the reason visible.
	if os.Getenv("MARKET_E2E_AI_FULFILLMENT") != "1" {
		t.Skip("MARKET_E2E_AI_FULFILLMENT is not 1: this deployment has no Billing target/token wired")
	}

	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	defer db.Close() //nolint:errcheck // test teardown

	// Billing's ledger is its own database; Trade's commerce schema holds the
	// effect row. Reading both is what makes the assertion independent.
	billingDSN := os.Getenv("MARKET_E2E_BILLING_MYSQL_DSN")
	if billingDSN == "" {
		t.Skip("MARKET_E2E_BILLING_MYSQL_DSN is not set: cannot read Billing's ledger")
	}
	billing, err := sql.Open("mysql", billingDSN)
	if err != nil {
		t.Fatalf("open billing database: %v", err)
	}
	defer billing.Close() //nolint:errcheck // test teardown

	subject := subjectOfToken(t)
	tenant := seedWorkspace(t, db, subject)
	ensureParityBillingTenant(t, billingDSN, tenant)
	sku := seedCreditProduct(t, db, tenant)

	checkoutID := payAnOrderWithSku(t, base, sku, 7)

	// The task must reach DELIVERED. RESULT_UNKNOWN means Billing refused or was
	// unreachable — a real outcome, and not one this test should paper over.
	deadline := time.Now().Add(120 * time.Second)
	var state string
	for {
		state = taskState(t, db, checkoutID, "AI_CREDIT")
		if state == "DELIVERED" {
			break
		}
		if state == "FAILED" {
			t.Fatalf("the AI credit task for checkout %d FAILED: %s", checkoutID, lastError(t, db, checkoutID))
		}
		if time.Now().After(deadline) {
			t.Fatalf("the AI credit task for checkout %d is %q after 120s: %s",
				checkoutID, state, lastError(t, db, checkoutID))
		}
		time.Sleep(time.Second)
	}

	// Exactly one effect: the grant is written once, with the terminal state.
	if effects := countEffects(t, db, checkoutID); effects != 1 {
		t.Fatalf("checkout %d has %d effects for its AI line, want exactly 1", checkoutID, effects)
	}

	// Billing's own ledger is the independent witness: one topup for the
	// reference the executor used. Asserting only on Trade's effect row would
	// pass if the effect were written without Billing ever being credited.
	credited := billingTopupsFor(t, billing, checkoutID)
	if credited != 1 {
		t.Fatalf("Billing recorded %d topups for checkout %d, want 1", credited, checkoutID)
	}
}

// subjectOfToken returns the verified subject the token carries. The workspace
// row is keyed on it, and the checkout resolves the workspace from the token —
// not from the request body — so seeding anything else would prove nothing.
func subjectOfToken(t *testing.T) string {
	t.Helper()
	subject := os.Getenv("MARKET_E2E_SUBJECT")
	if subject == "" {
		t.Skip("MARKET_E2E_SUBJECT is not set: the buyer's Keycloak subject is needed to seed a workspace")
	}
	return subject
}

// seedWorkspace gives the buyer a default AI workspace, which checkout requires
// before it will accept an AI line.
func seedWorkspace(t *testing.T, db *sql.DB, subject string) int64 {
	t.Helper()
	// A workspace id of its own, derived from the subject so a re-run converges
	// rather than inserting a second default.
	var workspace int64
	if err := db.QueryRow(
		`SELECT workspace_id FROM ai_workspace_membership
		 WHERE subject_id = ? AND is_default = TRUE`, subject).Scan(&workspace); err == nil {
		return workspace
	}
	if err := db.QueryRow(`SELECT COALESCE(MAX(workspace_id), 9000) + 1 FROM ai_workspace_membership`).
		Scan(&workspace); err != nil {
		t.Fatalf("next workspace id: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO ai_workspace_membership
		(subject_id, workspace_id, workspace_kind, is_default) VALUES (?, ?, 'PERSONAL', TRUE)`,
		subject, workspace); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	return workspace
}

// seedCreditProduct seeds a published CREDIT product with its price and stock.
// The entitlement plan reference is what the executor sends to Billing.
func seedCreditProduct(t *testing.T, db *sql.DB, tenant int64) int64 {
	t.Helper()
	res, err := db.Exec(`INSERT INTO product (shop_id, name, spec, ai_product,
		entitlement_plan_ref, entitlement_kind, status, version)
		VALUES (7, '端到端 AI 额度', 'e2e', 1, ?, 'CREDIT', 'PUBLISHED', 1)`,
		"plan-e2e-"+strconv.FormatInt(tenant, 10))
	if err != nil {
		t.Fatalf("seed credit product: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("seed credit product id: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO sku_price (sku_id, version, price_cents) VALUES (?, 1, 500)`, id); err != nil {
		t.Fatalf("seed credit price: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO inventory_ledger
		(sku_id, ordinary_available, traceable_total) VALUES (?, 10, 10)`, id); err != nil {
		t.Fatalf("seed credit inventory: %v", err)
	}
	return id
}

// payAnOrderWithSku is payAnOrder for a caller that chose the product itself.
func payAnOrderWithSku(t *testing.T, base string, sku, shop int64) int64 {
	t.Helper()
	token := os.Getenv("MARKET_E2E_TOKEN")
	if token == "" {
		token = mintToken(t)
	}
	if token == "" {
		t.Skip("no token is available: set MARKET_E2E_TOKEN or the grant variables")
	}
	client := &http.Client{Timeout: 20 * time.Second}
	run := strconv.FormatInt(time.Now().UnixNano(), 10)
	// The cart is per subject and outlives a run; leaving old lines in it would
	// put their products on this checkout and make the effect count describe
	// more than the one line this test seeded.
	if left := emptyCart(t, client, base, token); left != 0 {
		t.Fatalf("cart still holds %d line(s) after emptying it", left)
	}

	var cart struct {
		PayableCents int64 `json:"payableCents"`
	}
	callJSON(t, client, "POST", base+"/api/cart/lines", token, map[string]any{
		"skuId": sku, "productId": sku, "shopId": shop, "quantity": 1, "operationId": "ai-add-" + run,
	}, &cart)

	var order struct {
		OrderID      int64 `json:"orderId"`
		QuoteVersion int64 `json:"quoteVersion"`
	}
	callJSON(t, client, "POST", base+"/api/checkout", token, map[string]any{
		"cartId": "cart-ai-" + run, "operationId": "ai-confirm-" + run,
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
			"operationId": "ai-pay-" + run}, &payment)

	body := fmt.Sprintf(`{"provider":"e2e","tradeId":%d,"amountCents":%d,"status":"SUCCESS"}`,
		payment.TradeID, cart.PayableCents)
	callSigned(t, client, base+"/api/payments/callback", []byte(body))
	return order.OrderID
}

func taskState(t *testing.T, db *sql.DB, checkoutID int64, kind string) string {
	t.Helper()
	var state string
	err := db.QueryRow(`SELECT state FROM fulfillment_task WHERE order_id = ? AND kind = ?
		ORDER BY id DESC LIMIT 1`, checkoutID, kind).Scan(&state)
	if err == sql.ErrNoRows {
		return ""
	}
	if err != nil {
		t.Fatalf("read task state: %v", err)
	}
	return state
}

func lastError(t *testing.T, db *sql.DB, checkoutID int64) string {
	t.Helper()
	var reason sql.NullString
	if err := db.QueryRow(`SELECT last_error FROM fulfillment_task WHERE order_id = ?
		ORDER BY id DESC LIMIT 1`, checkoutID).Scan(&reason); err != nil {
		return ""
	}
	return reason.String
}

// billingTopupsFor counts Billing's ledger rows for this checkout's reference.
//
// The executor's reference is derived from (kind, order, line); this reads the
// same shape Billing stores, so the count is Billing's answer, not Trade's.
func billingTopupsFor(t *testing.T, db *sql.DB, checkoutID int64) int {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM topups WHERE ref_type = 'mall-credit'
		AND ref_id LIKE ?`, fmt.Sprintf("%d:%%", checkoutID)).Scan(&count); err != nil {
		t.Fatalf("count billing topups: %v", err)
	}
	return count
}

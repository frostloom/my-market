//go:build e2e_commerce || e2e_commerce_async

// Package e2e holds the cross-service parity tests for the commerce cutover.
//
// These tests need a running stack; they skip when no stack is configured, so
// `go test ./...` on a laptop stays meaningful. They never pass without
// exercising anything: every assertion runs after a real HTTP call to the stack
// named by MARKET_E2E_BASE_URL.
package e2e

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

// TestCommerceApi drives the Java shopping API end to end.
//
// The Java trade service is the authority for ordinary stock and orders, but
// until now nothing could call it: the cart, checkout, payment and after-sale
// services existed only behind in-memory fakes. This test is the proof that the
// HTTP layer, the JDBC adapters and the account isolation all fit together — a
// buyer adds to a cart, checks out, pays, reads the order back as PAID, and
// asks for an after-sale on one of its lines.
//
// It talks to the stack the way the customer app does: the trade service on
// MARKET_E2E_BASE_URL, with a bearer token minted by the realm. Seeding the
// catalog is the one thing it does out of band, through the compose MySQL: the
// merchant's own product endpoint is the edge's, and this test is about the
// buyer's path.
//
// Run with:
//
//	go test -tags e2e_commerce ./tests/e2e/... -run TestCommerceApi -v
//
// The asynchronous chain has its own tag so the synchronous parity run does not
// wait on a broker: go test -tags e2e_commerce_async ./tests/e2e/... -run TestCommerceAsyncPipeline
//
// Environment:
//
//	MARKET_E2E_BASE_URL      the trade service, e.g. http://127.0.0.1:18092
//	MARKET_E2E_TOKEN         a bearer token carrying the my-market-api audience
//	MARKET_E2E_MYSQL_DSN     optional; seeds a product. root:root@tcp(127.0.0.1:3307)/commerce
//	MARKET_E2E_SKU / MARKET_E2E_SHOP  optional; a product already seeded out of band.
//	                          When set, the test does not need a DSN at all.
//	MARKET_E2E_CALLBACK_SECRET  the deployment's PAY_CALLBACK_SECRET, for the signed callback
//
// Instead of MARKET_E2E_TOKEN, the test can mint its own token from a
// password grant when these three are set. That is how a local stack is
// driven: the realm ships no user, so the credentials are a developer's own
// throwaway account, never a credential the repository holds.
//
//	MARKET_E2E_TOKEN_URL     the realm's token endpoint
//	MARKET_E2E_CLIENT_ID     a direct-grant client in that realm
//	MARKET_E2E_USERNAME / MARKET_E2E_PASSWORD   the account to sign in as
func TestCommerceApi(t *testing.T) {
	base := os.Getenv("MARKET_E2E_BASE_URL")
	token := os.Getenv("MARKET_E2E_TOKEN")
	if token == "" {
		token = mintToken(t)
	}
	if base == "" || token == "" {
		t.Skip("MARKET_E2E_BASE_URL and a token (MARKET_E2E_TOKEN or the grant variables) are not set: no stack to drive")
	}
	client := &http.Client{Timeout: 20 * time.Second}

	// The cart belongs to the buyer and survives between runs, so a second run
	// would otherwise start with the previous run's lines and fail on "one line
	// of two units". Emptying it through the API is also the honest setup: the
	// test's subject is the buyer's path, and that path includes removing lines.
	emptyCart(t, client, base, token)
	// Command keys must differ per run: a fixed one is the buyer's retry key, so
	// the second run would replay the first run's add and checkout instead of
	// performing them. That is the idempotency working, not a cart bug.
	run := strconv.FormatInt(time.Now().UnixNano(), 10)

	sku, shop := seedSellableProduct(t)

	var cart struct {
		CartVersion   int64 `json:"cartVersion"`
		ShippingCents int64 `json:"shippingCents"`
		PayableCents  int64 `json:"payableCents"`
		Lines         []struct {
			SkuID          int64  `json:"skuId"`
			Quantity       int64  `json:"quantity"`
			UnitPriceCents int64  `json:"unitPriceCents"`
			ProductName    string `json:"productName"`
		} `json:"lines"`
	}
	callJSON(t, client, http.MethodPost, base+"/api/cart/lines", token, map[string]any{
		"skuId": sku, "productId": sku, "shopId": shop, "quantity": 2, "operationId": "e2e-add-" + run,
	}, &cart)
	if len(cart.Lines) != 1 || cart.Lines[0].Quantity != 2 {
		t.Fatalf("cart has %+v, want one line of two units", cart.Lines)
	}
	if cart.Lines[0].UnitPriceCents != 1990 || cart.ShippingCents != 800 {
		t.Fatalf("cart priced at %+v with shipping %d, want 1990 and 800",
			cart.Lines[0], cart.ShippingCents)
	}
	if cart.PayableCents != 2*1990+800 {
		t.Fatalf("cart payable %d, want %d", cart.PayableCents, 2*1990+800)
	}

	var order struct {
		OrderID          int64   `json:"orderId"`
		PayableCents     int64   `json:"payableCents"`
		QuoteVersion     int64   `json:"quoteVersion"`
		Status           string  `json:"status"`
		MerchantOrderIDs []int64 `json:"merchantOrderIds"`
	}
	callJSON(t, client, http.MethodPost, base+"/api/checkout", token, map[string]any{
		"cartId": "cart-1", "operationId": "e2e-confirm-" + run,
	}, &order)
	if order.OrderID == 0 || order.Status != "PENDING_PAYMENT" {
		t.Fatalf("checkout returned %+v, want a pending order", order)
	}

	// A retried confirm is the same command: the server returns the order it
	// already made rather than a second one.
	var replay struct {
		OrderID int64 `json:"orderId"`
	}
	callJSON(t, client, http.MethodPost, base+"/api/checkout", token, map[string]any{
		"cartId": "cart-1", "operationId": "e2e-confirm-" + run,
	}, &replay)
	if replay.OrderID != order.OrderID {
		t.Fatalf("a retried confirm made order %d, want %d", replay.OrderID, order.OrderID)
	}

	var payment struct {
		TradeID     int64 `json:"tradeId"`
		AmountCents int64 `json:"amountCents"`
		CheckoutID  int64 `json:"checkoutId"`
	}
	callJSON(t, client, http.MethodPost,
		fmt.Sprintf("%s/api/payments/checkouts/%d/begin", base, order.OrderID), token,
		map[string]any{"amountCents": order.PayableCents, "quoteVersion": order.QuoteVersion,
			"operationId": "e2e-pay-" + run},
		&payment)
	if payment.TradeID == 0 {
		t.Fatalf("begin payment returned %+v", payment)
	}

	// The provider's callback carries no user token, but it does carry the
	// provider's HMAC signature — the same rule the Go BFF applies to this
	// endpoint. Without it anyone who can reach the port settles any order.
	callbackBody, err := json.Marshal(map[string]any{
		"provider": "e2e", "tradeId": payment.TradeID, "amountCents": order.PayableCents,
		"status": "SUCCESS",
	})
	if err != nil {
		t.Fatalf("encode callback: %v", err)
	}
	callSigned(t, client, base+"/api/payments/callback", callbackBody)

	// An unsigned callback must not settle anything: the same body, no header.
	unsigned, err := http.NewRequest(http.MethodPost, base+"/api/payments/callback",
		bytes.NewReader(callbackBody))
	if err != nil {
		t.Fatalf("build unsigned callback: %v", err)
	}
	unsigned.Header.Set("Content-Type", "application/json")
	if resp, err := client.Do(unsigned); err != nil {
		t.Fatalf("unsigned callback: %v", err)
	} else {
		resp.Body.Close() //nolint:errcheck // read side discarded
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unsigned callback answered %d, want 401", resp.StatusCode)
		}
	}

	var paid struct {
		OrderID      int64  `json:"orderId"`
		Status       string `json:"status"`
		PayableCents int64  `json:"payableCents"`
		Lines        []struct {
			LineID         int64 `json:"lineId"`
			AllocatedCents int64 `json:"allocatedCents"`
		} `json:"lines"`
	}
	callJSON(t, client, http.MethodGet, fmt.Sprintf("%s/api/orders/%d", base, order.OrderID), token,
		nil, &paid)
	if paid.Status != "PAID" {
		t.Fatalf("order %d is %s after a successful callback, want PAID", paid.OrderID, paid.Status)
	}
	if paid.PayableCents != order.PayableCents || len(paid.Lines) != 1 {
		t.Fatalf("order read back as %+v", paid)
	}

	var afterSale struct {
		RequestID int64  `json:"requestId"`
		LineID    int64  `json:"lineId"`
		Status    string `json:"status"`
	}
	callJSON(t, client, http.MethodPost,
		fmt.Sprintf("%s/api/orders/lines/%d/after-sales", base, paid.Lines[0].LineID), token,
		map[string]any{"quantity": 1, "reason": "e2e", "operationId": "e2e-aftersale-" + run},
		&afterSale)
	if afterSale.RequestID == 0 || afterSale.Status != "REQUESTED" {
		t.Fatalf("after-sale returned %+v", afterSale)
	}
}

// emptyCart removes every line the buyer's cart currently holds.
//
// A cart is per subject and outlives a test run; the DELETE endpoint is a no-op
// for a line that is not there, so calling it for each visible line converges.
// It returns the remaining line count so a caller that needs an empty cart can
// fail loudly instead of asserting against a dirty one.
func emptyCart(t *testing.T, client *http.Client, base, token string) int {
	t.Helper()
	var view struct {
		Lines []struct {
			SkuID int64 `json:"skuId"`
		} `json:"lines"`
	}
	callJSON(t, client, http.MethodGet, base+"/api/cart", token, nil, &view)
	for _, line := range view.Lines {
		callJSON(t, client, http.MethodDelete,
			fmt.Sprintf("%s/api/cart/lines/%d", base, line.SkuID), token, nil, &view)
	}
	callJSON(t, client, http.MethodGet, base+"/api/cart", token, nil, &view)
	return len(view.Lines)
}

// mintToken signs in with a password grant and returns the access token.
//
// It returns "" when the grant variables are not set, so the caller skips
// rather than fails. The token is never logged: a failure names the status
// and the endpoint, not the response body, because the body is a credential.
// mintToken is shared by the commerce and agent e2e tests (both build under
// different tags); it lives here because this is the file the build tag
// e2e_commerce brings in.
func mintToken(t *testing.T) string {
	t.Helper()
	tokenURL := os.Getenv("MARKET_E2E_TOKEN_URL")
	clientID := os.Getenv("MARKET_E2E_CLIENT_ID")
	username := os.Getenv("MARKET_E2E_USERNAME")
	password := os.Getenv("MARKET_E2E_PASSWORD")
	if tokenURL == "" || clientID == "" || username == "" || password == "" {
		return ""
	}
	form := url.Values{
		"grant_type": {"password"},
		"client_id":  {clientID},
		"username":   {username},
		"password":   {password},
	}
	response, err := http.PostForm(tokenURL, form)
	if err != nil {
		t.Fatalf("token endpoint %s: %v", tokenURL, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("token endpoint %s answered %d", tokenURL, response.StatusCode)
	}
	var body struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil || body.AccessToken == "" {
		t.Fatalf("token endpoint %s returned no access token", tokenURL)
	}
	return body.AccessToken
}

// seedSellableProduct writes a published product with a price, stocks its SKU
// in the trade ledger, and returns the product id (which is also its SKU in
// this release) and the shop it belongs to.
//
// The stock row is what the checkout reserves against. Without it the confirm
// is refused with an insufficient-stock conflict and the test never reaches
// payment — which is exactly what happened before this seeding existed: the
// fixture looked complete and the path it was meant to prove could not run.
//
// It skips rather than fails when neither a DSN nor a pre-seeded SKU is
// configured: the buyer path above is the subject of this test, and a stack
// without a seeded catalog cannot run it. A DSN is the usual route; the two
// SKU variables exist for a stack whose database the test cannot reach, where
// an operator seeds the product (and its stock) through their own tooling.
func seedSellableProduct(t *testing.T) (sku, shop int64) {
	t.Helper()
	if raw := os.Getenv("MARKET_E2E_SKU"); raw != "" {
		sku, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			t.Fatalf("MARKET_E2E_SKU is not a number: %v", err)
		}
		shop, err := strconv.ParseInt(os.Getenv("MARKET_E2E_SHOP"), 10, 64)
		if err != nil {
			t.Fatalf("MARKET_E2E_SHOP is not a number: %v", err)
		}
		return sku, shop
	}
	dsn := os.Getenv("MARKET_E2E_MYSQL_DSN")
	if dsn == "" {
		t.Skip("MARKET_E2E_MYSQL_DSN / MARKET_E2E_SKU are not set: cannot seed a sellable product")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("open mysql: %v", err)
	}
	defer db.Close()
	res, err := db.Exec(`INSERT INTO product (shop_id, name, spec, ai_product,
		entitlement_plan_ref, entitlement_kind, status, version)
		VALUES (7, '端到端测试商品', 'e2e', 0, NULL, 'NONE', 'PUBLISHED', 1)`)
	if err != nil {
		t.Fatalf("seed product: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("seed product id: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO sku_price (sku_id, version, price_cents) VALUES (?, 1, 1990)`, id); err != nil {
		t.Fatalf("seed price: %v", err)
	}
	// Enough stock for the two units the buyer orders. The DSN names the
	// commerce schema, which is also where the trade migrations put the ledger:
	// both modules share one database, each with its own account and tables.
	if _, err := db.Exec(`INSERT INTO inventory_ledger
		(sku_id, ordinary_available, traceable_total) VALUES (?, 10, 10)`, id); err != nil {
		t.Fatalf("seed inventory: %v", err)
	}
	return id, 7
}

func callJSON(t *testing.T, client *http.Client, method, url, token string, body, out any) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode %s %s: %v", method, url, err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, url, err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		t.Fatalf("%s %s: got %d, body %s", method, url, resp.StatusCode, raw)
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s: decode %s: %v", method, url, raw, err)
		}
	}
}

// callSigned posts a provider callback with the HMAC the provider would send.
// MARKET_E2E_CALLBACK_SECRET is the deployment's PAY_CALLBACK_SECRET; the
// signature is over the exact bytes sent, which is what the service verifies.
func callSigned(t *testing.T, client *http.Client, url string, body []byte) {
	t.Helper()
	secret := os.Getenv("MARKET_E2E_CALLBACK_SECRET")
	if secret == "" {
		t.Fatalf("MARKET_E2E_CALLBACK_SECRET is required for the signed callback")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build %s: %v", url, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Signature", hex.EncodeToString(mac.Sum(nil)))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s: %v", url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: got %d, body %s", url, resp.StatusCode, raw)
	}
}

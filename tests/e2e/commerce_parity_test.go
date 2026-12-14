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
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

// TestCommerceParity is the whole-chain contract test for the cutover.
//
// The legacy Go commerce entry is being replaced by Java, while recharge
// (billing), the seckill path and AI billing stay where they are. This test
// proves the parts that must not regress, one subtest each, against one running
// stack. Run it against the pre-cutover stack to pin the baseline and against
// the post-cutover stack to prove the baseline still holds.
func TestCommerceParity(t *testing.T) {
	base := os.Getenv("MARKET_E2E_BASE_URL")
	if base == "" {
		t.Skip("MARKET_E2E_BASE_URL is not set: no stack to compare against")
	}
	client := &http.Client{Timeout: 15 * time.Second}

	t.Run("legacyRechargeStillWorks", func(t *testing.T) {
		if os.Getenv("MARKET_E2E_JAVA_BASE_URL") != "" {
			t.Skip("post-cutover recharge is exercised by javaRechargeCreditsAiBalance")
		}
		// A fresh buyer starts at zero, so the credit is exactly what the goods
		// promise. A recharge must credit the wallet by face value plus bonus,
		// and the legacy path went through Go billing.
		account := registerFreshAccount(t, client, base)
		session := account.sessionToken
		goods := rechargeGoods(t, client, base, session)
		want := goods.faceValueCent + goods.bonusCent

		before := walletBalance(t, client, base, session)
		orderNo := createRecharge(t, client, base, session, goods.id)
		payOrder(t, client, base, session, orderNo)

		after := pollBalance(t, client, base, session, before+want, 10*time.Second)
		if diff := after - before; diff != want {
			t.Fatalf("recharge credited %d cents, want %d (face %d + bonus %d)",
				diff, want, goods.faceValueCent, goods.bonusCent)
		}
	})

	t.Run("javaRechargeCreditsAiBalance", func(t *testing.T) {
		javaBase := os.Getenv("MARKET_E2E_JAVA_BASE_URL")
		if javaBase == "" {
			t.Skip("MARKET_E2E_JAVA_BASE_URL is not set: the cutover stack is not up")
		}
		javaSession := os.Getenv("MARKET_E2E_JAVA_TOKEN")
		if javaSession == "" {
			javaSession = javaTokenFor(t)
		}
		billingDSN := os.Getenv("MARKET_E2E_BILLING_MYSQL_DSN")
		callbackSecret := os.Getenv("MARKET_E2E_CALLBACK_SECRET")
		if billingDSN == "" || callbackSecret == "" {
			t.Skip("billing DSN and callback secret are required for Java recharge parity")
		}
		subject := jwtSubject(t, javaSession)
		product := seedParityCredit(t, subject, billingDSN)
		orderID := purchaseParityProduct(t, client, javaBase, javaSession, product,
			callbackSecret, "parity-credit")
		if !waitForBillingCredit(t, billingDSN, orderID, 60*time.Second) {
			t.Fatalf("Billing did not record a topup for Java checkout %d", orderID)
		}
		lineID := javaOrderLineID(t, client, javaBase, javaSession, orderID)
		afterSaleResp := post(t, client,
			fmt.Sprintf("%s/api/orders/lines/%d/after-sales", javaBase, lineID),
			map[string]any{"quantity": 1, "reason": "parity refund intake",
				"operationId": "parity-refund-" + strconv.FormatInt(orderID, 10)}, javaSession)
		if afterSaleResp.StatusCode != http.StatusCreated {
			t.Fatalf("Java after-sale request: got %d, body %s",
				afterSaleResp.StatusCode, readBody(afterSaleResp))
		}
		defer afterSaleResp.Body.Close()
		var afterSale struct {
			RequestID int64  `json:"requestId"`
			Status    string `json:"status"`
		}
		if err := json.NewDecoder(afterSaleResp.Body).Decode(&afterSale); err != nil {
			t.Fatalf("decode Java after-sale: %v", err)
		}
		if afterSale.RequestID == 0 || afterSale.Status != "REQUESTED" {
			t.Fatalf("Java after-sale returned %+v", afterSale)
		}
		if os.Getenv("MARKET_E2E_REFUND_EXECUTION") == "1" {
			decisionResp := post(t, client,
				fmt.Sprintf("%s/api/after-sales/%d/decision", javaBase, afterSale.RequestID),
				map[string]any{"decision": "APPROVE", "expectedVersion": 0}, javaSession)
			if decisionResp.StatusCode != http.StatusOK {
				t.Fatalf("Java after-sale decision: got %d, body %s",
					decisionResp.StatusCode, readBody(decisionResp))
			}
			readBody(decisionResp)
			operatorToken := os.Getenv("MARKET_E2E_OPERATOR_TOKEN")
			if operatorToken == "" {
				operatorToken = operatorTokenFor(t)
			}
			refundResp := post(t, client,
				fmt.Sprintf("%s/api/after-sales/%d/refund", javaBase, afterSale.RequestID),
				map[string]any{"generation": 1}, operatorToken)
			if refundResp.StatusCode != http.StatusOK {
				t.Fatalf("Java refund execution: got %d, body %s",
					refundResp.StatusCode, readBody(refundResp))
			}
			defer refundResp.Body.Close()
			var refunded struct {
				Status string `json:"status"`
			}
			if err := json.NewDecoder(refundResp.Body).Decode(&refunded); err != nil {
				t.Fatalf("decode Java refund: %v", err)
			}
			if refunded.Status != "SUCCEEDED" {
				t.Fatalf("Java refund returned %+v", refunded)
			}
		}
	})

	t.Run("javaMonthlyCardActivatesBillingSubscription", func(t *testing.T) {
		javaBase := os.Getenv("MARKET_E2E_JAVA_BASE_URL")
		if javaBase == "" {
			t.Skip("MARKET_E2E_JAVA_BASE_URL is not set: the cutover stack is not up")
		}
		javaSession := os.Getenv("MARKET_E2E_JAVA_TOKEN")
		if javaSession == "" {
			javaSession = javaTokenFor(t)
		}
		billingDSN := os.Getenv("MARKET_E2E_BILLING_MYSQL_DSN")
		callbackSecret := os.Getenv("MARKET_E2E_CALLBACK_SECRET")
		if billingDSN == "" || callbackSecret == "" {
			t.Skip("billing DSN and callback secret are required for Java subscription parity")
		}
		subject := jwtSubject(t, javaSession)
		product, workspace, planID := seedParitySubscription(t, subject, billingDSN)
		orderID := purchaseParityProduct(t, client, javaBase, javaSession, product,
			callbackSecret, "parity-subscription")
		if !waitForActiveSubscription(t, billingDSN, orderID, workspace, planID, 60*time.Second) {
			t.Fatalf("Billing did not activate workspace %d plan %d for checkout %d",
				workspace, planID, orderID)
		}
	})

	t.Run("javaOrdinaryPurchaseReplacesGoWritePath", func(t *testing.T) {
		// After the cutover the ordinary commerce paths are Java's. This runs
		// against the Java base URL with a fresh buyer: catalogue, cart,
		// checkout and order read must all stay on one authority, while the Go
		// BFF refuses the corresponding old write path.
		javaBase := os.Getenv("MARKET_E2E_JAVA_BASE_URL")
		if javaBase == "" {
			t.Skip("MARKET_E2E_JAVA_BASE_URL is not set: the cutover stack is not up")
		}
		account := registerFreshAccount(t, client, base)
		javaSession := os.Getenv("MARKET_E2E_JAVA_TOKEN")
		if javaSession == "" {
			javaSession = javaTokenFor(t)
		}
		product := seedParityOffer(t)
		session := account.sessionToken
		catalogResp := get(t, client, javaBase+"/api/catalog/products", javaSession)
		if catalogResp.StatusCode != http.StatusOK {
			t.Fatalf("Java catalogue: got %d, body %s",
				catalogResp.StatusCode, readBody(catalogResp))
		}
		defer catalogResp.Body.Close()
		var catalog []struct {
			ProductID int64  `json:"productId"`
			SkuID     int64  `json:"skuId"`
			ShopID    int64  `json:"shopId"`
			Name      string `json:"name"`
		}
		if err := json.NewDecoder(catalogResp.Body).Decode(&catalog); err != nil {
			t.Fatalf("decode Java catalogue: %v", err)
		}
		found := false
		for _, item := range catalog {
			if item.SkuID == product.SkuID {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("seeded parity SKU %d is not in the Java catalogue", product.SkuID)
		}
		run := fmt.Sprintf("%d", time.Now().UnixNano())
		cartResp := post(t, client, javaBase+"/api/cart/lines", map[string]any{
			"skuId": product.SkuID, "productId": product.ProductID,
			"shopId": product.ShopID, "quantity": 1, "operationId": "parity-add-" + run,
		}, javaSession)
		if cartResp.StatusCode != http.StatusOK {
			t.Fatalf("Java add cart line: got %d, body %s",
				cartResp.StatusCode, readBody(cartResp))
		}
		readBody(cartResp)

		checkoutResp := post(t, client, javaBase+"/api/checkout", map[string]any{
			"operationId": "parity-checkout-" + run,
		}, javaSession)
		if checkoutResp.StatusCode != http.StatusCreated {
			t.Fatalf("Java checkout: got %d, body %s",
				checkoutResp.StatusCode, readBody(checkoutResp))
		}
		defer checkoutResp.Body.Close()
		var order struct {
			OrderID int64  `json:"orderId"`
			Status  string `json:"status"`
		}
		if err := json.NewDecoder(checkoutResp.Body).Decode(&order); err != nil {
			t.Fatalf("decode Java checkout: %v", err)
		}
		if order.OrderID == 0 || order.Status != "PENDING_PAYMENT" {
			t.Fatalf("Java checkout returned %+v", order)
		}

		orderResp := get(t, client, fmt.Sprintf("%s/api/orders/%d", javaBase, order.OrderID), javaSession)
		if orderResp.StatusCode != http.StatusOK {
			t.Fatalf("Java order read: got %d, body %s",
				orderResp.StatusCode, readBody(orderResp))
		}
		readBody(orderResp)

		// The Go BFF must refuse the same path once COMMERCE_ENTRY=java: two
		// implementations serving one path is the double-write the cutover
		// removes.
		refused := get(t, client, base+"/api/v1/goods", session)
		defer refused.Body.Close()
		if refused.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("Go goods after the cutover: got %d, want 503 (body %s)",
				refused.StatusCode, readBody(refused))
		}
	})

	t.Run("seckillReservationIsStillServedByGo", func(t *testing.T) {
		// Seckill stays on Go. The list call proves the route survived; an empty
		// list is a valid answer when no campaign is running.
		session := registerFresh(t, client, base)
		resp := get(t, client, base+"/api/v1/seckill/activities", session)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("list seckill activities: got %d, body %s", resp.StatusCode, readBody(resp))
		}
		readBody(resp)
	})
}

type parityOffer struct {
	ProductID int64
	SkuID     int64
	ShopID    int64
}

// seedParityOffer gives the cutover test one published product with isolated
// ordinary stock. It needs the commerce schema DSN because stock and catalogue
// are authorities with no public test-only seeding endpoint.
func seedParityOffer(t *testing.T) parityOffer {
	t.Helper()
	dsn := os.Getenv("MARKET_E2E_MYSQL_DSN")
	if dsn == "" {
		t.Skip("MARKET_E2E_MYSQL_DSN is not set: cannot seed Java commerce stock")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("open commerce MySQL: %v", err)
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		t.Fatalf("ping commerce MySQL: %v", err)
	}
	id := time.Now().UnixNano()%1_000_000_000 + 1_000_000_000
	offer := parityOffer{ProductID: id, SkuID: id, ShopID: 7}
	if _, err := db.Exec(`INSERT INTO product
(id,shop_id,name,spec,ai_product,entitlement_plan_ref,entitlement_kind,status,version)
VALUES (?,?,'Cutover parity item','one','0',NULL,'NONE','PUBLISHED',1)`,
		offer.ProductID, offer.ShopID); err != nil {
		t.Fatalf("seed product: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO sku_price (sku_id,version,price_cents)
VALUES (?,1,1990)`, offer.SkuID); err != nil {
		t.Fatalf("seed SKU price: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO inventory_ledger
(sku_id,ordinary_available,traceable_total,version) VALUES (?,10,10,1)`, offer.SkuID); err != nil {
		t.Fatalf("seed inventory: %v", err)
	}
	return offer
}

func seedParityCredit(t *testing.T, subject, billingDSN string) parityOffer {
	t.Helper()
	dsn := os.Getenv("MARKET_E2E_MYSQL_DSN")
	if dsn == "" {
		t.Skip("MARKET_E2E_MYSQL_DSN is not set: cannot seed Java commerce stock")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("open commerce MySQL: %v", err)
	}
	defer db.Close()
	workspace := parityWorkspace(t, db, subject)
	ensureParityBillingTenant(t, billingDSN, workspace)
	id := time.Now().UnixNano()%1_000_000_000 + 2_000_000_000
	offer := parityOffer{ProductID: id, SkuID: id, ShopID: 7}
	if _, err := db.Exec(`INSERT INTO product
(id,shop_id,name,spec,ai_product,entitlement_plan_ref,entitlement_kind,status,version)
VALUES (?,?,'Cutover parity credit','credits',1,?,'CREDIT','PUBLISHED',1)`,
		offer.ProductID, offer.ShopID, "parity-"+strconv.FormatInt(workspace, 10)); err != nil {
		t.Fatalf("seed credit product: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO sku_price (sku_id,version,price_cents)
VALUES (?,1,500)`, offer.SkuID); err != nil {
		t.Fatalf("seed credit price: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO inventory_ledger
(sku_id,ordinary_available,traceable_total,version) VALUES (?,10,10,1)`, offer.SkuID); err != nil {
		t.Fatalf("seed credit inventory: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO shop_membership (subject_id,shop_id,role)
VALUES (?,7,'OWNER') ON DUPLICATE KEY UPDATE role='OWNER'`, subject); err != nil {
		t.Fatalf("seed parity shop owner: %v", err)
	}
	return offer
}

func seedParitySubscription(t *testing.T, subject, billingDSN string) (parityOffer, int64, int64) {
	t.Helper()
	dsn := os.Getenv("MARKET_E2E_MYSQL_DSN")
	if dsn == "" {
		t.Skip("MARKET_E2E_MYSQL_DSN is not set: cannot seed Java commerce stock")
	}
	commerce, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("open commerce MySQL: %v", err)
	}
	defer commerce.Close()
	workspace := parityWorkspace(t, commerce, subject)
	ensureParityBillingTenant(t, billingDSN, workspace)
	billing, err := sql.Open("mysql", billingDSN)
	if err != nil {
		t.Fatalf("open Billing MySQL: %v", err)
	}
	defer billing.Close()
	var planID int64
	if err := billing.QueryRow(`SELECT COALESCE(MAX(id),9000)+1 FROM plans`).Scan(&planID); err != nil {
		t.Fatalf("next parity plan: %v", err)
	}
	if _, err := billing.Exec(`INSERT INTO plans
(id,name,plan_type,price_money,validity_days,refresh_hours,window_quota_cent,
 week_quota_cent,cycle_quota_cent,tier_quota,status)
VALUES (?,?,'recurring',5,30,5,100,100,100,JSON_OBJECT('standard',1000000),0)`,
		planID, "parity-plan-"+strconv.FormatInt(planID, 10)); err != nil {
		t.Fatalf("seed parity plan: %v", err)
	}
	id := time.Now().UnixNano()%1_000_000_000 + 3_000_000_000
	offer := parityOffer{ProductID: id, SkuID: id, ShopID: 7}
	if _, err := commerce.Exec(`INSERT INTO product
(id,shop_id,name,spec,ai_product,entitlement_plan_ref,entitlement_kind,status,version)
VALUES (?,?,'Cutover parity subscription','monthly',1,?,'SUBSCRIPTION','PUBLISHED',1)`,
		offer.ProductID, offer.ShopID, strconv.FormatInt(planID, 10)); err != nil {
		t.Fatalf("seed subscription product: %v", err)
	}
	if _, err := commerce.Exec(`INSERT INTO sku_price (sku_id,version,price_cents)
VALUES (?,1,500)`, offer.SkuID); err != nil {
		t.Fatalf("seed subscription price: %v", err)
	}
	if _, err := commerce.Exec(`INSERT INTO inventory_ledger
(sku_id,ordinary_available,traceable_total,version) VALUES (?,10,10,1)`, offer.SkuID); err != nil {
		t.Fatalf("seed subscription inventory: %v", err)
	}
	return offer, workspace, planID
}

func parityWorkspace(t *testing.T, db *sql.DB, subject string) int64 {
	t.Helper()
	var workspace int64
	err := db.QueryRow(`SELECT workspace_id FROM ai_workspace_membership
WHERE subject_id = ? AND is_default = TRUE`, subject).Scan(&workspace)
	if err == sql.ErrNoRows {
		if err = db.QueryRow(`SELECT COALESCE(MAX(workspace_id),9000)+1
FROM ai_workspace_membership`).Scan(&workspace); err != nil {
			t.Fatalf("next parity workspace: %v", err)
		}
		if _, err = db.Exec(`INSERT INTO ai_workspace_membership
(subject_id,workspace_id,workspace_kind,is_default) VALUES (?,?,'PERSONAL',TRUE)`,
			subject, workspace); err != nil {
			t.Fatalf("seed parity workspace: %v", err)
		}
	} else if err != nil {
		t.Fatalf("read parity workspace: %v", err)
	}
	return workspace
}

func ensureParityBillingTenant(t *testing.T, billingDSN string, workspace int64) {
	t.Helper()
	billing, err := sql.Open("mysql", billingDSN)
	if err != nil {
		t.Fatalf("open parity Billing MySQL: %v", err)
	}
	defer billing.Close()
	if _, err := billing.Exec(`INSERT INTO tenants
(id,name,status,initial_quota,ledger_balance) VALUES (?,?,'0',0,0)
ON DUPLICATE KEY UPDATE status=0`, workspace, "parity-"+strconv.FormatInt(workspace, 10)); err != nil {
		t.Fatalf("seed parity Billing tenant: %v", err)
	}
}

func purchaseParityProduct(t *testing.T, client *http.Client, base, session string,
	product parityOffer, callbackSecret, prefix string) int64 {
	t.Helper()
	run := strconv.FormatInt(time.Now().UnixNano(), 10)
	cartResp := post(t, client, base+"/api/cart/lines", map[string]any{
		"skuId": product.SkuID, "productId": product.ProductID,
		"shopId": product.ShopID, "quantity": 1, "operationId": prefix + "-add-" + run,
	}, session)
	if cartResp.StatusCode != http.StatusOK {
		t.Fatalf("Java cart add: got %d, body %s", cartResp.StatusCode, readBody(cartResp))
	}
	readBody(cartResp)
	checkoutResp := post(t, client, base+"/api/checkout", map[string]any{
		"operationId": prefix + "-checkout-" + run,
	}, session)
	if checkoutResp.StatusCode != http.StatusCreated {
		t.Fatalf("Java checkout: got %d, body %s",
			checkoutResp.StatusCode, readBody(checkoutResp))
	}
	defer checkoutResp.Body.Close()
	var order struct {
		OrderID      int64 `json:"orderId"`
		PayableCents int64 `json:"payableCents"`
		QuoteVersion int64 `json:"quoteVersion"`
	}
	if err := json.NewDecoder(checkoutResp.Body).Decode(&order); err != nil {
		t.Fatalf("decode Java checkout: %v", err)
	}
	beginResp := post(t, client,
		fmt.Sprintf("%s/api/payments/checkouts/%d/begin", base, order.OrderID),
		map[string]any{"amountCents": order.PayableCents, "quoteVersion": order.QuoteVersion,
			"operationId": prefix + "-pay-" + run}, session)
	if beginResp.StatusCode != http.StatusOK {
		t.Fatalf("Java begin payment: got %d, body %s",
			beginResp.StatusCode, readBody(beginResp))
	}
	defer beginResp.Body.Close()
	var payment struct {
		TradeID int64 `json:"tradeId"`
	}
	if err := json.NewDecoder(beginResp.Body).Decode(&payment); err != nil {
		t.Fatalf("decode Java payment: %v", err)
	}
	callbackBody := fmt.Sprintf(
		`{"provider":"parity","tradeId":%d,"amountCents":%d,"status":"SUCCESS"}`,
		payment.TradeID, order.PayableCents)
	callbackResp := postSigned(t, client, base+"/api/payments/callback",
		[]byte(callbackBody), callbackSecret)
	if callbackResp.StatusCode != http.StatusOK {
		t.Fatalf("Java payment callback: got %d, body %s",
			callbackResp.StatusCode, readBody(callbackResp))
	}
	readBody(callbackResp)
	return order.OrderID
}

func waitForActiveSubscription(t *testing.T, dsn string, orderID, workspace, planID int64,
	timeout time.Duration) bool {
	t.Helper()
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("open Billing MySQL: %v", err)
	}
	defer db.Close()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM subscriptions
WHERE tenant_id=? AND plan_id=? AND status='active'`, workspace, planID).Scan(&count); err != nil {
			t.Fatalf("read Billing subscription for checkout %d: %v", orderID, err)
		}
		if count > 0 {
			return true
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

func jwtSubject(t *testing.T, token string) string {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatal("Java buyer token is not a JWT")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode Java JWT payload: %v", err)
	}
	var claims struct {
		Subject string `json:"sub"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil || claims.Subject == "" {
		t.Fatalf("Java JWT has no subject: %v", err)
	}
	return claims.Subject
}

func postSigned(t *testing.T, client *http.Client, url string, body []byte, secret string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build signed request: %v", err)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Signature", hex.EncodeToString(mac.Sum(nil)))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	return resp
}

func waitForBillingCredit(t *testing.T, dsn string, orderID int64, timeout time.Duration) bool {
	t.Helper()
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("open Billing MySQL: %v", err)
	}
	defer db.Close()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM topups
WHERE ref_type='mall-credit' AND ref_id LIKE ?`, fmt.Sprintf("%d:%%", orderID)).Scan(&count); err != nil {
			t.Fatalf("read Billing topups: %v", err)
		}
		if count > 0 {
			return true
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

func javaOrderLineID(t *testing.T, client *http.Client, base, session string, orderID int64) int64 {
	t.Helper()
	resp := get(t, client, fmt.Sprintf("%s/api/orders/%d", base, orderID), session)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Java paid order read: got %d, body %s", resp.StatusCode, readBody(resp))
	}
	defer resp.Body.Close()
	var order struct {
		Lines []struct {
			LineID int64 `json:"lineId"`
		} `json:"lines"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&order); err != nil {
		t.Fatalf("decode Java paid order: %v", err)
	}
	if len(order.Lines) != 1 || order.Lines[0].LineID == 0 {
		t.Fatalf("Java paid order lines=%+v", order.Lines)
	}
	return order.Lines[0].LineID
}

type goods struct {
	id            int64
	faceValueCent int64
	bonusCent     int64
}

type buyerAccount struct {
	username     string
	password     string
	sessionToken string
}

// registerFresh creates a buyer so the balance starts at zero. The username is
// unique per run; the stack is disposable and the test does not clean up.
func registerFresh(t *testing.T, client *http.Client, base string) string {
	t.Helper()
	return registerFreshAccount(t, client, base).sessionToken
}

func registerFreshAccount(t *testing.T, client *http.Client, base string) buyerAccount {
	t.Helper()
	username := fmt.Sprintf("parity_%d", time.Now().UnixNano())
	password := "Passw0rd!123"
	resp := post(t, client, base+"/api/v1/auth/register", map[string]any{
		"username": username,
		"password": password,
	}, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("register: got %d, body %s", resp.StatusCode, readBody(resp))
	}
	defer resp.Body.Close()
	var body struct {
		SessionToken string `json:"session_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.SessionToken == "" {
		t.Fatalf("register returned no session token: %v", err)
	}
	return buyerAccount{username: username, password: password, sessionToken: body.SessionToken}
}

// javaTokenFor creates a disposable customer through the local Keycloak admin
// API, signs in through the production-like PKCE flow, and deletes the user.
func javaTokenFor(t *testing.T) string {
	t.Helper()
	adminPassword := os.Getenv("MARKET_E2E_KEYCLOAK_ADMIN_PASSWORD")
	if adminPassword == "" {
		t.Skip("MARKET_E2E_KEYCLOAK_ADMIN_PASSWORD is not set: no temporary Java buyer can be minted")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	cmd := exec.Command("python3", filepath.Join(root, "scripts", "dev", "oidc", "temporary_buyer_token.py"))
	cmd.Dir = root
	cmd.Env = append(os.Environ(),
		"E2E_ADMIN_PASSWORD="+adminPassword,
		"E2E_KEYCLOAK_URL="+envOr("MARKET_E2E_KEYCLOAK_URL", "http://127.0.0.1:8080"),
		"E2E_REALM="+envOr("MARKET_E2E_KEYCLOAK_REALM", "my-market"),
		"E2E_ISSUER="+envOr("MARKET_E2E_OIDC_ISSUER", "http://127.0.0.1:8080/realms/my-market"),
		"E2E_CLIENT_ID="+envOr("MARKET_E2E_OIDC_CLIENT_ID", "commerce-edge"),
		"E2E_REDIRECT="+envOr("MARKET_E2E_OIDC_REDIRECT", "http://127.0.0.1:5173/callback"),
	)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mint Java buyer token through PKCE: %v: %s", err, string(raw))
	}
	if len(raw) == 0 {
		t.Fatal("PKCE returned an empty Java buyer token")
	}
	return string(raw)
}

func operatorTokenFor(t *testing.T) string {
	t.Helper()
	adminPassword := os.Getenv("MARKET_E2E_KEYCLOAK_ADMIN_PASSWORD")
	if adminPassword == "" {
		t.Skip("MARKET_E2E_KEYCLOAK_ADMIN_PASSWORD is not set: no temporary operator token can be minted")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	cmd := exec.Command("python3",
		filepath.Join(root, "scripts", "dev", "oidc", "temporary_service_operator_token.py"))
	cmd.Dir = root
	cmd.Env = append(os.Environ(),
		"E2E_ADMIN_PASSWORD="+adminPassword,
		"E2E_KEYCLOAK_URL="+envOr("MARKET_E2E_KEYCLOAK_URL", "http://127.0.0.1:8080"),
		"E2E_REALM="+envOr("MARKET_E2E_KEYCLOAK_REALM", "my-market"),
	)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mint temporary operator token: %v: %s", err, string(raw))
	}
	return string(raw)
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

// rechargeGoods finds the first recharge product and the credit it promises.
func rechargeGoods(t *testing.T, client *http.Client, base, session string) goods {
	t.Helper()
	resp := get(t, client, base+"/api/v1/goods", session)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list goods: got %d, body %s", resp.StatusCode, readBody(resp))
	}
	defer resp.Body.Close()
	var body struct {
		Items []struct {
			ID            int64  `json:"id"`
			Type          string `json:"type"`
			FaceValueCent int64  `json:"face_value_cent"`
			BonusCent     int64  `json:"bonus_cent"`
		} `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode goods: %v", err)
	}
	for _, item := range body.Items {
		if item.Type == "recharge" {
			return goods{id: item.ID, faceValueCent: item.FaceValueCent, bonusCent: item.BonusCent}
		}
	}
	t.Fatal("no recharge product in the catalogue")
	return goods{}
}

func walletBalance(t *testing.T, client *http.Client, base, session string) int64 {
	t.Helper()
	resp := get(t, client, base+"/api/v1/me/overview", session)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("me overview: got %d, body %s", resp.StatusCode, readBody(resp))
	}
	defer resp.Body.Close()
	var body struct {
		BalanceCent int64 `json:"balance_cent"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode me overview: %v", err)
	}
	return body.BalanceCent
}

// pollBalance waits for the asynchronous payment callback and the fulfilment
// worker to credit the wallet. It fails rather than returning the last value, so
// a stack that never credits is a failure and not a silent zero.
func pollBalance(t *testing.T, client *http.Client, base, session string, want int64,
	timeout time.Duration) int64 {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last int64
	for time.Now().Before(deadline) {
		last = walletBalance(t, client, base, session)
		if last == want {
			return last
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("balance did not reach %d within %s (last %d)", want, timeout, last)
	return last
}

func createRecharge(t *testing.T, client *http.Client, base, session string, goodsID int64) string {
	t.Helper()
	resp := post(t, client, base+"/api/v1/orders", map[string]any{
		"kind":     "recharge",
		"goods_id": goodsID,
	}, session)
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("create recharge order: got %d, body %s", resp.StatusCode, readBody(resp))
	}
	defer resp.Body.Close()
	var body struct {
		OrderNo string `json:"order_no"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.OrderNo == "" {
		t.Fatalf("create recharge returned no order number: %v", err)
	}
	return body.OrderNo
}

// payOrder pays with an empty body, which the contract treats as an
// unconfirmed ordinary order; the managed-quote path needs a confirmed body.
func payOrder(t *testing.T, client *http.Client, base, session, orderNo string) {
	t.Helper()
	resp := post(t, client, base+"/api/v1/orders/"+orderNo+"/pay", nil, session)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pay %s: got %d, body %s", orderNo, resp.StatusCode, readBody(resp))
	}
	readBody(resp)
}

func get(t *testing.T, client *http.Client, url, session string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if session != "" {
		req.Header.Set("Authorization", "Bearer "+session)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	return resp
}

func post(t *testing.T, client *http.Client, url string, body map[string]any,
	session string) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(http.MethodPost, url, reader)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// The order endpoints require the header even on a pay call.
	req.Header.Set("Idempotency-Key", fmt.Sprintf("parity-%d", time.Now().UnixNano()))
	if session != "" {
		req.Header.Set("Authorization", "Bearer "+session)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	return resp
}

func readBody(resp *http.Response) string {
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	return string(raw)
}

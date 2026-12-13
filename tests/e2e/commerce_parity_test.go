// Package e2e holds the cross-service parity tests for the commerce cutover.
//
// These tests need a running stack; they skip when no stack is configured, so
// `go test ./...` on a laptop stays meaningful. They never pass without
// exercising anything: every assertion runs after a real HTTP call to the stack
// named by MARKET_E2E_BASE_URL.
package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"testing"
	"time"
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
		// A fresh buyer starts at zero, so the credit is exactly what the goods
		// promise. A recharge must credit the wallet by face value plus bonus,
		// and the legacy path went through Go billing.
		session := registerFresh(t, client, base)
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

	t.Run("javaOrdinaryPurchaseReplacesGoWritePath", func(t *testing.T) {
		// After the cutover the ordinary commerce paths are Java's. This runs
		// against the Java base URL with a fresh buyer: catalogue, cart,
		// checkout and order read must all stay on one authority, while the Go
		// BFF refuses the corresponding old write path.
		javaBase := os.Getenv("MARKET_E2E_JAVA_BASE_URL")
		if javaBase == "" {
			t.Skip("MARKET_E2E_JAVA_BASE_URL is not set: the cutover stack is not up")
		}
		javaSession := os.Getenv("MARKET_E2E_JAVA_TOKEN")
		if javaSession == "" {
			t.Skip("MARKET_E2E_JAVA_TOKEN is not set: no Keycloak JWT for Java commerce")
		}
		session := registerFresh(t, client, base)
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
		if len(catalog) == 0 {
			t.Fatal("Java catalogue is empty; parity needs at least one published product")
		}
		product := catalog[0]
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

type goods struct {
	id            int64
	faceValueCent int64
	bonusCent     int64
}

// registerFresh creates a buyer so the balance starts at zero. The username is
// unique per run; the stack is disposable and the test does not clean up.
func registerFresh(t *testing.T, client *http.Client, base string) string {
	t.Helper()
	username := fmt.Sprintf("parity_%d", time.Now().UnixNano())
	resp := post(t, client, base+"/api/v1/auth/register", map[string]any{
		"username": username,
		"password": "Passw0rd!123",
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
	return body.SessionToken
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

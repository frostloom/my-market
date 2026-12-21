//go:build e2e_local_gaps

// Package e2e holds cross-service tests that need a live stack.
//
// This suite drives the locally reachable gaps of the full-chain matrix:
// merchant onboarding and shop members, product draft-review-price and stock-in,
// cart editing and stock boundaries, multi-shop checkout with coupon allocation
// and idempotency, payment begin plus callback refusals, order cancellation,
// fulfilment queue and merchant shipping plus receipt confirmation, after-sale
// history/decision/refund, review moderation/reply/delete, conversation actions
// and message reporting, report governance, coupon budget/expiry/lock release,
// and seckill operator permissions.
//
// Run against the Kind stack with payment and refund selected as mock:
//
//	go test -tags e2e_local_gaps ./tests/e2e -run TestLocalAcceptanceGapsLive -v
//
// Environment:
//
//	MARKET_E2E_EDGE_URL               e.g. http://127.0.0.1:38091
//	MARKET_E2E_TRADE_URL              e.g. http://127.0.0.1:38092
//	MARKET_E2E_KEYCLOAK_ADMIN_PASSWORD required to mint disposable buyer/operator tokens
//	MARKET_E2E_KEYCLOAK_URL           default http://127.0.0.1:8080
//	MARKET_E2E_OIDC_ISSUER            default http://127.0.0.1:8080/realms/my-market
//	MARKET_E2E_CALLBACK_SECRET        optional; enables signed wrong-amount callback check
//	MARKET_E2E_HUMAN_OPERATOR_TOKEN   optional; skips creating a TOTP human operator
package e2e

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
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
)

const gapTrustedPaymentMockNote = "trade-service must run with COMMERCE_PAYMENT_CHANNEL=mock and COMMERCE_REFUND_CHANNEL=mock (Kind overlay selects both)"

func TestLocalAcceptanceGapsLive(t *testing.T) {
	edge := os.Getenv("MARKET_E2E_EDGE_URL")
	trade := os.Getenv("MARKET_E2E_TRADE_URL")
	if edge == "" || trade == "" {
		t.Skip("MARKET_E2E_EDGE_URL and MARKET_E2E_TRADE_URL are required for the live gap suite")
	}
	client := &http.Client{Timeout: 30 * time.Second}
	operator := gapHumanOperatorToken(t)
	buyer1 := javaTokenFor(t)
	buyer2 := javaTokenFor(t)
	run := strconv.FormatInt(time.Now().UnixNano(), 10)

	type state struct {
		shop1, shop2                   int64
		product1, product2             int64
		product1PriceVersion           int64
		product2PriceVersion           int64
		address1, address2             int64
		orderID                        int64
		orderPayable                   int64
		quoteVersion                   int64
		line1, line2                   int64
		merchantOrderIDs               []int64
		useCouponID                    int64
		review1ID, review2ID           int64
		review1Text, review2Text       string
		review1Version, review2Version int64
		messageID                      int64
		reviewReportID                 int64
		conversationID                 int64
	}

	st := &state{}
	buyer2Subject := jwtSubject(t, buyer2)

	t.Run("merchantOnboardingAndMembership", func(t *testing.T) {
		st.shop1 = gapApplyAndApprove(t, client, edge, buyer1, operator, "本地验收一号店-"+run, "13800138001")
		st.shop2 = gapApplyAndApprove(t, client, edge, buyer2, operator, "本地验收二号店-"+run, "13800138002")

		// A rejected application stays visible as REJECTED to its applicant.
		rejectedID := gapApply(t, client, edge, buyer1, "本地验收待拒店-"+run, "13800138003")
		var mine struct {
			ApplicationID int64  `json:"applicationId"`
			Status        string `json:"status"`
			Version       int64  `json:"version"`
		}
		gapExpected(t, client, http.MethodGet, edge+"/api/merchants/applications/mine",
			buyer1, nil, &mine, http.StatusOK)
		if mine.ApplicationID != rejectedID || mine.Status != "PENDING" {
			t.Fatalf("pending application read back as %+v, want #%d PENDING", mine, rejectedID)
		}
		// buyer1 already owns a shop, but a second pending application is rejected
		// at the version the reviewer read.
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/merchants/applications/%d/reject", edge, rejectedID),
			operator, map[string]any{"expectedVersion": mine.Version}, nil, http.StatusOK)
		gapExpected(t, client, http.MethodGet, edge+"/api/merchants/applications/mine",
			buyer1, nil, &mine, http.StatusOK)
		if mine.ApplicationID != rejectedID || mine.Status != "REJECTED" {
			t.Fatalf("rejected application read back as %+v, want #%d REJECTED", mine, rejectedID)
		}

		var shops []struct {
			ShopID int64  `json:"shopId"`
			Role   string `json:"role"`
		}
		gapExpected(t, client, http.MethodGet, edge+"/api/me/shops", buyer1, nil, &shops, http.StatusOK)
		if !gapHasShopRole(shops, st.shop1, "OWNER") {
			t.Fatalf("buyer1 shops %+v do not include OWNER of #%d", shops, st.shop1)
		}

		// Owner grants STAFF to buyer2 in shop1; list and later revoke cover the roster.
		path := fmt.Sprintf("%s/api/shops/%d/members", edge, st.shop1)
		gapExpected(t, client, http.MethodPost, path, buyer1,
			map[string]any{"subjectId": buyer2Subject, "role": "STAFF"}, nil, http.StatusCreated)
		var members []struct {
			SubjectID string `json:"subjectId"`
			Role      string `json:"role"`
		}
		gapExpected(t, client, http.MethodGet, path, buyer1, nil, &members, http.StatusOK)
		if !gapHasMember(members, buyer2Subject, "STAFF") {
			t.Fatalf("shop #%d members %+v do not include buyer2 STAFF", st.shop1, members)
		}
		// A non-member may not read the roster.
		status, _ := gapRequest(t, client, http.MethodGet, path, buyer2, nil)
		// buyer2 is now STAFF, still lacks MANAGE_SHOP.
		if status != http.StatusForbidden {
			t.Fatalf("STAFF reading roster answered %d, want 403", status)
		}
	})

	t.Run("catalogDraftReviewPriceAndInventory", func(t *testing.T) {
		st.product1, st.product1PriceVersion = gapPublishedProduct(t, client, edge, trade,
			operator, buyer1, st.shop1, "本地验收实体商品A-"+run, 1990, 10, "stock-a-"+run)
		st.product2, st.product2PriceVersion = gapPublishedProduct(t, client, edge, trade,
			operator, buyer2, st.shop2, "本地验收实体商品B-"+run, 990, 5, "stock-b-"+run)

		var products []struct {
			ProductID  int64  `json:"productId"`
			Status     string `json:"status"`
			PriceCents int64  `json:"priceCents"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/products?shopId=%d", edge, st.shop1), buyer1, nil, &products,
			http.StatusOK)
		if len(products) != 1 || products[0].ProductID != st.product1 ||
			products[0].Status != "PUBLISHED" || products[0].PriceCents != 1690 {
			t.Fatalf("merchant product list %+v, want product #%d PUBLISHED at 1690", products, st.product1)
		}

		var catalog []struct {
			ProductID      int64 `json:"productId"`
			AvailableStock int64 `json:"availableStock"`
			PriceCents     int64 `json:"priceCents"`
		}
		gapExpected(t, client, http.MethodGet, trade+"/api/catalog/products", buyer1, nil, &catalog,
			http.StatusOK)
		found := false
		for _, item := range catalog {
			if item.ProductID == st.product1 {
				found = true
				if item.AvailableStock != 10 || item.PriceCents != 1690 {
					t.Fatalf("catalog product #%d = %+v, want 10 stock at 1690", st.product1, item)
				}
			}
		}
		if !found {
			t.Fatalf("catalog does not list published product #%d", st.product1)
		}
		var detail struct {
			ProductID  int64             `json:"productId"`
			Images     []string          `json:"images"`
			Attributes map[string]string `json:"attributes"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/catalog/products/%d", trade, st.product1), buyer1, nil, &detail,
			http.StatusOK)
		if detail.ProductID != st.product1 || len(detail.Images) != 2 ||
			detail.Images[0] != "https://cdn.local-acceptance.example/product-a.png" ||
			detail.Attributes["材质"] != "本地验收" || detail.Attributes["容量"] != "500ml" {
			t.Fatalf("catalog detail #%d = %+v, want images and attributes", st.product1, detail)
		}
	})

	t.Run("couponsTemplatesBudgetAndClaim", func(t *testing.T) {
		now := time.Now().UTC()
		// Discount coupon used on the main order.
		useTemplate := gapCouponTemplate(t, client, trade, operator, "本地验收满减券-"+run,
			300, 1, 5, now.Add(-time.Hour), now.Add(time.Hour), true)
		var claimed struct {
			CouponID int64  `json:"couponId"`
			Status   string `json:"status"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/me/coupons/%d/claim", trade, useTemplate),
			buyer1, map[string]any{"operationId": "claim-use-" + run}, &claimed,
			http.StatusCreated)
		if claimed.CouponID == 0 || claimed.Status != "AVAILABLE" {
			t.Fatalf("claimed coupon %+v, want AVAILABLE", claimed)
		}
		st.useCouponID = claimed.CouponID

		// Budget=1: buyer1 takes the only unit, buyer2 sees no claimable offer.
		budgetTemplate := gapCouponTemplate(t, client, trade, operator, "本地验收预算券-"+run,
			200, 1, 1, now.Add(-time.Hour), now.Add(time.Hour), false)
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/me/coupons/%d/claim", trade, budgetTemplate),
			buyer2, map[string]any{"operationId": "claim-budget-b2-" + run}, nil,
			http.StatusCreated)
		var welfare struct {
			Coupons []struct {
				CouponID int64  `json:"couponId"`
				Status   string `json:"status"`
			} `json:"coupons"`
			Offers []struct {
				TemplateID       int64 `json:"templateId"`
				ClaimedBySubject bool  `json:"claimedBySubject"`
				Claimable        bool  `json:"claimable"`
			} `json:"offers"`
		}
		gapExpected(t, client, http.MethodGet, trade+"/api/me/coupons", buyer1, nil, &welfare,
			http.StatusOK)
		foundOffer := false
		for _, offer := range welfare.Offers {
			if offer.TemplateID == budgetTemplate {
				foundOffer = true
				if offer.Claimable || offer.ClaimedBySubject {
					t.Fatalf("sold-out template offer = %+v, want claimedBySubject=false claimable=false", offer)
				}
			}
		}
		if !foundOffer {
			t.Fatalf("sold-out template #%d missing from buyer1 offers", budgetTemplate)
		}
		status, body := gapRequest(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/me/coupons/%d/claim", trade, budgetTemplate),
			buyer1, map[string]any{"operationId": "claim-budget-b1-" + run})
		if status != http.StatusConflict {
			t.Fatalf("claiming sold-out template answered %d (%s), want 409", status, body)
		}

		var instances []struct {
			CouponID int64  `json:"couponId"`
			Status   string `json:"status"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/coupons/instances?templateId=%d", trade, budgetTemplate),
			operator, nil, &instances, http.StatusOK)
		if len(instances) != 1 || instances[0].Status != "AVAILABLE" {
			t.Fatalf("instances for budget template = %+v", instances)
		}
		var ledger []struct {
			Event string `json:"event"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/coupons/instances/%d/ledger", trade, claimed.CouponID),
			operator, nil, &ledger, http.StatusOK)
		if !gapHasLedgerEvent(ledger, "CLAIMED") {
			t.Fatalf("coupon ledger %+v has no CLAIMED event", ledger)
		}
		// Non-operator cannot read the admin coupon surface.
		if status, _ := gapRequest(t, client, http.MethodGet, trade+"/api/coupons/templates",
			buyer1, nil); status != http.StatusForbidden {
			t.Fatalf("buyer reading coupon templates answered %d, want 403", status)
		}
	})

	t.Run("cartCheckoutPaymentAndNegativeCallbacks", func(t *testing.T) {
		gapClearCart(t, client, trade, buyer1)
		st.address1 = gapCreateAddress(t, client, edge, buyer1, "本地验收地址一-"+run)
		gapCreateAddress(t, client, edge, buyer2, "本地验收地址二-"+run) // warm buyer2 address book too

		// Cart add, quantity edit, remove.
		cart := gapAddCart(t, client, trade, buyer1, st.product1, st.shop1, 2, "add-a-1-"+run)
		if len(cart.Lines) != 1 || cart.Lines[0].Quantity != 2 {
			t.Fatalf("cart after add A = %+v", cart.Lines)
		}
		cart = gapPatchCart(t, client, trade, buyer1, st.product1, 3)
		if len(cart.Lines) != 1 || cart.Lines[0].Quantity != 3 {
			t.Fatalf("cart after patch A = %+v", cart.Lines)
		}
		gapDeleteCart(t, client, trade, buyer1, st.product1)
		var empty struct {
			Lines []json.RawMessage `json:"lines"`
		}
		gapExpected(t, client, http.MethodGet, trade+"/api/cart", buyer1, nil, &empty, http.StatusOK)
		if len(empty.Lines) != 0 {
			t.Fatalf("cart after delete has %d lines", len(empty.Lines))
		}

		// Stock boundary: one more than available cannot confirm.
		gapAddCart(t, client, trade, buyer1, st.product1, st.shop1, 11, "add-over-"+run)
		var overCart struct {
			CartVersion int64 `json:"cartVersion"`
		}
		gapExpected(t, client, http.MethodGet, trade+"/api/cart", buyer1, nil, &overCart, http.StatusOK)
		status, body := gapRequest(t, client, http.MethodPost, trade+"/api/checkout/preview", buyer1,
			map[string]any{"cartVersion": overCart.CartVersion, "couponIds": []int64{},
				"addressId": st.address1})
		if status == http.StatusOK {
			var over struct {
				PreviewID    int64  `json:"previewId"`
				Hash         string `json:"hash"`
				PayableCents int64  `json:"payableCents"`
			}
			if err := json.Unmarshal(body, &over); err != nil {
				t.Fatalf("decode over-stock preview: %v", err)
			}
			status, body = gapRequest(t, client, http.MethodPost, trade+"/api/checkout/confirm", buyer1,
				map[string]any{"previewId": over.PreviewID, "previewHash": over.Hash,
					"operationId": "confirm-over-" + run})
		}
		if status != http.StatusConflict {
			t.Fatalf("over-stock checkout answered %d (%s), want 409", status, body)
		}
		// The failed confirm leaves no hold behind: stock remains 10.
		var stockRows []struct {
			SkuID             int64 `json:"skuId"`
			OrdinaryAvailable int64 `json:"ordinaryAvailable"`
			OrderReserved     int64 `json:"orderReserved"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/shops/%d/inventory", trade, st.shop1), buyer1, nil, &stockRows,
			http.StatusOK)
		if len(stockRows) != 1 || stockRows[0].SkuID != st.product1 ||
			stockRows[0].OrdinaryAvailable != 10 || stockRows[0].OrderReserved != 0 {
			t.Fatalf("inventory after rejected over-stock confirm = %+v", stockRows)
		}
		gapPatchCart(t, client, trade, buyer1, st.product1, 2)
		gapAddCart(t, client, trade, buyer1, st.product2, st.shop2, 1, "add-b-"+run)
		var fullCart struct {
			CartVersion   int64 `json:"cartVersion"`
			PayableCents  int64 `json:"payableCents"`
			ShippingCents int64 `json:"shippingCents"`
			Lines         []struct {
				SkuID    int64 `json:"skuId"`
				Quantity int64 `json:"quantity"`
			} `json:"lines"`
		}
		gapExpected(t, client, http.MethodGet, trade+"/api/cart", buyer1, nil, &fullCart, http.StatusOK)
		if len(fullCart.Lines) != 2 || fullCart.ShippingCents != 800 {
			t.Fatalf("multi-shop cart = %+v", fullCart)
		}

		var preview struct {
			PreviewID     int64   `json:"previewId"`
			Hash          string  `json:"hash"`
			PayableCents  int64   `json:"payableCents"`
			DiscountCents int64   `json:"discountCents"`
			CouponIDs     []int64 `json:"couponIds"`
			Lines         []struct {
				LineID         int64 `json:"lineId"`
				ShopID         int64 `json:"shopId"`
				AllocatedCents int64 `json:"allocatedCents"`
			} `json:"lines"`
			MerchantOrders []struct {
				ShopID       int64   `json:"shopId"`
				PayableCents int64   `json:"payableCents"`
				LineIDs      []int64 `json:"lineIds"`
			} `json:"merchantOrders"`
			ShippingAddress struct {
				Detail string `json:"detail"`
			} `json:"shippingAddress"`
		}
		gapExpected(t, client, http.MethodPost, trade+"/api/checkout/preview", buyer1,
			map[string]any{"cartVersion": fullCart.CartVersion, "couponIds": []int64{st.useCouponID},
				"addressId": st.address1}, &preview, http.StatusOK)
		if preview.DiscountCents != 300 || preview.PayableCents != fullCart.PayableCents-300 {
			t.Fatalf("preview discount=%d payable=%d cartPayable=%d", preview.DiscountCents,
				preview.PayableCents, fullCart.PayableCents)
		}
		if len(preview.MerchantOrders) != 2 || len(preview.Lines) != 2 {
			t.Fatalf("preview did not split two merchant orders: %+v", preview)
		}
		// The discount and shipping spread must reconcile at both levels:
		// line allocations sum to the discounted payable, and each merchant
		// order carries exactly its shop's lines and allocation.
		type lineAllocation struct {
			shopID int64
			cents  int64
		}
		allocations := map[int64]lineAllocation{}
		var allocatedTotal int64
		for _, line := range preview.Lines {
			if line.LineID == 0 || line.AllocatedCents <= 0 {
				t.Fatalf("preview line allocation = %+v, want positive allocation", line)
			}
			allocations[line.LineID] = lineAllocation{shopID: line.ShopID, cents: line.AllocatedCents}
			allocatedTotal += line.AllocatedCents
		}
		if allocatedTotal != preview.PayableCents {
			t.Fatalf("line allocations sum %d, want payable %d", allocatedTotal, preview.PayableCents)
		}
		var merchantTotal int64
		for _, merchant := range preview.MerchantOrders {
			if len(merchant.LineIDs) == 0 || merchant.PayableCents <= 0 {
				t.Fatalf("merchant order %+v has no positive allocation", merchant)
			}
			var shopTotal int64
			for _, lineID := range merchant.LineIDs {
				line, ok := allocations[lineID]
				if !ok || line.shopID != merchant.ShopID {
					t.Fatalf("merchant order %+v references line %d from another shop", merchant, lineID)
				}
				shopTotal += line.cents
			}
			if shopTotal != merchant.PayableCents {
				t.Fatalf("merchant order %+v line allocation sum %d, want %d",
					merchant, shopTotal, merchant.PayableCents)
			}
			merchantTotal += merchant.PayableCents
		}
		if merchantTotal != preview.PayableCents {
			t.Fatalf("merchant payables sum %d, want payable %d", merchantTotal, preview.PayableCents)
		}
		if !strings.Contains(preview.ShippingAddress.Detail, "本地验收地址一-"+run) {
			t.Fatalf("preview address snapshot = %+v", preview.ShippingAddress)
		}

		var order struct {
			OrderID          int64   `json:"orderId"`
			PayableCents     int64   `json:"payableCents"`
			QuoteVersion     int64   `json:"quoteVersion"`
			Status           string  `json:"status"`
			MerchantOrderIDs []int64 `json:"merchantOrderIds"`
			Lines            []struct {
				LineID   int64 `json:"lineId"`
				ShopID   int64 `json:"shopId"`
				Quantity int64 `json:"quantity"`
			} `json:"lines"`
			ShippingAddress struct {
				Detail string `json:"detail"`
			} `json:"shippingAddress"`
		}
		gapExpected(t, client, http.MethodPost, trade+"/api/checkout/confirm", buyer1,
			map[string]any{"previewId": preview.PreviewID, "previewHash": preview.Hash,
				"operationId": "confirm-main-" + run}, &order, http.StatusCreated)
		if order.OrderID == 0 || order.Status != "PENDING_PAYMENT" ||
			order.PayableCents != preview.PayableCents || len(order.MerchantOrderIDs) != 2 {
			t.Fatalf("confirmed order %+v", order)
		}
		if !strings.Contains(order.ShippingAddress.Detail, "本地验收地址一-"+run) {
			t.Fatalf("order address snapshot = %+v", order.ShippingAddress)
		}
		// Confirm replay returns the same order.
		var replay struct {
			OrderID int64 `json:"orderId"`
		}
		gapExpected(t, client, http.MethodPost, trade+"/api/checkout/confirm", buyer1,
			map[string]any{"previewId": preview.PreviewID, "previewHash": preview.Hash,
				"operationId": "confirm-main-" + run}, &replay, http.StatusCreated)
		if replay.OrderID != order.OrderID {
			t.Fatalf("confirm replay made order %d, want %d", replay.OrderID, order.OrderID)
		}
		// Confirm returns the checkout header; the buyer's order read carries lines.
		var confirmed struct {
			Status       string `json:"status"`
			PayableCents int64  `json:"payableCents"`
			Lines        []struct {
				LineID   int64 `json:"lineId"`
				ShopID   int64 `json:"shopId"`
				Quantity int64 `json:"quantity"`
			} `json:"lines"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/orders/%d", trade, order.OrderID), buyer1, nil, &confirmed,
			http.StatusOK)
		if confirmed.Status != "PENDING_PAYMENT" || confirmed.PayableCents != order.PayableCents ||
			len(confirmed.Lines) != 2 {
			t.Fatalf("buyer order read after confirm = %+v", confirmed)
		}
		for _, line := range confirmed.Lines {
			if line.ShopID == st.shop1 {
				st.line1 = line.LineID
			} else if line.ShopID == st.shop2 {
				st.line2 = line.LineID
			}
		}
		if st.line1 == 0 || st.line2 == 0 {
			t.Fatalf("order lines did not map to both shops: %+v", confirmed.Lines)
		}
		st.orderID = order.OrderID
		st.orderPayable = order.PayableCents
		st.quoteVersion = order.QuoteVersion
		st.merchantOrderIDs = order.MerchantOrderIDs

		// Payment begin, negative callback checks, then mock completion.
		var pay struct {
			TradeID     int64  `json:"tradeId"`
			AmountCents int64  `json:"amountCents"`
			Provider    string `json:"provider"`
			PayURL      string `json:"payUrl"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/payments/checkouts/%d/begin", trade, order.OrderID), buyer1,
			map[string]any{"amountCents": order.PayableCents, "quoteVersion": order.QuoteVersion,
				"operationId": "pay-main-" + run}, &pay, http.StatusOK)
		if pay.TradeID == 0 || pay.Provider != "mock" || !strings.HasPrefix(pay.PayURL, "mock://") {
			t.Fatalf("begin payment = %+v; %s", pay, gapTrustedPaymentMockNote)
		}
		callbackBody, _ := json.Marshal(map[string]any{
			"provider": "mock", "tradeId": pay.TradeID, "amountCents": order.PayableCents,
			"status": "SUCCESS",
		})
		status, body = gapRawRequest(t, client, http.MethodPost, trade+"/api/payments/callback", "",
			callbackBody, "")
		if status != http.StatusUnauthorized {
			t.Fatalf("unsigned callback answered %d (%s), want 401", status, body)
		}
		status, body = gapRawRequest(t, client, http.MethodPost, trade+"/api/payments/callback", "",
			callbackBody, "deadbeef")
		if status != http.StatusUnauthorized {
			t.Fatalf("bad-signature callback answered %d (%s), want 401", status, body)
		}
		if secret := os.Getenv("MARKET_E2E_CALLBACK_SECRET"); secret != "" {
			wrongBody, _ := json.Marshal(map[string]any{
				"provider": "mock", "tradeId": pay.TradeID, "amountCents": order.PayableCents + 1,
				"status": "SUCCESS",
			})
			signature := gapSign(wrongBody, secret)
			status, body = gapRawRequest(t, client, http.MethodPost, trade+"/api/payments/callback", "",
				wrongBody, signature)
			if status != http.StatusConflict {
				t.Fatalf("wrong-amount callback answered %d (%s), want 409", status, body)
			}
		}
		var stillPending struct {
			Status string `json:"status"`
		}
		gapExpected(t, client, http.MethodGet, fmt.Sprintf("%s/api/orders/%d", trade, order.OrderID),
			buyer1, nil, &stillPending, http.StatusOK)
		if stillPending.Status != "PENDING_PAYMENT" {
			t.Fatalf("order became %s after rejected callbacks", stillPending.Status)
		}
		var completed struct {
			TradeID int64  `json:"tradeId"`
			Status  string `json:"status"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/payments/mock/%d/complete", trade, pay.TradeID), buyer1, nil,
			&completed, http.StatusOK)
		if completed.Status != "SUCCEEDED" {
			t.Fatalf("mock complete = %+v", completed)
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/payments/mock/%d/complete", trade, pay.TradeID), buyer1, nil,
			nil, http.StatusOK)

		var paid struct {
			Status string `json:"status"`
		}
		gapExpected(t, client, http.MethodGet, fmt.Sprintf("%s/api/orders/%d", trade, order.OrderID),
			buyer1, nil, &paid, http.StatusOK)
		if paid.Status != "PAID" {
			t.Fatalf("order status after mock payment = %s, want PAID", paid.Status)
		}
		var orders []struct {
			OrderID int64  `json:"orderId"`
			Status  string `json:"status"`
		}
		gapExpected(t, client, http.MethodGet, trade+"/api/orders", buyer1, nil, &orders, http.StatusOK)
		if !gapHasOrder(orders, st.orderID, "PAID") {
			t.Fatalf("buyer order list missing #%d PAID", st.orderID)
		}
		// Coupon was redeemed with payment.
		var redeemed struct {
			Coupons []struct {
				CouponID int64  `json:"couponId"`
				Status   string `json:"status"`
			} `json:"coupons"`
		}
		gapExpected(t, client, http.MethodGet, trade+"/api/me/coupons", buyer1, nil, &redeemed,
			http.StatusOK)
		if !gapHasCouponStatus(redeemed.Coupons, st.useCouponID, "REDEEMED") {
			t.Fatalf("coupon #%d not REDEEMED after payment: %+v", st.useCouponID, redeemed.Coupons)
		}
	})

	t.Run("orderCancelReleasesCouponAndStock", func(t *testing.T) {
		now := time.Now().UTC()
		releaseTemplate := gapCouponTemplate(t, client, trade, operator, "本地验收释放券-"+run,
			100, 1, 2, now.Add(-time.Hour), now.Add(time.Hour), false)
		var claim struct {
			CouponID int64 `json:"couponId"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/me/coupons/%d/claim", trade, releaseTemplate), buyer2,
			map[string]any{"operationId": "claim-release-" + run}, &claim, http.StatusCreated)

		gapClearCart(t, client, trade, buyer2)
		gapCreateAddress(t, client, edge, buyer2, "本地验收取消地址-"+run)
		gapAddCart(t, client, trade, buyer2, st.product2, st.shop2, 1, "add-cancel-"+run)
		var cartV struct {
			CartVersion int64 `json:"cartVersion"`
		}
		gapExpected(t, client, http.MethodGet, trade+"/api/cart", buyer2, nil, &cartV, http.StatusOK)
		// buyer2 has no stored address id in state; preview without address still works.
		var preview struct {
			PreviewID     int64  `json:"previewId"`
			Hash          string `json:"hash"`
			DiscountCents int64  `json:"discountCents"`
		}
		gapExpected(t, client, http.MethodPost, trade+"/api/checkout/preview", buyer2,
			map[string]any{"cartVersion": cartV.CartVersion, "couponIds": []int64{claim.CouponID}},
			&preview, http.StatusOK)
		if preview.DiscountCents != 100 {
			t.Fatalf("release preview discount = %d, want 100", preview.DiscountCents)
		}
		var order struct {
			OrderID int64  `json:"orderId"`
			Status  string `json:"status"`
		}
		gapExpected(t, client, http.MethodPost, trade+"/api/checkout/confirm", buyer2,
			map[string]any{"previewId": preview.PreviewID, "previewHash": preview.Hash,
				"operationId": "confirm-cancel-" + run}, &order, http.StatusCreated)
		if order.Status != "PENDING_PAYMENT" {
			t.Fatalf("cancelled-order setup status = %s", order.Status)
		}
		var cancelled struct {
			OrderID int64  `json:"orderId"`
			Status  string `json:"status"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/orders/%d/cancel", trade, order.OrderID), buyer2, nil,
			&cancelled, http.StatusOK)
		if cancelled.Status != "CLOSED" {
			t.Fatalf("cancel returned %+v, want CLOSED", cancelled)
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/orders/%d/cancel", trade, order.OrderID), buyer2, nil,
			&cancelled, http.StatusOK)
		if cancelled.Status != "CLOSED" {
			t.Fatalf("cancel replay returned %+v, want CLOSED", cancelled)
		}
		var welfare struct {
			Coupons []struct {
				CouponID int64  `json:"couponId"`
				Status   string `json:"status"`
			} `json:"coupons"`
		}
		gapExpected(t, client, http.MethodGet, trade+"/api/me/coupons", buyer2, nil, &welfare,
			http.StatusOK)
		if !gapHasCouponStatus(welfare.Coupons, claim.CouponID, "AVAILABLE") {
			t.Fatalf("coupon #%d after cancelled order = %+v, want AVAILABLE",
				claim.CouponID, welfare.Coupons)
		}
		var ledger []struct {
			Event string `json:"event"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/coupons/instances/%d/ledger", trade, claim.CouponID),
			operator, nil, &ledger, http.StatusOK)
		if !gapHasLedgerEvent(ledger, "LOCKED") || !gapHasLedgerEvent(ledger, "RELEASED") {
			t.Fatalf("released coupon ledger = %+v, want LOCKED and RELEASED", ledger)
		}
		// Another buyer cannot read or cancel it.
		if status, _ := gapRequest(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/orders/%d", trade, order.OrderID), buyer1, nil); status != http.StatusForbidden {
			t.Fatalf("stranger reading order answered %d, want 403", status)
		}
		if status, _ := gapRequest(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/orders/%d/cancel", trade, order.OrderID), buyer1, nil); status != http.StatusForbidden {
			t.Fatalf("stranger cancelling order answered %d, want 403", status)
		}
	})

	t.Run("fulfillmentShippingDeliveryAndShopOrders", func(t *testing.T) {
		// Operator queue exposes the paid order's physical units after scheduling.
		var units []struct {
			TaskID    int64  `json:"taskId"`
			OrderID   int64  `json:"orderId"`
			LineID    int64  `json:"lineId"`
			Kind      string `json:"kind"`
			State     string `json:"state"`
			Version   int64  `json:"version"`
			Retryable bool   `json:"retryable"`
		}
		deadline := time.Now().Add(20 * time.Second)
		for {
			gapExpected(t, client, http.MethodGet, trade+"/api/fulfillment/queue?limit=500",
				operator, nil, &units, http.StatusOK)
			found := map[int64]bool{}
			for _, unit := range units {
				if unit.OrderID == st.orderID && unit.Kind == "PHYSICAL" &&
					unit.State != "EXECUTING" {
					found[unit.LineID] = true
				}
			}
			if found[st.line1] && found[st.line2] {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("fulfillment queue never showed both units for order #%d: %+v",
					st.orderID, units)
			}
			time.Sleep(300 * time.Millisecond)
		}
		// Unauthorized caller cannot read or retry the platform queue.
		if status, _ := gapRequest(t, client, http.MethodGet, trade+"/api/fulfillment/queue",
			buyer1, nil); status != http.StatusForbidden {
			t.Fatalf("buyer reading fulfillment queue answered %d, want 403", status)
		}
		// Unit detail is readable.
		var detail struct {
			TaskID int64 `json:"taskId"`
			LineID int64 `json:"lineId"`
		}
		var task1ID int64
		for _, unit := range units {
			if unit.OrderID == st.orderID && unit.LineID == st.line1 {
				task1ID = unit.TaskID
				break
			}
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/fulfillment/%d", trade, task1ID), operator, nil, &detail,
			http.StatusOK)
		if detail.LineID != st.line1 {
			t.Fatalf("fulfillment detail = %+v, want line %d", detail, st.line1)
		}

		// Each shop reads its own merchant order and ships its own line at the
		// version the merchant screen read.
		shipStages := []struct {
			shopID int64
			lineID int64
			token  string
			shop   string
		}{
			{st.shop1, st.line1, buyer1, "shop1"},
			{st.shop2, st.line2, buyer2, "shop2"},
		}
		for _, stage := range shipStages {
			var shopOrder struct {
				OrderID int64  `json:"orderId"`
				ShopID  int64  `json:"shopId"`
				Status  string `json:"status"`
				Lines   []struct {
					LineID          int64  `json:"lineId"`
					FulfilmentState string `json:"fulfilmentState"`
					Version         int64  `json:"version"`
				} `json:"lines"`
			}
			path := fmt.Sprintf("%s/api/shops/%d/orders/%d", trade, stage.shopID, st.orderID)
			gapExpected(t, client, http.MethodGet, path, stage.token, nil, &shopOrder, http.StatusOK)
			var lineVersion int64
			foundLine := false
			for _, line := range shopOrder.Lines {
				if line.LineID == stage.lineID {
					lineVersion = line.Version
					foundLine = true
				}
			}
			if !foundLine {
				t.Fatalf("%s order read lacks line %d: %+v", stage.shop, stage.lineID, shopOrder)
			}
			var shipped struct {
				TaskID      int64  `json:"taskId"`
				LineID      int64  `json:"lineId"`
				TrackingRef string `json:"trackingRef"`
				State       string `json:"state"`
			}
			gapExpected(t, client, http.MethodPost, path+"/lines/"+strconv.FormatInt(stage.lineID, 10)+"/ship",
				stage.token, map[string]any{"trackingRef": "LIVE-" + stage.shop + "-" + run,
					"expectedVersion": lineVersion}, &shipped, http.StatusOK)
			if shipped.State != "SHIPPED" || shipped.LineID != stage.lineID ||
				shipped.TrackingRef == "" {
				t.Fatalf("%s ship response = %+v", stage.shop, shipped)
			}
			// The other merchant cannot ship this shop's line.
			otherToken := buyer2
			otherShop := st.shop2
			if stage.shopID == st.shop2 {
				otherToken = buyer1
				otherShop = st.shop1
			}
			if status, _ := gapRequest(t, client, http.MethodPost,
				fmt.Sprintf("%s/api/shops/%d/orders/%d/lines/%d/ship", trade, otherShop,
					st.orderID, stage.lineID), otherToken,
				map[string]any{"trackingRef": "X", "expectedVersion": 0}); status != http.StatusForbidden &&
				status != http.StatusNotFound {
				t.Fatalf("foreign merchant ship answered %d, want 403/404", status)
			}
			var delivered struct {
				DeliveryID int64  `json:"deliveryId"`
				OrderID    int64  `json:"orderId"`
				LineID     int64  `json:"lineId"`
				Status     string `json:"status"`
			}
			gapExpected(t, client, http.MethodPost,
				fmt.Sprintf("%s/api/orders/%d/lines/%d/delivery", trade, st.orderID, stage.lineID),
				buyer1, map[string]any{"operationId": "deliver-" + stage.shop + "-" + run},
				&delivered, http.StatusOK)
			if delivered.Status != "DELIVERED" || delivered.DeliveryID == 0 ||
				delivered.LineID != stage.lineID {
				t.Fatalf("%s delivery response = %+v", stage.shop, delivered)
			}
			// Replay returns the recorded delivery.
			gapExpected(t, client, http.MethodPost,
				fmt.Sprintf("%s/api/orders/%d/lines/%d/delivery", trade, st.orderID, stage.lineID),
				buyer1, map[string]any{"operationId": "deliver-" + stage.shop + "-" + run},
				&delivered, http.StatusOK)
		}
	})

	t.Run("reviewsModerationReplyDeleteAndReports", func(t *testing.T) {
		st.review1Text = "本地验收评价一-" + run
		var review1 struct {
			ReviewID      int64  `json:"reviewId"`
			OrderID       int64  `json:"orderId"`
			LineID        int64  `json:"lineId"`
			ShopID        int64  `json:"shopId"`
			Status        string `json:"status"`
			Verified      bool   `json:"verifiedPurchase"`
			MerchantReply string `json:"merchantReply"`
			Version       int64  `json:"version"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/orders/%d/lines/%d/reviews", trade, st.orderID, st.line1),
			buyer1, map[string]any{"rating": 5, "text": st.review1Text,
				"operationId": "review-1-" + run}, &review1, http.StatusCreated)
		if review1.Status != "PENDING_MODERATION" || !review1.Verified || review1.ReviewID == 0 {
			t.Fatalf("review1 submit = %+v", review1)
		}
		st.review1ID = review1.ReviewID

		var modQueue []struct {
			ReviewID int64 `json:"reviewId"`
		}
		gapExpected(t, client, http.MethodGet, trade+"/api/reviews/queue", operator, nil,
			&modQueue, http.StatusOK)
		if !gapHasReview(modQueue, st.review1ID) {
			t.Fatalf("moderation queue missing review #%d", st.review1ID)
		}
		if status, _ := gapRequest(t, client, http.MethodGet, trade+"/api/reviews/queue",
			buyer1, nil); status != http.StatusForbidden {
			t.Fatalf("buyer reading moderation queue answered %d, want 403", status)
		}
		var published struct {
			Status  string `json:"status"`
			Version int64  `json:"version"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/reviews/%d/moderation", trade, st.review1ID), operator,
			map[string]any{"action": "PUBLISH", "expectedVersion": review1.Version},
			&published, http.StatusOK)
		if published.Status != "PUBLISHED" {
			t.Fatalf("review1 publish = %+v", published)
		}
		var public []struct {
			ReviewID int64  `json:"reviewId"`
			Text     string `json:"text"`
			Version  int64  `json:"version"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/shops/%d/reviews", trade, st.shop1), buyer1, nil, &public,
			http.StatusOK)
		if !gapHasReviewText(public, st.review1Text) {
			t.Fatalf("public shop reviews %+v missing review1", public)
		}
		var shopQueue []struct {
			ReviewID      int64  `json:"reviewId"`
			MerchantReply string `json:"merchantReply"`
			Version       int64  `json:"version"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/shops/%d/reviews/queue", trade, st.shop1), buyer1, nil,
			&shopQueue, http.StatusOK)
		if len(shopQueue) == 0 {
			t.Fatal("merchant review queue is empty")
		}
		var replied struct {
			Status        string `json:"status"`
			MerchantReply string `json:"merchantReply"`
			Version       int64  `json:"version"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/reviews/%d/reply", trade, st.review1ID), buyer1,
			map[string]any{"reply": "感谢验收-" + run, "expectedVersion": published.Version},
			&replied, http.StatusOK)
		if replied.MerchantReply != "感谢验收-"+run {
			t.Fatalf("review1 reply = %+v", replied)
		}
		st.review1Version = replied.Version

		// Review 2: rejected by moderation, absent from the public list.
		st.review2Text = "本地验收评价二-" + run
		var review2 struct {
			ReviewID int64  `json:"reviewId"`
			Status   string `json:"status"`
			Version  int64  `json:"version"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/orders/%d/lines/%d/reviews", trade, st.orderID, st.line2),
			buyer1, map[string]any{"rating": 2, "text": st.review2Text,
				"operationId": "review-2-" + run}, &review2, http.StatusCreated)
		st.review2ID = review2.ReviewID
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/reviews/%d/moderation", trade, st.review2ID), operator,
			map[string]any{"action": "REJECT", "reason": "验收驳回", "expectedVersion": review2.Version},
			&published, http.StatusOK)
		if published.Status != "REJECTED" {
			t.Fatalf("review2 reject = %+v", published)
		}
		var public2 []struct {
			Text string `json:"text"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/shops/%d/reviews", trade, st.shop2), buyer1, nil, &public2,
			http.StatusOK)
		for _, item := range public2 {
			if item.Text == st.review2Text {
				t.Fatal("rejected review appears in public shop reviews")
			}
		}
		var mineReviews []struct {
			ReviewID int64  `json:"reviewId"`
			Status   string `json:"status"`
		}
		gapExpected(t, client, http.MethodGet, trade+"/api/me/reviews", buyer1, nil,
			&mineReviews, http.StatusOK)
		if !gapHasReviewStatus(mineReviews, st.review1ID, "PUBLISHED") ||
			!gapHasReviewStatus(mineReviews, st.review2ID, "REJECTED") {
			t.Fatalf("buyer reviews = %+v", mineReviews)
		}

		// Report on review1: submit, queue, evidence, claim, reject, appeal, close.
		var report struct {
			ReportID    int64  `json:"reportId"`
			Status      string `json:"status"`
			EvidenceRef string `json:"evidenceRef"`
		}
		gapExpected(t, client, http.MethodPost, edge+"/api/reports", buyer1,
			map[string]any{"targetType": "REVIEW", "targetId": st.review1ID, "shopId": st.shop1,
				"reason": "验收举报", "contentVersion": st.review1Version,
				"operationId": "report-review-" + run}, &report, http.StatusCreated)
		if report.ReportID == 0 || report.Status != "submitted" || report.EvidenceRef == "" {
			t.Fatalf("review report submit = %+v", report)
		}
		st.reviewReportID = report.ReportID
		var reportQueue []struct {
			ReportID int64  `json:"reportId"`
			Status   string `json:"status"`
		}
		gapExpected(t, client, http.MethodGet, edge+"/api/reports/queue", operator, nil,
			&reportQueue, http.StatusOK)
		if !gapHasReport(reportQueue, st.reviewReportID) {
			t.Fatalf("operator report queue missing #%d", st.reviewReportID)
		}
		var evidence struct {
			Content string `json:"content"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/reports/%d/evidence", edge, st.reviewReportID), operator, nil,
			&evidence, http.StatusOK)
		if evidence.Content != st.review1Text {
			t.Fatalf("report evidence content = %q, want %q", evidence.Content, st.review1Text)
		}
		if status, _ := gapRequest(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/reports/%d/evidence", edge, st.reviewReportID), buyer1, nil); status != http.StatusForbidden {
			t.Fatalf("reporter reading evidence answered %d, want 403", status)
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/reports/%d/claim", edge, st.reviewReportID), operator, nil,
			&report, http.StatusOK)
		if report.Status != "in_review" {
			t.Fatalf("report claim = %+v", report)
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/reports/%d/reject", edge, st.reviewReportID), operator,
			map[string]any{"detail": "验收驳回"}, &report, http.StatusOK)
		if report.Status != "rejected" {
			t.Fatalf("report reject = %+v", report)
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/reports/%d/appeal", edge, st.reviewReportID), buyer1,
			map[string]any{"detail": "验收申诉"}, &report, http.StatusOK)
		if report.Status != "appealed" {
			t.Fatalf("report appeal = %+v", report)
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/reports/%d/close", edge, st.reviewReportID), operator, nil,
			&report, http.StatusOK)
		if report.Status != "closed" {
			t.Fatalf("report close = %+v", report)
		}
		var timeline []struct {
			Action string `json:"action"`
			Actor  string `json:"actor"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/reports/%d/timeline", edge, st.reviewReportID), buyer1, nil,
			&timeline, http.StatusOK)
		if !gapHasTimelineAction(timeline, "report.submit") ||
			!gapHasTimelineAction(timeline, "report.claim") ||
			!gapHasTimelineAction(timeline, "report.appeal") ||
			!gapHasTimelineAction(timeline, "report.close") {
			t.Fatalf("report timeline = %+v", timeline)
		}
		var myReports []struct {
			ReportID int64  `json:"reportId"`
			Status   string `json:"status"`
		}
		gapExpected(t, client, http.MethodGet, edge+"/api/reports/me", buyer1, nil, &myReports,
			http.StatusOK)
		if !gapHasReportStatus(myReports, st.reviewReportID, "closed") {
			t.Fatalf("reporter's own reports = %+v", myReports)
		}

		// Author withdraws review1 after the report; public list drops it.
		gapExpected(t, client, http.MethodDelete,
			fmt.Sprintf("%s/api/reviews/%d", trade, st.review1ID), buyer1,
			map[string]any{"expectedVersion": st.review1Version}, nil, http.StatusNoContent)
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/shops/%d/reviews", trade, st.shop1), buyer1, nil, &public,
			http.StatusOK)
		if gapHasReviewText(public, st.review1Text) {
			t.Fatal("withdrawn review still appears in public shop reviews")
		}
	})

	t.Run("conversationLifecycleAndMessageReport", func(t *testing.T) {
		// Conversation on the shop1 merchant order: try each merchant order id with shop1.
		gapClearCart(t, client, trade, buyer1) // no-op setup guard; conversation does not need cart
		var conversation struct {
			ConversationID int64    `json:"conversationId"`
			ContextKind    string   `json:"contextKind"`
			ContextRef     int64    `json:"contextRef"`
			ShopID         int64    `json:"shopId"`
			Status         string   `json:"status"`
			Participants   []string `json:"participants"`
			BlockedBy      string   `json:"blockedBy"`
			Version        int64    `json:"version"`
		}
		for _, merchantOrderID := range st.merchantOrderIDs {
			status, body := gapRequest(t, client, http.MethodPost, edge+"/api/conversations", buyer1,
				map[string]any{"contextKind": "ORDER", "contextRef": merchantOrderID,
					"shopId": st.shop1, "operationId": fmt.Sprintf("conv-%d-%s", merchantOrderID, run)})
			if status == http.StatusCreated {
				if err := json.Unmarshal(body, &conversation); err != nil {
					t.Fatalf("decode conversation: %v", err)
				}
				break
			}
			if status != http.StatusBadRequest {
				t.Fatalf("conversation create for merchantOrder %d answered %d (%s)", merchantOrderID, status, body)
			}
		}
		if conversation.ConversationID == 0 {
			t.Fatalf("no merchantOrder id matched shop #%d", st.shop1)
		}
		st.conversationID = conversation.ConversationID
		if conversation.Status != "DRAFT" {
			t.Fatalf("new conversation = %+v, want DRAFT", conversation)
		}
		// Open it: buyer1 is initiator and buyer2 is STAFF of shop1, so both participate.
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/conversations/%d/open", edge, st.conversationID), buyer1,
			map[string]any{"expectedVersion": conversation.Version}, &conversation, http.StatusOK)
		if conversation.Status != "ACTIVE" || !gapHasString(conversation.Participants, buyer2Subject) {
			t.Fatalf("opened conversation = %+v, want ACTIVE with buyer2 participant", conversation)
		}
		var msg struct {
			MessageID int64  `json:"messageId"`
			Sequence  int64  `json:"sequence"`
			Body      string `json:"body"`
			Sender    string `json:"sender"`
		}
		firstBody := "本地验收消息-" + run
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/conversations/%d/messages", edge, st.conversationID), buyer1,
			map[string]any{"clientMessageId": "msg-1-" + run, "body": firstBody,
				"attachmentRefs": []string{}}, &msg, http.StatusCreated)
		if msg.MessageID == 0 || msg.Sequence != 1 || msg.Body != firstBody {
			t.Fatalf("first message = %+v", msg)
		}
		st.messageID = msg.MessageID
		// Replay returns the same message.
		var replayMsg struct {
			MessageID int64 `json:"messageId"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/conversations/%d/messages", edge, st.conversationID), buyer1,
			map[string]any{"clientMessageId": "msg-1-" + run, "body": firstBody}, &replayMsg,
			http.StatusCreated)
		if replayMsg.MessageID != msg.MessageID {
			t.Fatalf("message replay created #%d, want #%d", replayMsg.MessageID, msg.MessageID)
		}
		// Shop staff buyer2 replies.
		var replyMsg struct {
			MessageID int64  `json:"messageId"`
			Sequence  int64  `json:"sequence"`
			Sender    string `json:"sender"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/conversations/%d/messages", edge, st.conversationID), buyer2,
			map[string]any{"clientMessageId": "msg-2-" + run, "body": "商家回复-" + run},
			&replyMsg, http.StatusCreated)
		if replyMsg.Sequence != 2 {
			t.Fatalf("reply sequence = %d, want 2", replyMsg.Sequence)
		}
		var after []struct {
			MessageID int64 `json:"messageId"`
			Sequence  int64 `json:"sequence"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/conversations/%d/messages?after=1&limit=50", edge, st.conversationID),
			buyer1, nil, &after, http.StatusOK)
		if len(after) != 1 || after[0].MessageID != replyMsg.MessageID {
			t.Fatalf("history after sequence 1 = %+v", after)
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/conversations/%d/read", edge, st.conversationID), buyer1,
			map[string]any{"sequence": 2}, nil, http.StatusNoContent)
		// Block by buyer2, refused send, unblock only by blocker, then close.
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/conversations/%d/block", edge, st.conversationID), buyer2,
			map[string]any{"reason": "验收屏蔽"}, &conversation, http.StatusOK)
		if conversation.Status != "BLOCKED" || conversation.BlockedBy != buyer2Subject {
			t.Fatalf("blocked conversation = %+v", conversation)
		}
		if status, body := gapRequest(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/conversations/%d/messages", edge, st.conversationID), buyer1,
			map[string]any{"clientMessageId": "msg-blocked-" + run, "body": "should fail"}); status != http.StatusConflict {
			t.Fatalf("send on blocked conversation answered %d (%s), want 409", status, body)
		}
		if status, _ := gapRequest(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/conversations/%d/unblock", edge, st.conversationID), buyer1, nil); status != http.StatusForbidden {
			t.Fatalf("non-blocker unblock answered %d, want 403", status)
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/conversations/%d/unblock", edge, st.conversationID), buyer2, nil,
			&conversation, http.StatusOK)
		if conversation.Status != "ACTIVE" {
			t.Fatalf("unblocked conversation = %+v", conversation)
		}
		// A non-participant can read neither the header nor history.
		stranger := javaTokenFor(t)
		if status, _ := gapRequest(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/conversations/%d", edge, st.conversationID), stranger, nil); status != http.StatusForbidden {
			t.Fatalf("stranger reading conversation answered %d, want 403", status)
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/conversations/%d/close", edge, st.conversationID), buyer1, nil,
			&conversation, http.StatusOK)
		if conversation.Status != "CLOSED" {
			t.Fatalf("closed conversation = %+v", conversation)
		}
		if status, _ := gapRequest(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/conversations/%d/messages", edge, st.conversationID), buyer1,
			map[string]any{"clientMessageId": "msg-closed-" + run, "body": "closed"}); status != http.StatusConflict {
			t.Fatalf("send on closed conversation answered %d, want 409", status)
		}
		var mine []struct {
			ConversationID int64 `json:"conversationId"`
		}
		gapExpected(t, client, http.MethodGet, edge+"/api/conversations", buyer1, nil, &mine,
			http.StatusOK)
		if !gapHasConversation(mine, st.conversationID) {
			t.Fatalf("buyer conversation list missing #%d", st.conversationID)
		}

		// Report on the message: action + close path and message evidence.
		var report struct {
			ReportID int64  `json:"reportId"`
			Status   string `json:"status"`
		}
		gapExpected(t, client, http.MethodPost, edge+"/api/reports", buyer1,
			map[string]any{"targetType": "MESSAGE", "targetId": st.messageID,
				"shopId": st.shop1, "reason": "验收消息举报", "contentVersion": 1,
				"operationId": "report-message-" + run}, &report, http.StatusCreated)
		if report.Status != "submitted" {
			t.Fatalf("message report = %+v", report)
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/reports/%d/claim", edge, report.ReportID), operator, nil,
			&report, http.StatusOK)
		var evidence struct {
			Content string `json:"content"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/reports/%d/evidence", edge, report.ReportID), operator, nil,
			&evidence, http.StatusOK)
		if evidence.Content != firstBody {
			t.Fatalf("message evidence = %q, want %q", evidence.Content, firstBody)
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/reports/%d/action", edge, report.ReportID), operator,
			map[string]any{"detail": "验收处置"}, &report, http.StatusOK)
		if report.Status != "actioned" {
			t.Fatalf("message report action = %+v", report)
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/reports/%d/close", edge, report.ReportID), operator, nil,
			&report, http.StatusOK)
		if report.Status != "closed" {
			t.Fatalf("message report close = %+v", report)
		}
	})

	t.Run("afterSaleDecisionRefundAndHistory", func(t *testing.T) {
		// Line1: request then merchant rejection; both histories reflect REJECTED.
		var rejectedReq struct {
			RequestID int64  `json:"requestId"`
			LineID    int64  `json:"lineId"`
			Status    string `json:"status"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/orders/lines/%d/after-sales", trade, st.line1), buyer1,
			map[string]any{"quantity": 1, "reason": "验收驳回售后",
				"operationId": "after-reject-" + run}, &rejectedReq, http.StatusCreated)
		if rejectedReq.Status != "REQUESTED" || rejectedReq.LineID != st.line1 {
			t.Fatalf("after-sale request = %+v", rejectedReq)
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/orders/lines/%d/after-sales", trade, st.line1), buyer1,
			map[string]any{"quantity": 1, "reason": "验收驳回售后",
				"operationId": "after-reject-" + run}, &rejectedReq, http.StatusCreated)
		var history struct {
			RequestID   int64  `json:"requestId"`
			Status      string `json:"status"`
			Version     int64  `json:"version"`
			Generation  int64  `json:"generation"`
			RefundCents int64  `json:"refundCents"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/me/after-sales/%d", trade, rejectedReq.RequestID), buyer1, nil,
			&history, http.StatusOK)
		if history.Status != "REQUESTED" || history.Generation != 1 || history.RefundCents <= 0 {
			t.Fatalf("buyer after-sale detail = %+v", history)
		}
		if status, _ := gapRequest(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/me/after-sales/%d", trade, rejectedReq.RequestID), buyer2, nil); status != http.StatusNotFound {
			t.Fatalf("stranger reading after-sale detail answered %d, want 404", status)
		}
		// STAFF lacks MANAGE_ORDERS and cannot decide; the shop OWNER (buyer1)
		// rejects this request.
		if status, _ := gapRequest(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/after-sales/%d/decision", trade, rejectedReq.RequestID), buyer2,
			map[string]any{"decision": "REJECT", "expectedVersion": history.Version}); status != http.StatusForbidden {
			t.Fatalf("STAFF deciding after-sale answered %d, want 403", status)
		}
		var decided struct {
			RequestID int64  `json:"requestId"`
			Status    string `json:"status"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/after-sales/%d/decision", trade, rejectedReq.RequestID), buyer1,
			map[string]any{"decision": "REJECT", "expectedVersion": history.Version},
			&decided, http.StatusOK)
		if decided.Status != "REJECTED" {
			t.Fatalf("rejected after-sale = %+v", decided)
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/me/after-sales/%d", trade, rejectedReq.RequestID), buyer1, nil,
			&history, http.StatusOK)
		if history.Status != "REJECTED" {
			t.Fatalf("buyer history after reject = %+v", history)
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/shops/%d/after-sales/%d", trade, st.shop1, rejectedReq.RequestID),
			buyer1, nil, &history, http.StatusOK)
		if history.Status != "REJECTED" {
			t.Fatalf("shop history after reject = %+v", history)
		}

		// Line2: request, operator queue, merchant approve, operator refund.
		var approvedReq struct {
			RequestID int64  `json:"requestId"`
			LineID    int64  `json:"lineId"`
			Status    string `json:"status"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/orders/lines/%d/after-sales", trade, st.line2), buyer1,
			map[string]any{"quantity": 1, "reason": "验收退款",
				"operationId": "after-refund-" + run}, &approvedReq, http.StatusCreated)
		var queue []gapAfterSaleRow
		gapExpected(t, client, http.MethodGet, trade+"/api/after-sales/queue", operator, nil,
			&queue, http.StatusOK)
		if !gapHasAfterSale(queue, approvedReq.RequestID, "REQUESTED") {
			t.Fatalf("operator after-sale queue missing #%d REQUESTED: %+v",
				approvedReq.RequestID, queue)
		}
		if status, _ := gapRequest(t, client, http.MethodGet, trade+"/api/after-sales/queue",
			buyer1, nil); status != http.StatusForbidden {
			t.Fatalf("buyer reading operator after-sale queue answered %d, want 403", status)
		}
		// Operator cannot refund before merchant approval.
		if status, _ := gapRequest(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/after-sales/%d/refund", trade, approvedReq.RequestID), operator,
			map[string]any{"generation": 1}); status != http.StatusConflict {
			t.Fatalf("pre-approval refund answered %d, want 409", status)
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/me/after-sales/%d", trade, approvedReq.RequestID), buyer1, nil,
			&history, http.StatusOK)
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/after-sales/%d/decision", trade, approvedReq.RequestID), buyer2,
			map[string]any{"decision": "APPROVE", "expectedVersion": history.Version},
			&decided, http.StatusOK)
		if decided.Status != "REFUNDING" {
			t.Fatalf("approved after-sale = %+v", decided)
		}
		gapExpected(t, client, http.MethodGet, trade+"/api/after-sales/queue?state=REFUNDING",
			operator, nil, &queue, http.StatusOK)
		if !gapHasAfterSale(queue, approvedReq.RequestID, "REFUNDING") {
			t.Fatalf("operator queue missing #%d REFUNDING: %+v", approvedReq.RequestID, queue)
		}
		if status, _ := gapRequest(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/after-sales/%d/refund", trade, approvedReq.RequestID), buyer2,
			map[string]any{"generation": 1}); status != http.StatusForbidden {
			t.Fatalf("merchant executing refund answered %d, want 403", status)
		}
		var refunded struct {
			RequestID int64  `json:"requestId"`
			Status    string `json:"status"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/after-sales/%d/refund", trade, approvedReq.RequestID), operator,
			map[string]any{"generation": history.Generation}, &refunded, http.StatusOK)
		if refunded.Status != "SUCCEEDED" {
			t.Fatalf("refund execution = %+v; %s", refunded, gapTrustedPaymentMockNote)
		}
		// Replay is terminal and returns SUCCEEDED.
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/after-sales/%d/refund", trade, approvedReq.RequestID), operator,
			map[string]any{"generation": history.Generation}, &refunded, http.StatusOK)
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/me/after-sales/%d", trade, approvedReq.RequestID), buyer1, nil,
			&history, http.StatusOK)
		if history.Status != "SUCCEEDED" || history.RefundCents <= 0 {
			t.Fatalf("buyer history after refund = %+v", history)
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/shops/%d/after-sales/%d", trade, st.shop2, approvedReq.RequestID),
			buyer2, nil, &history, http.StatusOK)
		if history.Status != "SUCCEEDED" {
			t.Fatalf("shop history after refund = %+v", history)
		}
		gapExpected(t, client, http.MethodGet, trade+"/api/after-sales/queue?limit=200",
			operator, nil, &queue, http.StatusOK)
		for _, entry := range queue {
			if entry.RequestID == approvedReq.RequestID {
				t.Fatalf("finished request #%d still in open operator queue", approvedReq.RequestID)
			}
		}
		var mine []gapAfterSaleRow
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/me/after-sales?orderId=%d", trade, st.orderID), buyer1, nil,
			&mine, http.StatusOK)
		if !gapHasAfterSale(mine, rejectedReq.RequestID, "REJECTED") ||
			!gapHasAfterSale(mine, approvedReq.RequestID, "SUCCEEDED") {
			t.Fatalf("buyer after-sale list by order = %+v", mine)
		}
		var shopList []gapAfterSaleRow
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/shops/%d/after-sales", trade, st.shop2), buyer2, nil,
			&shopList, http.StatusOK)
		if !gapHasAfterSale(shopList, approvedReq.RequestID, "SUCCEEDED") {
			t.Fatalf("shop2 after-sale list = %+v", shopList)
		}
	})

	t.Run("couponExpiryStopAndSeckillOperations", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		expiryTemplate := gapCouponTemplate(t, client, trade, operator, "本地验收过期券-"+run,
			50, 1, 3, now.Add(-2*time.Hour), now.Add(10*time.Second), false)
		var claim struct {
			CouponID int64 `json:"couponId"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/me/coupons/%d/claim", trade, expiryTemplate), buyer2,
			map[string]any{"operationId": "claim-expiry-" + run}, &claim, http.StatusCreated)
		var welfare struct {
			Coupons []struct {
				CouponID int64  `json:"couponId"`
				Status   string `json:"status"`
			} `json:"coupons"`
			Offers []struct {
				TemplateID int64 `json:"templateId"`
				Claimable  bool  `json:"claimable"`
			} `json:"offers"`
		}
		deadline := time.Now().Add(30 * time.Second)
		for {
			gapExpected(t, client, http.MethodGet, trade+"/api/me/coupons", buyer2, nil, &welfare,
				http.StatusOK)
			if gapHasCouponStatus(welfare.Coupons, claim.CouponID, "EXPIRED") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("coupon #%d did not expire before deadline: %+v", claim.CouponID, welfare.Coupons)
			}
			time.Sleep(500 * time.Millisecond)
		}
		for _, offer := range welfare.Offers {
			if offer.TemplateID == expiryTemplate && offer.Claimable {
				t.Fatalf("expired template #%d still offered as claimable", expiryTemplate)
			}
		}
		var template struct {
			TemplateID int64  `json:"templateId"`
			Status     string `json:"status"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/coupons/templates/%d/status", trade, expiryTemplate), operator,
			map[string]any{"status": "STOPPED"}, &template, http.StatusOK)
		if template.Status != "STOPPED" {
			t.Fatalf("stopped template = %+v", template)
		}
		if status, _ := gapRequest(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/coupons/templates/%d/status", trade, expiryTemplate), buyer2,
			map[string]any{"status": "ACTIVE"}); status != http.StatusForbidden {
			t.Fatalf("buyer changing coupon template answered %d, want 403", status)
		}

		// Seckill operations expose operator reads and refuse non-operators.
		var campaigns []struct {
			AllocationID int64  `json:"allocationId"`
			ActivityID   *int64 `json:"activityId"`
		}
		gapExpected(t, client, http.MethodGet, trade+"/api/seckill/campaigns", operator, nil,
			&campaigns, http.StatusOK)
		reservationAllocationID := int64(999999999)
		if len(campaigns) > 0 {
			reservationAllocationID = campaigns[0].AllocationID
		}
		var reservations []json.RawMessage
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/seckill/campaigns/%d/reservations", trade,
				reservationAllocationID), operator, nil, &reservations, http.StatusOK)
		if status, _ := gapRequest(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/seckill/campaigns/%d/reservations", trade,
				reservationAllocationID), buyer1, nil); status != http.StatusForbidden {
			t.Fatalf("buyer reading seckill reservations answered %d, want 403", status)
		}
		var poison []json.RawMessage
		gapExpected(t, client, http.MethodGet, trade+"/api/seckill/poison", operator, nil,
			&poison, http.StatusOK)
		if status, _ := gapRequest(t, client, http.MethodGet, trade+"/api/seckill/campaigns",
			buyer1, nil); status != http.StatusForbidden {
			t.Fatalf("buyer reading seckill campaigns answered %d, want 403", status)
		}
		if status, _ := gapRequest(t, client, http.MethodGet, trade+"/api/seckill/poison",
			buyer1, nil); status != http.StatusForbidden {
			t.Fatalf("buyer reading seckill poison answered %d, want 403", status)
		}
		if status, body := gapRequest(t, client, http.MethodPost,
			trade+"/api/seckill/campaigns/999999999/close", operator,
			map[string]any{"activityId": 1}); status != http.StatusNotFound {
			t.Fatalf("closing unknown seckill allocation answered %d (%s), want 404", status, body)
		}
	})

	t.Run("revokeShopMemberAtEnd", func(t *testing.T) {
		path := fmt.Sprintf("%s/api/shops/%d/members/%s", edge, st.shop1, buyer2Subject)
		gapExpected(t, client, http.MethodDelete, path, buyer1, nil, nil, http.StatusNoContent)
		var members []struct {
			SubjectID string `json:"subjectId"`
			Role      string `json:"role"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/shops/%d/members", edge, st.shop1), buyer1, nil, &members,
			http.StatusOK)
		if gapHasMember(members, buyer2Subject, "STAFF") {
			t.Fatalf("revoked member still present: %+v", members)
		}
		// Revocation takes effect on the next call: buyer2 is no longer shop1 staff.
		if status, _ := gapRequest(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/shops/%d/orders", trade, st.shop1), buyer2, nil); status != http.StatusForbidden {
			t.Fatalf("revoked member reading shop1 orders answered %d, want 403", status)
		}
	})
}

// ---- helpers ----

func gapRequest(t *testing.T, client *http.Client, method, url, token string, body any) (int, []byte) {
	t.Helper()
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal %s %s: %v", method, url, err)
		}
	}
	return gapRawRequest(t, client, method, url, token, raw, "")
}

func gapRawRequest(t *testing.T, client *http.Client, method, url, token string, body []byte,
	signature string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, url, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if signature != "" {
		req.Header.Set("X-Signature", signature)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, raw
}

func gapExpected(t *testing.T, client *http.Client, method, url, token string, body, out any,
	expected ...int) []byte {
	t.Helper()
	status, raw := gapRequest(t, client, method, url, token, body)
	ok := false
	for _, want := range expected {
		if status == want {
			ok = true
			break
		}
	}
	if !ok {
		t.Fatalf("%s %s: got %d, want %v, body %s", method, url, status, expected, raw)
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s: decode %s: %v", method, url, raw, err)
		}
	}
	return raw
}

func gapSign(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func gapHumanOperatorToken(t *testing.T) string {
	t.Helper()
	if token := os.Getenv("MARKET_E2E_HUMAN_OPERATOR_TOKEN"); token != "" {
		return token
	}
	adminPassword := os.Getenv("MARKET_E2E_KEYCLOAK_ADMIN_PASSWORD")
	if adminPassword == "" {
		t.Skip("MARKET_E2E_KEYCLOAK_ADMIN_PASSWORD or MARKET_E2E_HUMAN_OPERATOR_TOKEN is required")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	cmd := exec.Command("python3",
		filepath.Join(root, "scripts", "dev", "oidc", "temporary_human_operator_token.py"))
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
		t.Fatalf("mint temporary human operator through TOTP PKCE: %v: %s", err, string(raw))
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		t.Fatal("TOTP PKCE returned an empty human operator token")
	}
	return token
}

func gapApply(t *testing.T, client *http.Client, edge, token, shopName, phone string) int64 {
	t.Helper()
	raw := gapExpected(t, client, http.MethodPost, edge+"/api/merchants/applications", token,
		map[string]any{"shopName": shopName, "contactPhone": phone}, nil, http.StatusCreated)
	var id int64
	if err := json.Unmarshal(raw, &id); err != nil || id <= 0 {
		t.Fatalf("application create returned %s (%v), want numeric id", raw, err)
	}
	return id
}

func gapApplyAndApprove(t *testing.T, client *http.Client, edge, applicant, operator,
	shopName, phone string) int64 {
	t.Helper()
	id := gapApply(t, client, edge, applicant, shopName, phone)
	var mine struct {
		ApplicationID int64  `json:"applicationId"`
		ShopName      string `json:"shopName"`
		Status        string `json:"status"`
		Version       int64  `json:"version"`
	}
	gapExpected(t, client, http.MethodGet, edge+"/api/merchants/applications/mine", applicant,
		nil, &mine, http.StatusOK)
	if mine.ApplicationID != id || mine.Status != "PENDING" || mine.ShopName != shopName {
		t.Fatalf("application mine = %+v, want #%d PENDING %q", mine, id, shopName)
	}
	// The applicant cannot read the operator queue.
	if status, _ := gapRequest(t, client, http.MethodGet, edge+"/api/merchants/applications",
		applicant, nil); status != http.StatusForbidden {
		t.Fatalf("applicant reading operator application queue answered %d, want 403", status)
	}
	var queue []struct {
		ApplicationID int64  `json:"applicationId"`
		ShopName      string `json:"shopName"`
		Version       int64  `json:"version"`
	}
	gapExpected(t, client, http.MethodGet, edge+"/api/merchants/applications", operator, nil,
		&queue, http.StatusOK)
	var version int64
	found := false
	for _, app := range queue {
		if app.ApplicationID == id && app.ShopName == shopName {
			version = app.Version
			found = true
		}
	}
	if !found {
		t.Fatalf("operator queue missing application #%d %q", id, shopName)
	}
	var approved struct {
		ApplicationID int64 `json:"applicationId"`
		MerchantID    int64 `json:"merchantId"`
		ShopID        int64 `json:"shopId"`
	}
	gapExpected(t, client, http.MethodPost,
		fmt.Sprintf("%s/api/merchants/applications/%d/approve", edge, id), operator,
		map[string]any{"expectedVersion": version}, &approved, http.StatusOK)
	if approved.ApplicationID != id || approved.MerchantID <= 0 || approved.ShopID <= 0 {
		t.Fatalf("approve returned %+v", approved)
	}
	return approved.ShopID
}

func gapPublishedProduct(t *testing.T, client *http.Client, edge, trade, operator, merchant string,
	shopID int64, name string, priceCents, stock int64, stockKey string) (int64, int64) {
	t.Helper()
	var product struct {
		ProductID    int64             `json:"productId"`
		ShopID       int64             `json:"shopId"`
		Status       string            `json:"status"`
		Version      int64             `json:"version"`
		PriceCents   int64             `json:"priceCents"`
		PriceVersion int64             `json:"priceVersion"`
		Images       []string          `json:"images"`
		Attributes   map[string]string `json:"attributes"`
	}
	gapExpected(t, client, http.MethodPost, edge+"/api/products", merchant,
		map[string]any{"shopId": shopID, "name": name, "spec": "local acceptance",
			"priceCents": priceCents, "aiProduct": false, "entitlementKind": "NONE",
			"images":     []string{"https://cdn.local-acceptance.example/product-a.png", "/assets/design-v2/product-a-2.png"},
			"attributes": map[string]string{"材质": "本地验收", "容量": "500ml"}},
		&product, http.StatusCreated)
	if product.ProductID == 0 || product.ShopID != shopID || product.Status != "DRAFT" ||
		product.PriceCents != priceCents || product.PriceVersion == 0 ||
		len(product.Images) != 2 || product.Attributes["材质"] != "本地验收" {
		t.Fatalf("product draft = %+v", product)
	}
	var submitted struct {
		ProductID int64  `json:"productId"`
		Status    string `json:"status"`
		Version   int64  `json:"version"`
	}
	gapExpected(t, client, http.MethodPost,
		fmt.Sprintf("%s/api/products/%d/submit", edge, product.ProductID), merchant,
		map[string]any{"expectedVersion": product.Version}, &submitted, http.StatusOK)
	if submitted.Status != "PENDING_REVIEW" {
		t.Fatalf("product submit = %+v", submitted)
	}
	var queue []struct {
		ProductID int64  `json:"productId"`
		Status    string `json:"status"`
		Version   int64  `json:"version"`
	}
	gapExpected(t, client, http.MethodGet, edge+"/api/products/review-queue", operator, nil,
		&queue, http.StatusOK)
	found := false
	for _, item := range queue {
		if item.ProductID == product.ProductID {
			found = item.Status == "PENDING_REVIEW" && item.Version == submitted.Version
		}
	}
	if !found {
		t.Fatalf("review queue missing product #%d at version %d: %+v",
			product.ProductID, submitted.Version, queue)
	}
	if status, _ := gapRequest(t, client, http.MethodGet, edge+"/api/products/review-queue",
		merchant, nil); status != http.StatusForbidden {
		t.Fatalf("merchant reading product review queue answered %d, want 403", status)
	}
	var reviewed struct {
		ProductID int64  `json:"productId"`
		Status    string `json:"status"`
		Version   int64  `json:"version"`
	}
	gapExpected(t, client, http.MethodPost,
		fmt.Sprintf("%s/api/products/%d/review", edge, product.ProductID), operator,
		map[string]any{"decision": "APPROVE", "expectedVersion": submitted.Version},
		&reviewed, http.StatusOK)
	if reviewed.Status != "PUBLISHED" {
		t.Fatalf("product review = %+v", reviewed)
	}
	// Republish a different price at the current price version.
	newPrice := priceCents - 300
	var price struct {
		SkuID        int64 `json:"skuId"`
		PriceCents   int64 `json:"priceCents"`
		PriceVersion int64 `json:"priceVersion"`
	}
	gapExpected(t, client, http.MethodPost, edge+"/api/products/prices", merchant,
		map[string]any{"skuId": product.ProductID, "priceCents": newPrice,
			"expectedVersion": product.PriceVersion}, &price, http.StatusOK)
	if price.PriceCents != newPrice || price.PriceVersion != product.PriceVersion+1 {
		t.Fatalf("price publish = %+v", price)
	}
	// Stock-in is idempotent on idemKey and writes a movement.
	var stockRow struct {
		SkuID             int64 `json:"skuId"`
		OrdinaryAvailable int64 `json:"ordinaryAvailable"`
		Version           int64 `json:"version"`
	}
	gapExpected(t, client, http.MethodPost,
		fmt.Sprintf("%s/api/shops/%d/inventory/%d/stock-in", trade, shopID, product.ProductID),
		merchant, map[string]any{"quantity": stock, "reason": "本地验收入库",
			"idemKey": stockKey}, &stockRow, http.StatusOK)
	if stockRow.SkuID != product.ProductID || stockRow.OrdinaryAvailable != stock {
		t.Fatalf("stock-in = %+v, want %d available", stockRow, stock)
	}
	gapExpected(t, client, http.MethodPost,
		fmt.Sprintf("%s/api/shops/%d/inventory/%d/stock-in", trade, shopID, product.ProductID),
		merchant, map[string]any{"quantity": stock, "reason": "本地验收入库",
			"idemKey": stockKey}, &stockRow, http.StatusOK)
	if stockRow.OrdinaryAvailable != stock {
		t.Fatalf("stock-in replay doubled stock: %+v", stockRow)
	}
	var movements []struct {
		Kind     string `json:"kind"`
		Quantity int64  `json:"quantity"`
		IdemKey  string `json:"idemKey"`
	}
	gapExpected(t, client, http.MethodGet,
		fmt.Sprintf("%s/api/shops/%d/inventory/%d/movements?limit=20", trade, shopID,
			product.ProductID), merchant, nil, &movements, http.StatusOK)
	if len(movements) == 0 || movements[0].IdemKey != stockKey || movements[0].Quantity != stock {
		t.Fatalf("movements after stock-in = %+v", movements)
	}
	return product.ProductID, price.PriceVersion
}

type gapCartView struct {
	CartVersion int64 `json:"cartVersion"`
	Lines       []struct {
		SkuID    int64 `json:"skuId"`
		Quantity int64 `json:"quantity"`
	} `json:"lines"`
	ShippingCents int64 `json:"shippingCents"`
	PayableCents  int64 `json:"payableCents"`
}

func gapClearCart(t *testing.T, client *http.Client, trade, token string) {
	t.Helper()
	var cart gapCartView
	gapExpected(t, client, http.MethodGet, trade+"/api/cart", token, nil, &cart, http.StatusOK)
	for _, line := range cart.Lines {
		gapExpected(t, client, http.MethodDelete,
			fmt.Sprintf("%s/api/cart/lines/%d", trade, line.SkuID), token, nil, nil, http.StatusOK)
	}
}

func gapAddCart(t *testing.T, client *http.Client, trade, token string, productID, shopID,
	quantity int64, operationID string) gapCartView {
	t.Helper()
	var cart gapCartView
	gapExpected(t, client, http.MethodPost, trade+"/api/cart/lines", token,
		map[string]any{"skuId": productID, "productId": productID, "shopId": shopID,
			"quantity": quantity, "operationId": operationID}, &cart, http.StatusOK)
	return cart
}

func gapPatchCart(t *testing.T, client *http.Client, trade, token string, productID,
	quantity int64) gapCartView {
	t.Helper()
	var cart gapCartView
	gapExpected(t, client, http.MethodPatch,
		fmt.Sprintf("%s/api/cart/lines/%d", trade, productID), token,
		map[string]any{"quantity": quantity}, &cart, http.StatusOK)
	return cart
}

func gapDeleteCart(t *testing.T, client *http.Client, trade, token string, productID int64) {
	t.Helper()
	gapExpected(t, client, http.MethodDelete,
		fmt.Sprintf("%s/api/cart/lines/%d", trade, productID), token, nil, nil, http.StatusOK)
}

func gapCreateAddress(t *testing.T, client *http.Client, edge, token, detail string) int64 {
	t.Helper()
	var address struct {
		AddressID int64 `json:"addressId"`
	}
	gapExpected(t, client, http.MethodPost, edge+"/api/me/addresses", token,
		map[string]any{"recipient": "本地验收买家", "phone": "13800000000",
			"province": "浙江省", "city": "杭州市", "district": "西湖区", "detail": detail,
			"label": "本地验收", "isDefault": true}, &address, http.StatusCreated)
	if address.AddressID <= 0 {
		t.Fatalf("address create returned %+v", address)
	}
	return address.AddressID
}

func gapCouponTemplate(t *testing.T, client *http.Client, trade, operator, name string,
	discountCents, perSubject, totalBudget int64, validFrom, validUntil time.Time,
	compensable bool) int64 {
	t.Helper()
	var template struct {
		TemplateID    int64  `json:"templateId"`
		Name          string `json:"name"`
		Status        string `json:"status"`
		TotalBudget   int64  `json:"totalBudget"`
		DiscountCents int64  `json:"discountCents"`
	}
	gapExpected(t, client, http.MethodPost, trade+"/api/coupons/templates", operator,
		map[string]any{"name": name, "discountCents": discountCents,
			"perSubjectLimit": perSubject, "totalBudget": totalBudget,
			"validFrom": validFrom.Format(time.RFC3339), "validUntil": validUntil.Format(time.RFC3339),
			"compensable": compensable}, &template, http.StatusCreated)
	if template.TemplateID == 0 || template.Status != "ACTIVE" ||
		template.TotalBudget != totalBudget || template.DiscountCents != discountCents {
		t.Fatalf("coupon template = %+v", template)
	}
	return template.TemplateID
}

func gapHasShopRole(shops []struct {
	ShopID int64  `json:"shopId"`
	Role   string `json:"role"`
}, shopID int64, role string) bool {
	for _, shop := range shops {
		if shop.ShopID == shopID && shop.Role == role {
			return true
		}
	}
	return false
}

func gapHasMember(members []struct {
	SubjectID string `json:"subjectId"`
	Role      string `json:"role"`
}, subject, role string) bool {
	for _, member := range members {
		if member.SubjectID == subject && member.Role == role {
			return true
		}
	}
	return false
}

func gapHasLedgerEvent(events []struct {
	Event string `json:"event"`
}, want string) bool {
	for _, event := range events {
		if event.Event == want {
			return true
		}
	}
	return false
}

func gapHasOrder(orders []struct {
	OrderID int64  `json:"orderId"`
	Status  string `json:"status"`
}, id int64, status string) bool {
	for _, order := range orders {
		if order.OrderID == id && order.Status == status {
			return true
		}
	}
	return false
}

func gapHasCouponStatus(coupons []struct {
	CouponID int64  `json:"couponId"`
	Status   string `json:"status"`
}, id int64, status string) bool {
	for _, coupon := range coupons {
		if coupon.CouponID == id && coupon.Status == status {
			return true
		}
	}
	return false
}

func gapHasReview(rows []struct {
	ReviewID int64 `json:"reviewId"`
}, id int64) bool {
	for _, row := range rows {
		if row.ReviewID == id {
			return true
		}
	}
	return false
}

func gapHasReviewText(rows []struct {
	ReviewID int64  `json:"reviewId"`
	Text     string `json:"text"`
	Version  int64  `json:"version"`
}, text string) bool {
	for _, row := range rows {
		if row.Text == text {
			return true
		}
	}
	return false
}

func gapHasReviewStatus(rows []struct {
	ReviewID int64  `json:"reviewId"`
	Status   string `json:"status"`
}, id int64, status string) bool {
	for _, row := range rows {
		if row.ReviewID == id && row.Status == status {
			return true
		}
	}
	return false
}

func gapHasReport(rows []struct {
	ReportID int64  `json:"reportId"`
	Status   string `json:"status"`
}, id int64) bool {
	for _, row := range rows {
		if row.ReportID == id {
			return true
		}
	}
	return false
}

func gapHasReportStatus(rows []struct {
	ReportID int64  `json:"reportId"`
	Status   string `json:"status"`
}, id int64, status string) bool {
	for _, row := range rows {
		if row.ReportID == id && row.Status == status {
			return true
		}
	}
	return false
}

func gapHasTimelineAction(rows []struct {
	Action string `json:"action"`
	Actor  string `json:"actor"`
}, action string) bool {
	for _, row := range rows {
		if row.Action == action {
			return true
		}
	}
	return false
}

type gapAfterSaleRow struct {
	RequestID  int64  `json:"requestId"`
	Status     string `json:"status"`
	Version    int64  `json:"version"`
	Generation int64  `json:"generation"`
}

func gapHasAfterSale(rows []gapAfterSaleRow, id int64, status string) bool {
	for _, row := range rows {
		if row.RequestID == id && row.Status == status {
			return true
		}
	}
	return false
}

func gapHasString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func gapHasConversation(rows []struct {
	ConversationID int64 `json:"conversationId"`
}, id int64) bool {
	for _, row := range rows {
		if row.ConversationID == id {
			return true
		}
	}
	return false
}

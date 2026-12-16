//go:build e2e_analytics

package e2e

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestCommerceFactsReconcileWithMySQL closes the ordinary-commerce cohort
// acceptance left open by the Plan 4 evidence. It drives the real Java checkout,
// payment, AI-credit fulfilment and mock refund, then compares the durable MySQL
// authority with the facts that reached ClickHouse through Kafka and the real
// Connect sink.
func TestCommerceFactsReconcileWithMySQL(t *testing.T) {
	base := strings.TrimRight(os.Getenv("MARKET_E2E_JAVA_BASE_URL"), "/")
	commerceDSN := os.Getenv("MARKET_E2E_MYSQL_DSN")
	billingDSN := os.Getenv("MARKET_E2E_BILLING_MYSQL_DSN")
	callbackSecret := os.Getenv("MARKET_E2E_CALLBACK_SECRET")
	if base == "" || commerceDSN == "" || billingDSN == "" || callbackSecret == "" ||
		os.Getenv("CLICKHOUSE_URL") == "" || os.Getenv("CLICKHOUSE_USER") == "" {
		t.Skip("Java, commerce/billing MySQL, callback secret and ClickHouse are required")
	}

	client := &http.Client{Timeout: 20 * time.Second}
	javaSession := os.Getenv("MARKET_E2E_JAVA_TOKEN")
	if javaSession == "" {
		javaSession = javaTokenFor(t)
	}
	subject := jwtSubject(t, javaSession)
	product := seedParityCredit(t, subject, billingDSN)
	orderID := purchaseParityProduct(t, client, base, javaSession, product,
		callbackSecret, "analytics-reconcile")
	if !waitForBillingCredit(t, billingDSN, orderID, 60*time.Second) {
		t.Fatalf("Billing did not record the paid CREDIT line for checkout %d", orderID)
	}
	lineID := javaOrderLineID(t, client, base, javaSession, orderID)
	operatorToken := os.Getenv("MARKET_E2E_OPERATOR_TOKEN")
	if operatorToken == "" {
		operatorToken = operatorTokenFor(t)
	}
	reviewResp := post(t, client,
		fmt.Sprintf("%s/api/orders/%d/lines/%d/reviews", base, orderID, lineID),
		map[string]any{"rating": 5, "text": "analytics reconciliation review",
			"operationId": "analytics-reconcile-review-" + strconv.FormatInt(orderID, 10)},
		javaSession)
	if reviewResp.StatusCode != http.StatusCreated {
		t.Fatalf("submit review: got %d, body %s",
			reviewResp.StatusCode, readBody(reviewResp))
	}
	var review struct {
		ReviewID int64 `json:"reviewId"`
	}
	if err := json.NewDecoder(reviewResp.Body).Decode(&review); err != nil {
		t.Fatalf("decode review: %v", err)
	}
	reviewResp.Body.Close()
	if review.ReviewID == 0 {
		t.Fatal("review returned no review id")
	}
	moderationResp := post(t, client,
		fmt.Sprintf("%s/api/reviews/%d/moderation", base, review.ReviewID),
		map[string]any{"action": "PUBLISH", "expectedVersion": 1}, operatorToken)
	if moderationResp.StatusCode != http.StatusOK {
		t.Fatalf("moderate review: got %d, body %s",
			moderationResp.StatusCode, readBody(moderationResp))
	}
	var moderated struct {
		Status  string `json:"status"`
		Version int64  `json:"version"`
	}
	if err := json.NewDecoder(moderationResp.Body).Decode(&moderated); err != nil {
		t.Fatalf("decode moderation: %v", err)
	}
	moderationResp.Body.Close()
	if moderated.Status != "PUBLISHED" || moderated.Version != 2 {
		t.Fatalf("moderation returned %+v", moderated)
	}

	afterSaleResp := post(t, client,
		fmt.Sprintf("%s/api/orders/lines/%d/after-sales", base, lineID),
		map[string]any{"quantity": 1, "reason": "analytics reconciliation",
			"operationId": "analytics-reconcile-refund-" + strconv.FormatInt(orderID, 10)},
		javaSession)
	if afterSaleResp.StatusCode != http.StatusCreated {
		t.Fatalf("create after-sale: got %d, body %s",
			afterSaleResp.StatusCode, readBody(afterSaleResp))
	}
	var afterSale struct {
		RequestID int64 `json:"requestId"`
	}
	if err := json.NewDecoder(afterSaleResp.Body).Decode(&afterSale); err != nil {
		t.Fatalf("decode after-sale: %v", err)
	}
	afterSaleResp.Body.Close()
	if afterSale.RequestID == 0 {
		t.Fatal("after-sale returned no request id")
	}
	decisionResp := post(t, client,
		fmt.Sprintf("%s/api/after-sales/%d/decision", base, afterSale.RequestID),
		map[string]any{"decision": "APPROVE", "expectedVersion": 0}, javaSession)
	if decisionResp.StatusCode != http.StatusOK {
		t.Fatalf("approve after-sale: got %d, body %s",
			decisionResp.StatusCode, readBody(decisionResp))
	}
	readBody(decisionResp)
	refundResp := post(t, client,
		fmt.Sprintf("%s/api/after-sales/%d/refund", base, afterSale.RequestID),
		map[string]any{"generation": 1}, operatorToken)
	if refundResp.StatusCode != http.StatusOK {
		t.Fatalf("execute refund: got %d, body %s",
			refundResp.StatusCode, readBody(refundResp))
	}
	var refund struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(refundResp.Body).Decode(&refund); err != nil {
		t.Fatalf("decode refund: %v", err)
	}
	refundResp.Body.Close()
	if refund.Status != "SUCCEEDED" {
		t.Fatalf("refund returned %+v", refund)
	}

	db, err := sql.Open("mysql", commerceDSN)
	if err != nil {
		t.Fatalf("open commerce MySQL: %v", err)
	}
	defer db.Close()

	var status string
	var payableCents int64
	if err := db.QueryRow(`SELECT status, payable_cents FROM checkout WHERE id = ?`,
		orderID).Scan(&status, &payableCents); err != nil {
		t.Fatalf("read checkout authority: %v", err)
	}
	if status != "PAID" {
		t.Fatalf("checkout %d status = %s, want PAID", orderID, status)
	}
	var merchantOrders int64
	var merchantPayable int64
	var merchantOrderID int64
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(payable_cents), 0), COALESCE(MIN(id), 0)
FROM merchant_order WHERE checkout_id = ?`, orderID).Scan(&merchantOrders, &merchantPayable,
		&merchantOrderID); err != nil {
		t.Fatalf("read merchant order authority: %v", err)
	}
	if merchantOrders == 0 || merchantPayable != payableCents {
		t.Fatalf("merchant orders=%d payable=%d, checkout payable=%d",
			merchantOrders, merchantPayable, payableCents)
	}
	var paymentAmount int64
	if err := db.QueryRow(`SELECT amount_cents FROM payment_attempt
WHERE checkout_id = ? AND status = 'SUCCEEDED'`, orderID).Scan(&paymentAmount); err != nil {
		t.Fatalf("read successful payment authority: %v", err)
	}
	var refundCents int64
	var refundStatus string
	if err := db.QueryRow(`SELECT refund_cents, status FROM after_sale_request WHERE id = ?`,
		afterSale.RequestID).Scan(&refundCents, &refundStatus); err != nil {
		t.Fatalf("read after-sale authority: %v", err)
	}
	if refundStatus != "SUCCEEDED" {
		t.Fatalf("after-sale %d status = %s, want SUCCEEDED", afterSale.RequestID, refundStatus)
	}
	var deliveredLines int64
	var deliveredQuantity int64
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(l.quantity), 0)
FROM fulfillment_task t JOIN order_line l ON l.id = t.line_id
WHERE t.order_id = ? AND t.state = 'DELIVERED'`, orderID).Scan(&deliveredLines,
		&deliveredQuantity); err != nil {
		t.Fatalf("read delivered fulfillment authority: %v", err)
	}
	if deliveredLines == 0 {
		t.Fatalf("checkout %d has no delivered fulfillment line", orderID)
	}

	deadline := time.Now().Add(90 * time.Second)
	var checkoutCount, checkoutUnique, checkoutAmount int64
	var paymentCount, paymentUnique, paymentPaid int64
	var fulfillmentCount, fulfillmentUnique, fulfillmentQuantity int64
	var refundCount, refundUnique, refunded int64
	var reviewCount, reviewUnique, reviewLineNo int64
	var moderatedCount, moderatedUnique, moderatedVersion int64
	var moderatedStatus string
	for time.Now().Before(deadline) {
		checkoutCount, checkoutUnique, checkoutAmount = commerceFactCheckoutAggregate(t, orderID)
		paymentCount, paymentUnique, paymentPaid = commerceFactAggregate(t,
			"PaymentSucceeded", orderID, "paid_amount_rmb_minor")
		fulfillmentCount, fulfillmentUnique, fulfillmentQuantity =
			commerceFactFulfillmentAggregate(t, merchantOrderID)
		refundCount, refundUnique, refunded = commerceFactAggregate(t,
			"RefundSucceeded", orderID, "refund_rmb_minor")
		reviewCount, reviewUnique, reviewLineNo = commerceFactReviewAggregate(t, review.ReviewID)
		moderatedCount, moderatedUnique, moderatedStatus, moderatedVersion =
			commerceFactReviewModeratedAggregate(t, review.ReviewID)
		if checkoutCount == merchantOrders &&
			paymentCount == 1 &&
			fulfillmentCount == 1 &&
			refundCount == 1 &&
			reviewCount == 1 &&
			moderatedCount == 1 {
			break
		}
		time.Sleep(2 * time.Second)
	}

	assertCommerceFactCohort(t, "CheckoutConfirmed", checkoutCount, checkoutUnique,
		merchantOrders, checkoutAmount, merchantPayable)
	assertCommerceFactCohort(t, "PaymentSucceeded", paymentCount, paymentUnique,
		1, paymentPaid, paymentAmount)
	assertCommerceFactCohort(t, "FulfillmentCompleted", fulfillmentCount, fulfillmentUnique,
		1, fulfillmentQuantity, deliveredQuantity)
	assertCommerceFactCohort(t, "RefundSucceeded", refundCount, refundUnique,
		1, refunded, refundCents)
	if reviewCount != 1 || reviewUnique != 1 || reviewLineNo != 1 {
		t.Errorf("ReviewSubmitted rows=%d unique=%d lineNo=%d, want 1/1/1",
			reviewCount, reviewUnique, reviewLineNo)
	}
	if moderatedCount != 1 || moderatedUnique != 1 || moderatedStatus != "PUBLISHED" ||
		moderatedVersion != 2 {
		t.Errorf("ReviewModerated rows=%d unique=%d status=%q version=%d, want 1/1/PUBLISHED/2",
			moderatedCount, moderatedUnique, moderatedStatus, moderatedVersion)
	}
	var reviewStatus string
	var reviewVersion int64
	if err := db.QueryRow(`SELECT status, version FROM review WHERE id = ?`,
		review.ReviewID).Scan(&reviewStatus, &reviewVersion); err != nil {
		t.Fatalf("read review authority: %v", err)
	}
	if reviewStatus != "PUBLISHED" || reviewVersion != 2 {
		t.Fatalf("review %d authority status=%s version=%d, want PUBLISHED/2",
			review.ReviewID, reviewStatus, reviewVersion)
	}
	t.Logf("reconciled checkout=%d payment=%d fulfillment=%d refund=%d review=%d moderated=%d for checkout %d",
		checkoutCount, paymentCount, fulfillmentCount, refundCount, reviewCount,
		moderatedCount, orderID)
}

func commerceFactReviewModeratedAggregate(t *testing.T, reviewID int64) (
	count, unique int64, status string, version int64) {
	t.Helper()
	query := fmt.Sprintf(`SELECT count(), uniqExact(event_id),
if(count() = 0, '', max(JSONExtractString(payload, 'status'))),
if(count() = 0, 0, max(JSONExtractInt(payload, 'version')))
FROM analytics.raw_fact FINAL
WHERE type = 'ReviewModerated' AND JSONExtractString(payload, 'review_id') = '%d'
FORMAT TSV`, reviewID)
	fields := strings.Split(strings.TrimSpace(chQuery(t, query)), "\t")
	if len(fields) != 4 {
		t.Fatalf("ReviewModerated aggregate returned %q", strings.Join(fields, "\t"))
	}
	count, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		t.Fatalf("ReviewModerated count: %v", err)
	}
	unique, err = strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		t.Fatalf("ReviewModerated unique count: %v", err)
	}
	status = fields[2]
	version, err = strconv.ParseInt(fields[3], 10, 64)
	if err != nil {
		t.Fatalf("ReviewModerated version: %v", err)
	}
	return count, unique, status, version
}

// TestCouponFactsReconcileWithMySQL proves the marketing facts reach ClickHouse
// through Kafka and the sink: claim a template as the buyer, lock and redeem it
// in a paid checkout, then compare both facts with the commerce ledger.
func TestCouponFactsReconcileWithMySQL(t *testing.T) {
	base := strings.TrimRight(os.Getenv("MARKET_E2E_JAVA_BASE_URL"), "/")
	commerceDSN := os.Getenv("MARKET_E2E_MYSQL_DSN")
	billingDSN := os.Getenv("MARKET_E2E_BILLING_MYSQL_DSN")
	callbackSecret := os.Getenv("MARKET_E2E_CALLBACK_SECRET")
	if base == "" || commerceDSN == "" || billingDSN == "" || callbackSecret == "" ||
		os.Getenv("CLICKHOUSE_URL") == "" || os.Getenv("CLICKHOUSE_USER") == "" {
		t.Skip("Java, commerce/billing MySQL, callback secret and ClickHouse are required")
	}
	client := &http.Client{Timeout: 20 * time.Second}
	javaSession := os.Getenv("MARKET_E2E_JAVA_TOKEN")
	if javaSession == "" {
		javaSession = javaTokenFor(t)
	}
	subject := jwtSubject(t, javaSession)
	db, err := sql.Open("mysql", commerceDSN)
	if err != nil {
		t.Fatalf("open commerce MySQL: %v", err)
	}
	defer db.Close()
	run := strconv.FormatInt(time.Now().UnixNano(), 10)
	templateName := "analytics-reconcile-" + run
	result, err := db.Exec(`INSERT INTO coupon_template
(name, discount_cents, per_subject_limit, total_budget, claimed, valid_from, valid_until, status, compensable)
VALUES (?, 100, 1, 10, 0, '2026-01-01 00:00:00', '2027-01-01 00:00:00', 'ACTIVE', FALSE)`,
		templateName)
	if err != nil {
		t.Fatalf("seed coupon template: %v", err)
	}
	templateID, err := result.LastInsertId()
	if err != nil {
		t.Fatalf("coupon template id: %v", err)
	}
	claimResp := post(t, client,
		fmt.Sprintf("%s/api/me/coupons/%d/claim", base, templateID),
		map[string]any{"operationId": "analytics-claim-" + run}, javaSession)
	if claimResp.StatusCode != http.StatusCreated {
		t.Fatalf("claim coupon: got %d, body %s",
			claimResp.StatusCode, readBody(claimResp))
	}
	var claimed struct {
		CouponID int64 `json:"couponId"`
	}
	if err := json.NewDecoder(claimResp.Body).Decode(&claimed); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	claimResp.Body.Close()
	if claimed.CouponID == 0 {
		t.Fatal("claim returned no coupon id")
	}

	product := seedParityCredit(t, subject, billingDSN)
	cartResp := post(t, client, base+"/api/cart/lines", map[string]any{
		"skuId": product.SkuID, "productId": product.ProductID,
		"shopId": product.ShopID, "quantity": 1, "operationId": "analytics-coupon-add-" + run,
	}, javaSession)
	if cartResp.StatusCode != http.StatusOK {
		t.Fatalf("coupon cart add: got %d, body %s",
			cartResp.StatusCode, readBody(cartResp))
	}
	readBody(cartResp)
	previewResp := post(t, client, base+"/api/checkout/preview",
		map[string]any{"couponIds": []int64{claimed.CouponID}}, javaSession)
	if previewResp.StatusCode != http.StatusOK {
		t.Fatalf("coupon preview: got %d, body %s",
			previewResp.StatusCode, readBody(previewResp))
	}
	var preview struct {
		PreviewID     int64  `json:"previewId"`
		Hash          string `json:"hash"`
		DiscountCents int64  `json:"discountCents"`
	}
	if err := json.NewDecoder(previewResp.Body).Decode(&preview); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	previewResp.Body.Close()
	if preview.DiscountCents != 100 {
		t.Fatalf("coupon preview discount = %d, want 100", preview.DiscountCents)
	}
	confirmResp := post(t, client, base+"/api/checkout/confirm", map[string]any{
		"previewId": preview.PreviewID, "previewHash": preview.Hash,
		"operationId": "analytics-coupon-confirm-" + run,
	}, javaSession)
	if confirmResp.StatusCode != http.StatusCreated {
		t.Fatalf("coupon confirm: got %d, body %s",
			confirmResp.StatusCode, readBody(confirmResp))
	}
	var order struct {
		OrderID      int64 `json:"orderId"`
		PayableCents int64 `json:"payableCents"`
		QuoteVersion int64 `json:"quoteVersion"`
	}
	if err := json.NewDecoder(confirmResp.Body).Decode(&order); err != nil {
		t.Fatalf("decode coupon checkout: %v", err)
	}
	confirmResp.Body.Close()
	beginResp := post(t, client,
		fmt.Sprintf("%s/api/payments/checkouts/%d/begin", base, order.OrderID),
		map[string]any{"amountCents": order.PayableCents, "quoteVersion": order.QuoteVersion,
			"operationId": "analytics-coupon-pay-" + run}, javaSession)
	if beginResp.StatusCode != http.StatusOK {
		t.Fatalf("coupon begin payment: got %d, body %s",
			beginResp.StatusCode, readBody(beginResp))
	}
	var payment struct {
		TradeID int64 `json:"tradeId"`
	}
	if err := json.NewDecoder(beginResp.Body).Decode(&payment); err != nil {
		t.Fatalf("decode payment: %v", err)
	}
	beginResp.Body.Close()
	callbackBody := fmt.Sprintf(
		`{"provider":"parity","tradeId":%d,"amountCents":%d,"status":"SUCCESS"}`,
		payment.TradeID, order.PayableCents)
	callbackResp := postSigned(t, client, base+"/api/payments/callback",
		[]byte(callbackBody), callbackSecret)
	if callbackResp.StatusCode != http.StatusOK {
		t.Fatalf("coupon payment callback: got %d, body %s",
			callbackResp.StatusCode, readBody(callbackResp))
	}
	readBody(callbackResp)

	deadline := time.Now().Add(90 * time.Second)
	var claimCount, claimUnique int64
	var redeemCount, redeemUnique, discountCents int64
	for time.Now().Before(deadline) {
		claimCount, claimUnique = commerceFactCouponClaimAggregate(t, claimed.CouponID)
		redeemCount, redeemUnique, discountCents = commerceFactCouponRedeemAggregate(t,
			claimed.CouponID, order.OrderID)
		if claimCount == 1 && redeemCount == 1 {
			break
		}
		time.Sleep(2 * time.Second)
	}
	assertCommerceFactCohort(t, "CouponClaimed", claimCount, claimUnique, 1, 0, 0)
	assertCommerceFactCohort(t, "CouponRedeemed", redeemCount, redeemUnique,
		1, discountCents, 100)
	var couponStatus string
	if err := db.QueryRow(`SELECT status FROM coupon_instance WHERE id = ?`,
		claimed.CouponID).Scan(&couponStatus); err != nil {
		t.Fatalf("read coupon authority: %v", err)
	}
	if couponStatus != "REDEEMED" {
		t.Fatalf("coupon %d status = %s, want REDEEMED", claimed.CouponID, couponStatus)
	}
	t.Logf("reconciled coupon claim=%d redeem=%d coupon=%d checkout=%d",
		claimCount, redeemCount, claimed.CouponID, order.OrderID)
}

func commerceFactReviewAggregate(t *testing.T, reviewID int64) (count, unique, lineNo int64) {
	t.Helper()
	query := fmt.Sprintf(`SELECT count(), uniqExact(event_id),
if(count() = 0, 0, max(JSONExtractInt(payload, 'lineNo')))
FROM analytics.raw_fact FINAL
WHERE type = 'ReviewSubmitted' AND JSONExtractString(payload, 'review_id') = '%d'
FORMAT TSV`, reviewID)
	fields := strings.Split(strings.TrimSpace(chQuery(t, query)), "\t")
	if len(fields) != 3 {
		t.Fatalf("ReviewSubmitted aggregate returned %q", strings.Join(fields, "\t"))
	}
	count, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		t.Fatalf("ReviewSubmitted count: %v", err)
	}
	unique, err = strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		t.Fatalf("ReviewSubmitted unique count: %v", err)
	}
	lineNo, err = strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		t.Fatalf("ReviewSubmitted lineNo: %v", err)
	}
	return count, unique, lineNo
}

func commerceFactCouponClaimAggregate(t *testing.T, couponInstanceID int64) (count, unique int64) {
	t.Helper()
	query := fmt.Sprintf(`SELECT count(), uniqExact(event_id)
FROM analytics.raw_fact FINAL
WHERE type = 'CouponClaimed' AND JSONExtractString(payload, 'coupon_instance_id') = '%d'
FORMAT TSV`, couponInstanceID)
	fields := strings.Split(strings.TrimSpace(chQuery(t, query)), "\t")
	if len(fields) != 2 {
		t.Fatalf("CouponClaimed aggregate returned %q", strings.Join(fields, "\t"))
	}
	count, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		t.Fatalf("CouponClaimed count: %v", err)
	}
	unique, err = strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		t.Fatalf("CouponClaimed unique count: %v", err)
	}
	return count, unique
}

func commerceFactCouponRedeemAggregate(t *testing.T, couponInstanceID, checkoutID int64) (count, unique, discount int64) {
	t.Helper()
	query := fmt.Sprintf(`SELECT count(), uniqExact(event_id),
if(count() = 0, 0, max(JSONExtractInt(payload, 'discount_rmb_minor')))
FROM analytics.raw_fact FINAL
WHERE type = 'CouponRedeemed'
  AND JSONExtractString(payload, 'coupon_instance_id') = '%d'
  AND JSONExtractInt(payload, 'checkout_id') = %d
FORMAT TSV`, couponInstanceID, checkoutID)
	fields := strings.Split(strings.TrimSpace(chQuery(t, query)), "\t")
	if len(fields) != 3 {
		t.Fatalf("CouponRedeemed aggregate returned %q", strings.Join(fields, "\t"))
	}
	count, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		t.Fatalf("CouponRedeemed count: %v", err)
	}
	unique, err = strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		t.Fatalf("CouponRedeemed unique count: %v", err)
	}
	discount, err = strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		t.Fatalf("CouponRedeemed discount: %v", err)
	}
	return count, unique, discount
}

// commerceFactCheckoutAggregate sums the per-merchant-order CheckoutConfirmed
// facts for one checkout. The main line grain carries the allocated amount on
// each lines[] entry, so the amount check sums the nested lines.
func commerceFactCheckoutAggregate(t *testing.T, checkoutID int64) (count, unique, amount int64) {
	t.Helper()
	query := fmt.Sprintf(`SELECT count(), uniqExact(event_id),
if(count() = 0, 0, sum(arraySum(arrayMap(x -> JSONExtractInt(x, 'paid_amount_rmb_minor'), JSONExtractArrayRaw(payload, 'lines')))))
FROM analytics.raw_fact FINAL
WHERE type = 'CheckoutConfirmed' AND JSONExtractInt(payload, 'checkout_id') = %d
FORMAT TSV`, checkoutID)
	fields := strings.Split(strings.TrimSpace(chQuery(t, query)), "\t")
	if len(fields) != 3 {
		t.Fatalf("CheckoutConfirmed aggregate returned %q", strings.Join(fields, "\t"))
	}
	count, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		t.Fatalf("CheckoutConfirmed count: %v", err)
	}
	unique, err = strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		t.Fatalf("CheckoutConfirmed unique count: %v", err)
	}
	amount, err = strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		t.Fatalf("CheckoutConfirmed amount: %v", err)
	}
	return count, unique, amount
}

func commerceFactAggregate(t *testing.T, factType string, checkoutID int64,
	amountField string) (count, unique, amount int64) {
	t.Helper()
	query := fmt.Sprintf(`SELECT count(), uniqExact(event_id),
if(count() = 0, 0, max(JSONExtractInt(payload, '%s')))
FROM analytics.raw_fact FINAL
WHERE type = '%s' AND JSONExtractInt(payload, 'checkout_id') = %d
FORMAT TSV`, amountField, factType, checkoutID)
	fields := strings.Split(strings.TrimSpace(chQuery(t, query)), "\t")
	if len(fields) != 3 {
		t.Fatalf("%s aggregate returned %q", factType, strings.Join(fields, "\t"))
	}
	count, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		t.Fatalf("%s count: %v", factType, err)
	}
	unique, err = strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		t.Fatalf("%s unique count: %v", factType, err)
	}
	amount, err = strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		t.Fatalf("%s amount: %v", factType, err)
	}
	return count, unique, amount
}

// commerceFactFulfillmentAggregate counts FulfillmentCompleted facts for the
// merchant order and sums delivered line quantities. FulfillmentCompleted has
// no checkout_id in its catalogue payload; its envelope business_id and payload
// merchant_order_id are the merchant order.
func commerceFactFulfillmentAggregate(t *testing.T, merchantOrderID int64) (count, unique, quantity int64) {
	t.Helper()
	query := fmt.Sprintf(`SELECT count(), uniqExact(event_id),
if(count() = 0, 0, sum(arraySum(arrayMap(x -> JSONExtractInt(x, 'quantity'), JSONExtractArrayRaw(payload, 'delivered_lines')))))
FROM analytics.raw_fact FINAL
WHERE type = 'FulfillmentCompleted' AND JSONExtractInt(payload, 'merchant_order_id') = %d
FORMAT TSV`, merchantOrderID)
	fields := strings.Split(strings.TrimSpace(chQuery(t, query)), "\t")
	if len(fields) != 3 {
		t.Fatalf("FulfillmentCompleted aggregate returned %q", strings.Join(fields, "\t"))
	}
	count, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		t.Fatalf("FulfillmentCompleted count: %v", err)
	}
	unique, err = strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		t.Fatalf("FulfillmentCompleted unique count: %v", err)
	}
	quantity, err = strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		t.Fatalf("FulfillmentCompleted quantity: %v", err)
	}
	return count, unique, quantity
}

func assertCommerceFactCohort(t *testing.T, factType string, count, unique, wantCount, amount, wantAmount int64) {
	t.Helper()
	if count != wantCount {
		t.Errorf("%s facts = %d, authority = %d", factType, count, wantCount)
	}
	if unique != count {
		t.Errorf("%s duplicate event ids: rows=%d unique=%d", factType, count, unique)
	}
	if amount != wantAmount {
		t.Errorf("%s amount = %d, authority = %d", factType, amount, wantAmount)
	}
}

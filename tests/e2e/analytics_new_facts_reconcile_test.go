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

// TestCouponReleaseFactReconcileWithMySQL drives a coupon lock and an unpaid
// order cancellation through the Java API, then compares CouponReleased in
// ClickHouse with the coupon authority in MySQL.
func TestCouponReleaseFactReconcileWithMySQL(t *testing.T) {
	base := strings.TrimRight(os.Getenv("MARKET_E2E_JAVA_BASE_URL"), "/")
	commerceDSN := os.Getenv("MARKET_E2E_MYSQL_DSN")
	if base == "" || commerceDSN == "" ||
		os.Getenv("CLICKHOUSE_URL") == "" || os.Getenv("CLICKHOUSE_USER") == "" {
		t.Skip("Java, commerce MySQL and ClickHouse are required")
	}
	client := &http.Client{Timeout: 20 * time.Second}
	token := os.Getenv("MARKET_E2E_JAVA_TOKEN")
	if token == "" {
		token = javaTokenFor(t)
	}
	db, err := sql.Open("mysql", commerceDSN)
	if err != nil {
		t.Fatalf("open commerce MySQL: %v", err)
	}
	defer db.Close()
	run := strconv.FormatInt(time.Now().UnixNano(), 10)

	templateName := "analytics-release-" + run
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
		map[string]any{"operationId": "analytics-release-claim-" + run}, token)
	if claimResp.StatusCode != http.StatusCreated {
		t.Fatalf("claim coupon: got %d, body %s", claimResp.StatusCode, readBody(claimResp))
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

	product := seedParityOffer(t)
	cartResp := post(t, client, base+"/api/cart/lines", map[string]any{
		"skuId": product.SkuID, "productId": product.ProductID,
		"shopId": product.ShopID, "quantity": 1, "operationId": "analytics-release-add-" + run,
	}, token)
	if cartResp.StatusCode != http.StatusOK {
		t.Fatalf("cart add: got %d, body %s", cartResp.StatusCode, readBody(cartResp))
	}
	readBody(cartResp)
	previewResp := post(t, client, base+"/api/checkout/preview",
		map[string]any{"couponIds": []int64{claimed.CouponID}}, token)
	if previewResp.StatusCode != http.StatusOK {
		t.Fatalf("preview: got %d, body %s", previewResp.StatusCode, readBody(previewResp))
	}
	var preview struct {
		PreviewID int64  `json:"previewId"`
		Hash      string `json:"hash"`
	}
	if err := json.NewDecoder(previewResp.Body).Decode(&preview); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	previewResp.Body.Close()
	confirmResp := post(t, client, base+"/api/checkout/confirm", map[string]any{
		"previewId": preview.PreviewID, "previewHash": preview.Hash,
		"operationId": "analytics-release-confirm-" + run,
	}, token)
	if confirmResp.StatusCode != http.StatusCreated {
		t.Fatalf("confirm: got %d, body %s", confirmResp.StatusCode, readBody(confirmResp))
	}
	var order struct {
		OrderID int64 `json:"orderId"`
	}
	if err := json.NewDecoder(confirmResp.Body).Decode(&order); err != nil {
		t.Fatalf("decode confirm: %v", err)
	}
	confirmResp.Body.Close()

	var status string
	if err := db.QueryRow(`SELECT status FROM coupon_instance WHERE id = ?`,
		claimed.CouponID).Scan(&status); err != nil {
		t.Fatalf("read locked coupon: %v", err)
	}
	if status != "LOCKED" {
		t.Fatalf("coupon %d status = %s after checkout, want LOCKED", claimed.CouponID, status)
	}

	cancelResp := post(t, client,
		fmt.Sprintf("%s/api/orders/%d/cancel", base, order.OrderID), nil, token)
	if cancelResp.StatusCode != http.StatusOK {
		t.Fatalf("cancel: got %d, body %s", cancelResp.StatusCode, readBody(cancelResp))
	}
	readBody(cancelResp)

	var checkoutID sql.NullInt64
	if err := db.QueryRow(`SELECT status, checkout_id FROM coupon_instance WHERE id = ?`,
		claimed.CouponID).Scan(&status, &checkoutID); err != nil {
		t.Fatalf("read released coupon: %v", err)
	}
	if status != "AVAILABLE" || checkoutID.Valid {
		t.Fatalf("coupon %d status=%s checkout_id=%v after cancel, want AVAILABLE/null",
			claimed.CouponID, status, checkoutID)
	}

	sel := fmt.Sprintf(`SELECT count(), uniqExact(event_id),
if(count() = 0, '', max(JSONExtractString(payload, 'released_status')))
FROM analytics.raw_fact FINAL
WHERE type = 'CouponReleased'
  AND JSONExtractString(payload, 'coupon_instance_id') = '%d'
  AND JSONExtractString(payload, 'checkout_id') = '%d'
FORMAT TSV`, claimed.CouponID, order.OrderID)
	deadline := time.Now().Add(90 * time.Second)
	var count, unique int64
	var released string
	for time.Now().Before(deadline) {
		fields := strings.Split(strings.TrimSpace(chQuery(t, sel)), "\t")
		if len(fields) == 3 {
			count, _ = strconv.ParseInt(fields[0], 10, 64)
			unique, _ = strconv.ParseInt(fields[1], 10, 64)
			released = fields[2]
			if count == 1 {
				break
			}
		}
		time.Sleep(2 * time.Second)
	}
	if count != 1 || unique != 1 || released != "AVAILABLE" {
		t.Fatalf("CouponReleased rows=%d unique=%d status=%q, want 1/1/AVAILABLE",
			count, unique, released)
	}
	t.Logf("reconciled coupon release=%d status=%s for coupon %d checkout %d",
		count, released, claimed.CouponID, order.OrderID)
}

// TestConversationFactsReconcileWithMySQL creates and opens a conversation
// through the Edge API and sends one metadata-only ConversationMessageSent
// observation through behavior-collector, then reconciles both paths with
// MySQL and ClickHouse.
func TestConversationFactsReconcileWithMySQL(t *testing.T) {
	edgeBase := strings.TrimRight(os.Getenv("MARKET_E2E_EDGE_BASE_URL"), "/")
	collectorBase := strings.TrimRight(os.Getenv("MARKET_E2E_BEHAVIOR_COLLECTOR_URL"), "/")
	commerceDSN := os.Getenv("MARKET_E2E_MYSQL_DSN")
	if edgeBase == "" || collectorBase == "" || commerceDSN == "" ||
		os.Getenv("CLICKHOUSE_URL") == "" || os.Getenv("CLICKHOUSE_USER") == "" {
		t.Skip("Edge, behavior-collector, commerce MySQL and ClickHouse are required")
	}
	client := &http.Client{Timeout: 20 * time.Second}
	token := os.Getenv("MARKET_E2E_JAVA_TOKEN")
	if token == "" {
		token = javaTokenFor(t)
	}
	subject := jwtSubject(t, token)
	db, err := sql.Open("mysql", commerceDSN)
	if err != nil {
		t.Fatalf("open commerce MySQL: %v", err)
	}
	defer db.Close()
	run := strconv.FormatInt(time.Now().UnixNano(), 10)
	product := seedParityOffer(t)

	createResp := post(t, client, edgeBase+"/api/conversations", map[string]any{
		"contextKind": "PRODUCT", "contextRef": product.ProductID,
		"shopId": product.ShopID, "operationId": "analytics-conv-" + run,
	}, token)
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create conversation: got %d, body %s",
			createResp.StatusCode, readBody(createResp))
	}
	var created struct {
		ConversationID int64  `json:"conversationId"`
		Status         string `json:"status"`
		Version        int64  `json:"version"`
	}
	if err := json.NewDecoder(createResp.Body).Decode(&created); err != nil {
		t.Fatalf("decode conversation: %v", err)
	}
	createResp.Body.Close()
	if created.ConversationID == 0 || created.Status != "DRAFT" || created.Version != 1 {
		t.Fatalf("created conversation = %+v", created)
	}
	openResp := post(t, client,
		fmt.Sprintf("%s/api/conversations/%d/open", edgeBase, created.ConversationID),
		map[string]any{"expectedVersion": 1}, token)
	if openResp.StatusCode != http.StatusOK {
		t.Fatalf("open conversation: got %d, body %s",
			openResp.StatusCode, readBody(openResp))
	}
	var opened struct {
		Status  string `json:"status"`
		Version int64  `json:"version"`
	}
	if err := json.NewDecoder(openResp.Body).Decode(&opened); err != nil {
		t.Fatalf("decode opened conversation: %v", err)
	}
	openResp.Body.Close()
	if opened.Status != "ACTIVE" {
		t.Fatalf("opened conversation status = %s, want ACTIVE", opened.Status)
	}

	var status string
	var version, shopID int64
	if err := db.QueryRow(`SELECT status, version, shop_id FROM conversation WHERE id = ?`,
		created.ConversationID).Scan(&status, &version, &shopID); err != nil {
		t.Fatalf("read conversation authority: %v", err)
	}
	if status != "ACTIVE" || version != 2 || shopID != product.ShopID {
		t.Fatalf("conversation authority status=%s version=%d shop=%d",
			status, version, shopID)
	}

	conversationKey := strconv.FormatInt(created.ConversationID, 10)
	for _, fact := range []struct {
		eventType string
		field     string
		want      string
	}{
		{"ConversationDraftCreated", "shop_id", strconv.FormatInt(product.ShopID, 10)},
		{"ConversationInitiated", "shop_id", strconv.FormatInt(product.ShopID, 10)},
		{"ConversationInitiated", "buyer_subject_id", subject},
	} {
		count, unique, value := waitForRawFactField(t, "raw_fact", fact.eventType,
			"conversation_id", conversationKey, fact.field)
		if count != 1 || unique != 1 || value != fact.want {
			t.Fatalf("%s %s rows=%d unique=%d value=%q, want 1/1/%q",
				fact.eventType, fact.field, count, unique, value, fact.want)
		}
	}

	observationID := "msg-obs-" + run
	envelope := map[string]any{
		"event_id":          "ConversationMessageSent:" + observationID,
		"business_id":       observationID,
		"idempotency_key":   observationID,
		"domain_owner":      "commerce/messaging",
		"kind":              "behavior",
		"type":              "ConversationMessageSent",
		"version":           "v1",
		"occurred_at":       time.Now().UTC().Format(time.RFC3339),
		"producer":          "behavior-collector",
		"aggregate_id":      conversationKey,
		"aggregate_version": "1",
		"payload": map[string]any{
			"message_observation_id": observationID,
			"conversation_id":        conversationKey,
			"actor_key":              "client-supplied",
			"consent":                true,
			"bot":                    false,
		},
	}
	collectResp := post(t, client, collectorBase+"/v1/events:batch",
		map[string]any{"events": []any{envelope}}, token)
	if collectResp.StatusCode != http.StatusOK && collectResp.StatusCode != http.StatusAccepted {
		t.Fatalf("collect message observation: got %d, body %s",
			collectResp.StatusCode, readBody(collectResp))
	}
	var accepted struct {
		Accepted int `json:"accepted"`
		Buffered int `json:"buffered"`
	}
	if err := json.NewDecoder(collectResp.Body).Decode(&accepted); err != nil {
		t.Fatalf("decode collector response: %v", err)
	}
	collectResp.Body.Close()
	if accepted.Accepted != 1 && accepted.Buffered != 1 {
		t.Fatalf("collector accepted=%d buffered=%d, want one accepted or buffered event",
			accepted.Accepted, accepted.Buffered)
	}

	count, unique, value := waitForRawFactField(t, "raw_behavior", "ConversationMessageSent",
		"message_observation_id", observationID, "conversation_id")
	if count != 1 || unique != 1 || value != conversationKey {
		t.Fatalf("ConversationMessageSent rows=%d unique=%d conversation=%q, want 1/1/%q",
			count, unique, value, conversationKey)
	}
	t.Logf("reconciled conversation=%s draft=1 initiated=1 messageSent=1",
		conversationKey)
}

// waitForRawFactField polls one ClickHouse raw table until the fact keyed by
// idField exists, returning its count, unique event ids and max field value.
func waitForRawFactField(t *testing.T, table, factType, idField, idValue,
	field string) (count, unique int64, value string) {
	t.Helper()
	safeValue := strings.ReplaceAll(idValue, "'", "''")
	query := fmt.Sprintf(`SELECT count(), uniqExact(event_id),
if(count() = 0, '', max(JSONExtractString(payload, '%s')))
FROM analytics.%s FINAL
WHERE type = '%s' AND JSONExtractString(payload, '%s') = '%s'
FORMAT TSV`, field, table, factType, idField, safeValue)
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		fields := strings.Split(strings.TrimSpace(chQuery(t, query)), "\t")
		if len(fields) == 3 {
			count, _ = strconv.ParseInt(fields[0], 10, 64)
			unique, _ = strconv.ParseInt(fields[1], 10, 64)
			value = fields[2]
			if count > 0 {
				return count, unique, value
			}
		}
		time.Sleep(2 * time.Second)
	}
	return count, unique, value
}

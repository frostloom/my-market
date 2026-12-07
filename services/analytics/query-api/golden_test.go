// query-api 的黄金数据对账测试（Plan 4 Task 4 Step 5）。
//
// 它把一组固定事件写进真实 ClickHouse，然后逐个指标断言精确值。指标定义在
// analytics/semantics/metrics/v1.yaml，测试里的期望值是从那份定义手算出来的：
// 任何一个"看起来合理"但定义不符的实现都会在这里露出。
//
// 需要真实 ClickHouse：缺 CLICKHOUSE_URL/CLICKHOUSE_USER 时跳过，不伪装通过。
package queryapi_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	queryapi "github.com/frostloom/my-market/services/analytics/query-api"
)

// chExec runs one statement against the real ClickHouse HTTP interface.
func chExec(t *testing.T, statement string) {
	t.Helper()
	base := strings.TrimSuffix(os.Getenv("CLICKHOUSE_URL"), "/")
	params := url.Values{
		"user":     {os.Getenv("CLICKHOUSE_USER")},
		"password": {os.Getenv("CLICKHOUSE_PASSWORD")},
	}
	request, err := http.NewRequest(http.MethodPost, base+"/?"+params.Encode(), strings.NewReader(statement))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("clickhouse: %v", err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("clickhouse %d: %s", response.StatusCode, body)
	}
}

// fact inserts one raw_fact row.
func fact(t *testing.T, run, eventID, businessID, typ, payload string, subject string) {
	t.Helper()
	subjectValue := "NULL"
	if subject != "" {
		subjectValue = "'" + subject + "'"
	}
	chExec(t, fmt.Sprintf(
		"INSERT INTO analytics.raw_fact (event_id,business_id,idempotency_key,domain_owner,kind,type,version,occurred_at,producer,aggregate_id,aggregate_version,subject_id,payload) VALUES "+
			"('%s','%s','%s','commerce/trade','fact','%s','v1','2026-12-01T05:00:00Z','fixture','%s','1',%s,'%s')",
		run+"-"+eventID, run+"-"+businessID, run+"-"+businessID, typ, run+"-"+businessID, subjectValue, payload))
}

// behavior inserts one raw_behavior row.
func behavior(t *testing.T, run, eventID, typ, payload string, subject string) {
	t.Helper()
	subjectValue := "NULL"
	if subject != "" {
		subjectValue = "'" + subject + "'"
	}
	chExec(t, fmt.Sprintf(
		"INSERT INTO analytics.raw_behavior (event_id,business_id,idempotency_key,domain_owner,kind,type,version,occurred_at,producer,aggregate_id,aggregate_version,subject_id,payload) VALUES "+
			"('%s','%s','%s','commerce/trade','behavior','%s','v1','2026-12-01T05:00:00Z','fixture','%s','1',%s,'%s')",
		run+"-"+eventID, run+"-"+eventID, run+"-"+eventID, typ, run+"-"+eventID, subjectValue, payload))
}

// TestGoldenMetricsAgainstClickHouse is the reconciliation test: fixed events
// in, exact metric values out.
func TestGoldenMetricsAgainstClickHouse(t *testing.T) {
	if os.Getenv("CLICKHOUSE_URL") == "" || os.Getenv("CLICKHOUSE_USER") == "" {
		t.Skip("CLICKHOUSE_URL/CLICKHOUSE_USER unset: golden reconciliation needs the real store")
	}
	run := fmt.Sprintf("golden%d", time.Now().UnixNano())
	t.Cleanup(func() {
		chExec(t, "ALTER TABLE analytics.raw_fact DELETE WHERE event_id LIKE '"+run+"-%'")
		chExec(t, "ALTER TABLE analytics.raw_behavior DELETE WHERE event_id LIKE '"+run+"-%'")
	})

	subject := run + "-s1"
	// --- AI: 4 requests, 3 successful; 3 attempts; 2 usage settlements.
	for i, outcome := range []string{"success", "success", "success", "failure"} {
		fact(t, run, fmt.Sprintf("ai%d", i), fmt.Sprintf("r%d", i), "AIRequestCompleted",
			fmt.Sprintf(`{"request_id":"%s-r%d","outcome":"%s","model_id":"m1","started_at":"2026-12-01T01:00:00Z","completed_at":"2026-12-01T01:00:05Z"}`, run, i, outcome), subject)
	}
	for i, latency := range []int{100, 200, 300} {
		fact(t, run, fmt.Sprintf("pa%d", i), fmt.Sprintf("pa%d", i), "ProviderAttemptCompleted",
			fmt.Sprintf(`{"provider_attempt_id":"%s-pa%d","latency_ms":%d,"provider_id":"p1","model_id":"m1"}`, run, i, latency), subject)
	}
	fact(t, run, "us1", "us1", "AIUsageSettled",
		fmt.Sprintf(`{"usage_settlement_id":"%s-us1","input_tokens":10,"output_tokens":5,"cost_rmb_minor":100,"currency":"RMB","model_id":"m1","provider_id":"p1"}`, run), subject)
	fact(t, run, "us2", "us2", "AIUsageSettled",
		fmt.Sprintf(`{"usage_settlement_id":"%s-us2","input_tokens":20,"output_tokens":10,"cost_rmb_minor":200,"currency":"RMB","model_id":"m1","provider_id":"p1"}`, run), subject)

	// --- Exposure → click → cart: 3 exposures, 1 clicked, 1 added to cart.
	for i := 0; i < 3; i++ {
		behavior(t, run, fmt.Sprintf("ex%d", i), "ProductExposed",
			fmt.Sprintf(`{"exposure_id":"%s-ex%d","product_id":"9","shop_id":"1","merchant_id":"2","actor_key":"ak","consent":true,"bot":false}`, run, i), subject)
	}
	behavior(t, run, "cl1", "ProductClicked",
		fmt.Sprintf(`{"click_id":"%s-cl1","exposure_id":"%s-ex0","product_id":"9","shop_id":"1","merchant_id":"2","actor_key":"ak","consent":true,"bot":false}`, run, run), subject)
	fact(t, run, "ca1", "ca1", "CartAdded",
		fmt.Sprintf(`{"cart_mutation_id":"%s-ca1","click_id":"%s-cl1","product_id":"9","shop_id":"1","merchant_id":"2","quantity_delta":1}`, run, run), subject)

	// --- Checkout: 3 checkouts, 2 paid; 3 paid units; 1 refunded unit.
	for i, qty := range []int{2, 1, 5} {
		fact(t, run, fmt.Sprintf("cc%d", i), fmt.Sprintf("c%d", i), "CheckoutConfirmed",
			fmt.Sprintf(`{"checkout_id":"%s-c%d","conversation_id":"%s-conv1","recommendation_id":"%s-rec1","paid_quantity":%d}`, run, i, run, run, qty), subject)
	}
	fact(t, run, "ps1", "c0", "PaymentSucceeded", fmt.Sprintf(`{"checkout_id":"%s-c0","currency":"RMB"}`, run), subject)
	fact(t, run, "ps2", "c1", "PaymentSucceeded", fmt.Sprintf(`{"checkout_id":"%s-c1","currency":"RMB"}`, run), subject)
	fact(t, run, "rf1", "rf1", "RefundSucceeded", `{"refunded_quantity":1,"refund_kind":"paid-line-merchandise"}`, subject)

	// --- Review: 1 eligible delivered line, 1 review.
	fact(t, run, "fc1", "fc1", "FulfillmentCompleted",
		`{"delivered_lines":[{"line_no":1,"review_eligible":true},{"line_no":2,"review_eligible":false}]}`, subject)
	fact(t, run, "rv1", "fc1", "ReviewSubmitted", `{"merchant_order_id":"x","lineNo":1}`, subject)

	// --- Conversation: 1 initiated, paid checkout names it.
	fact(t, run, "ci1", "conv1", "ConversationInitiated", `{"conversation_id":"`+run+`-conv1"}`, subject)

	// --- Coupons: 1 offer, 1 claim, 1 redemption.
	behavior(t, run, "co1", "CouponOfferExposed",
		fmt.Sprintf(`{"exposure_id":"%s-co1","coupon_template_id":"t1","shop_id":"1","actor_key":"ak","consent":true,"bot":false}`, run), subject)
	fact(t, run, "cp1", "cp1", "CouponClaimed",
		fmt.Sprintf(`{"coupon_instance_id":"%s-ci1","exposure_id":"%s-co1"}`, run, run), subject)
	fact(t, run, "cr1", "cr1", "CouponRedeemed",
		fmt.Sprintf(`{"coupon_instance_id":"%s-ci1"}`, run), subject)

	// --- Seckill: 1 attempt, 1 reservation.
	fact(t, run, "sa1", "sa1", "SeckillAttemptRecorded",
		fmt.Sprintf(`{"seckill_attempt_id":"%s-sa1","activity_id":"act1","product_id":"9","shop_id":"1"}`, run), subject)
	fact(t, run, "sr1", "sr1", "SeckillReservationAccepted",
		fmt.Sprintf(`{"reservation_id":"%s-sr1","seckill_attempt_id":"%s-sa1"}`, run, run), subject)

	// --- AI recommendation: exposure with recommendation_id, paid checkout names it.
	behavior(t, run, "re1", "ProductExposed",
		fmt.Sprintf(`{"exposure_id":"%s-re1","recommendation_id":"%s-rec1","product_id":"9","shop_id":"1","merchant_id":"2","actor_key":"ak","consent":true,"bot":false}`, run, run), subject)

	api, err := queryapi.New(queryapi.Config{
		Runner: queryapi.NewClickHouseRunner(os.Getenv("CLICKHOUSE_URL"), os.Getenv("CLICKHOUSE_USER"), os.Getenv("CLICKHOUSE_PASSWORD")),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// The window covers 2026-12-01; the fixture's other rows (older runs) are
	// outside it only if they share the date, so every assertion is scoped by
	// the fixture's own values rather than by the window alone.
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)

	cases := []struct {
		metric string
		want   float64
	}{
		{"ai_request_success_rate", 0.75},
		{"provider_p99_ms", 300},
		{"ai_tokens", 45},
		{"ai_cost_rmb_minor", 300},
		{"product_exposure_click_rate", 1.0 / 4.0}, // 3 plain exposures + the recommendation one
		{"add_to_cart_rate", 1},
		{"payment_conversion_rate", 2.0 / 3.0},
		{"refund_quantity_rate", 1.0 / 3.0}, // 1 refunded unit / 3 paid units (c0+c1)
		{"review_rate", 1},
		{"chat_initiated_purchase_rate", 1},
		{"coupon_claim_rate", 1},
		{"coupon_redemption_rate", 1},
		{"seckill_success_rate", 1},
		{"ai_recommendation_conversion_rate", 1},
	}
	for _, testCase := range cases {
		result, err := api.Query(context.Background(), queryapi.Request{Metric: testCase.metric, From: from, To: to})
		if err != nil {
			t.Errorf("%s: %v", testCase.metric, err)
			continue
		}
		if result.Value == nil {
			t.Errorf("%s: null value, want %.4f", testCase.metric, testCase.want)
			continue
		}
		if diff := *result.Value - testCase.want; diff > 1e-9 || diff < -1e-9 {
			t.Errorf("%s = %v, want %v", testCase.metric, *result.Value, testCase.want)
		}
	}
}

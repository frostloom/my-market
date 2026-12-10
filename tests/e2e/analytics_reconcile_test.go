// ClickHouse ↔ MySQL 实时对账（Plan 4 Task 4 Step 5）。
//
// 为什么需要它：`golden_test.go` 把"查询语义"钉在固定 fixture 上——它证明
// 指标定义算得对，但那些行是测试自己写进 ClickHouse 的，所以它永远看不到
// 真实生产者写的是什么。本测试走真实链路：
//
//	Go mall-seckill --HTTP buy--> Kafka `seckill.orders`
//	     --Kafka Connect Sink--> ClickHouse `analytics.raw_seckill`
//
// 然后拿 ClickHouse 的每一条真实事实去 MySQL 权威表 `market.seckill_orders`
// 对账。MySQL 是权威：一条 ClickHouse 事实若在 MySQL 里没有对应的 voucher，
// 就是凭空多出来的；一条 MySQL 预占若在 ClickHouse 里缺事实，就是丢失的。
//
// 这条测试同时是那个线上缺陷的回归：`seckill.orders` 的 payload 是冻结的
// `ReservationEventV2`，没有 `occurred_at`。当 Sink 把它路由到 `raw_fact`
// 时，第一条真实记录就让任务永久 FAILED（CANNOT_PARSE_DATETIME），事实一条
// 也到不了。`raw_seckill` 表按冻结 payload 建列，修复后才可能有数据。
//
// 需要真实栈：Kafka、Kafka Connect、ClickHouse、MySQL、BFF 与一个可登录的
// 门户账号。缺任何一项即跳过，不伪装通过。
//
//	go test -tags e2e_analytics ./tests/e2e/... -run TestSeckillFactsReconcileWithMySQL -v
//
// 环境：
//
//	MARKET_E2E_BASE_URL      BFF（bff 的 seckill 路由在 /api/v1/seckill）
//	MARKET_E2E_COOKIE        bff 会话令牌（agw_user 的值），或由下面三项现取
//	MARKET_E2E_GATEWAY_URL   门户网关，默认 http://127.0.0.1:18080
//	MARKET_E2E_USERNAME / MARKET_E2E_PASSWORD  门户账号（密码 grant）
//	MARKET_E2E_MYSQL_DSN     market 库，例如 root:root@tcp(127.0.0.1:3307)/market
//	MARKET_E2E_MYSQL_AUTHORITY_DSN  同上的权威连接（默认复用上一条）
//	CLICKHOUSE_URL / CLICKHOUSE_USER / CLICKHOUSE_PASSWORD
//	MARKET_E2E_ACTIVITY_ID   已 warmup 的秒杀活动 id（buy 需要它）
//	MARKET_E2E_RECONCILE_LOOKBACK  只对账最近 N 分钟的活动，默认 1440（24 小时）
package e2e

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

// chQuery runs one SELECT against ClickHouse's HTTP interface and returns TSV.
func chQuery(t *testing.T, query string) string {
	t.Helper()
	base := strings.TrimSuffix(os.Getenv("CLICKHOUSE_URL"), "/")
	params := url.Values{
		"user":     {os.Getenv("CLICKHOUSE_USER")},
		"password": {os.Getenv("CLICKHOUSE_PASSWORD")},
	}
	request, err := http.NewRequest(http.MethodPost, base+"/?"+params.Encode(), strings.NewReader(query))
	if err != nil {
		t.Fatalf("clickhouse request: %v", err)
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
	return strings.TrimSpace(string(body))
}

// portalToken returns a bff session token. It is the value of the portal's
// agw_user cookie, which the bff accepts as a bearer credential.
func portalToken(t *testing.T) string {
	t.Helper()
	if token := os.Getenv("MARKET_E2E_COOKIE"); token != "" {
		return token
	}
	gateway := os.Getenv("MARKET_E2E_GATEWAY_URL")
	if gateway == "" {
		gateway = "http://127.0.0.1:18080"
	}
	username, password := os.Getenv("MARKET_E2E_USERNAME"), os.Getenv("MARKET_E2E_PASSWORD")
	if username == "" || password == "" {
		return ""
	}
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	response, err := http.Post(gateway+"/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("portal login: %v", err)
	}
	defer response.Body.Close()
	for _, cookie := range response.Cookies() {
		if cookie.Name == "agw_user" && cookie.Value != "" {
			return cookie.Value
		}
	}
	t.Fatalf("portal login returned no agw_user cookie (HTTP %d)", response.StatusCode)
	return ""
}

// TestSeckillFactsReconcileWithMySQL is the live reconciliation.
//
// It reserves one unit through the real HTTP API, waits for the fact to reach
// ClickHouse through the real sink, then reconciles every ClickHouse fact for
// that activity against MySQL's authority. A fact with no MySQL voucher is a
// phantom; a MySQL voucher with no fact is a loss.
func TestSeckillFactsReconcileWithMySQL(t *testing.T) {
	base := strings.TrimRight(os.Getenv("MARKET_E2E_BASE_URL"), "/")
	dsn := os.Getenv("MARKET_E2E_MYSQL_DSN")
	if authority := os.Getenv("MARKET_E2E_MYSQL_AUTHORITY_DSN"); authority != "" {
		dsn = authority
	}
	activityID := os.Getenv("MARKET_E2E_ACTIVITY_ID")
	if base == "" || dsn == "" || activityID == "" ||
		os.Getenv("CLICKHOUSE_URL") == "" || os.Getenv("CLICKHOUSE_USER") == "" {
		t.Skip("MARKET_E2E_BASE_URL, MARKET_E2E_MYSQL_DSN, MARKET_E2E_ACTIVITY_ID and CLICKHOUSE_* are required")
	}
	token := portalToken(t)
	if token == "" {
		t.Skip("no portal session: set MARKET_E2E_COOKIE or MARKET_E2E_USERNAME/MARKET_E2E_PASSWORD")
	}
	client := &http.Client{Timeout: 20 * time.Second}

	// Reserve one unit through the real API. A 202 carries the voucher the
	// producer minted; anything else means there is no fact to reconcile and
	// the test would prove nothing.
	buy, err := http.NewRequest(http.MethodPost, base+"/api/v1/seckill/"+activityID+"/buy?tenant_id=1", nil)
	if err != nil {
		t.Fatalf("buy request: %v", err)
	}
	buy.Header.Set("Authorization", "Bearer "+token)
	response, err := client.Do(buy)
	if err != nil {
		t.Fatalf("buy: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	var accepted struct {
		Voucher string `json:"voucher"`
	}
	switch {
	case response.StatusCode == http.StatusAccepted:
		if err := json.Unmarshal(body, &accepted); err != nil || accepted.Voucher == "" {
			t.Fatalf("buy returned no voucher: %s", body)
		}
		t.Logf("reserved voucher %s", accepted.Voucher)
	case response.StatusCode == http.StatusConflict && strings.Contains(string(body), "MALL_40003"):
		// This buyer already holds a reservation for the activity. That is the
		// duplicate guard working, not a failure: reconcile the buyer's existing
		// voucher instead, so a second run proves the same thing about a fact
		// that is already in the cohort.
		var reserved struct {
			Voucher string `json:"voucher"`
		}
		lookup, err := http.NewRequest(http.MethodGet,
			base+"/api/v1/seckill/"+activityID+"/reservation", nil)
		if err != nil {
			t.Fatalf("reservation request: %v", err)
		}
		lookup.Header.Set("Authorization", "Bearer "+token)
		looked, err := client.Do(lookup)
		if err != nil {
			t.Fatalf("reservation lookup: %v", err)
		}
		raw, _ := io.ReadAll(looked.Body)
		looked.Body.Close()
		if looked.StatusCode != http.StatusOK || json.Unmarshal(raw, &reserved) != nil || reserved.Voucher == "" {
			t.Fatalf("the buyer is a duplicate but no reservation is readable: %d %s", looked.StatusCode, raw)
		}
		accepted.Voucher = reserved.Voucher
		t.Logf("reusing the buyer's existing reservation %s", accepted.Voucher)
	default:
		t.Fatalf("buy answered %d: %s", response.StatusCode, body)
	}

	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("mysql: %v", err)
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		t.Fatalf("mysql ping: %v", err)
	}

	// The sink is asynchronous. Poll until the fact for this voucher appears,
	// then reconcile the whole activity cohort, not just this one row: a single
	// matching row would not show a phantom or a loss. One window for both
	// sides: the ClickHouse cohort is bounded by the sink's
	// partition date, so the MySQL cohort is bounded by the same instant rather
	// than by a calendar day. A `today()` bound would include yesterday's
	// history on the fact side while the authority side was read as "all time"
	// — two different cohorts, reconciled as if they were one.
	lookback := 24 * time.Hour
	if raw := os.Getenv("MARKET_E2E_RECONCILE_LOOKBACK"); raw != "" {
		minutes, err := strconv.Atoi(raw)
		if err != nil || minutes <= 0 {
			t.Fatalf("MARKET_E2E_RECONCILE_LOOKBACK is not a positive number of minutes: %q", raw)
		}
		lookback = time.Duration(minutes) * time.Minute
	}
	since := time.Now().Add(-lookback).UTC()

	deadline := time.Now().Add(90 * time.Second)
	var clickhouseFacts []string
	for time.Now().Before(deadline) {
		clickhouseFacts = strings.Split(strings.TrimSpace(chQuery(t,
			"SELECT voucher FROM analytics.raw_seckill FINAL WHERE activity_id = "+activityID+
				" AND created_ms >= "+strconv.FormatInt(since.UnixMilli(), 10)+" ORDER BY voucher FORMAT TSV")), "\n")
		if contains(clickhouseFacts, accepted.Voucher) {
			break
		}
		time.Sleep(3 * time.Second)
	}
	if !contains(clickhouseFacts, accepted.Voucher) {
		t.Fatalf("the reserved voucher never reached ClickHouse: the sink is not delivering facts for activity %s", activityID)
	}

	// The authority query must use the same cohort the fact query used: the
	// same instant, not "all time", or every historical voucher of the
	// activity reads as a loss.
	rows, err := db.Query(
		"SELECT voucher_no FROM market.seckill_orders WHERE activity_id = ? AND created_at >= ?",
		activityID, since.UTC())
	if err != nil {
		t.Fatalf("mysql authority: %v", err)
	}
	defer rows.Close()
	authority := map[string]bool{}
	for rows.Next() {
		var voucher string
		if err := rows.Scan(&voucher); err != nil {
			t.Fatalf("scan: %v", err)
		}
		authority[voucher] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("mysql rows: %v", err)
	}

	facts := map[string]bool{}
	for _, voucher := range clickhouseFacts {
		if voucher != "" {
			facts[voucher] = true
		}
	}
	var phantoms, losses []string
	for voucher := range facts {
		if !authority[voucher] {
			phantoms = append(phantoms, voucher)
		}
	}
	for voucher := range authority {
		if !facts[voucher] {
			losses = append(losses, voucher)
		}
	}
	if len(phantoms) > 0 {
		t.Errorf("ClickHouse has %d fact(s) MySQL does not: %v", len(phantoms), phantoms)
	}
	if len(losses) > 0 {
		t.Errorf("MySQL has %d voucher(s) ClickHouse never received: %v", len(losses), losses)
	}
	t.Logf("reconciled %d ClickHouse fact(s) against %d MySQL voucher(s) for activity %s",
		len(facts), len(authority), activityID)

	// A fact whose amount disagrees with the authority is a different defect
	// from a missing one; assert the price the producer sent is the price the
	// activity charged.
	var priceCent int64
	if err := db.QueryRow("SELECT seckill_price_cent FROM market.seckill_activities WHERE id = ?", activityID).Scan(&priceCent); err != nil {
		t.Fatalf("activity price: %v", err)
	}
	clickhousePrice := strings.TrimSpace(chQuery(t,
		"SELECT toString(price_cent) FROM analytics.raw_seckill FINAL WHERE voucher = '"+accepted.Voucher+"' LIMIT 1"))
	if clickhousePrice != strconv.FormatInt(priceCent, 10) {
		t.Errorf("the fact's price %s disagrees with the activity's %d", clickhousePrice, priceCent)
	}
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if strings.TrimSpace(item) == want {
			return true
		}
	}
	return false
}

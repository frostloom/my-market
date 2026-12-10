// Package queryapi 在已批准指标目录上提供只读查询。
//
// 它不接受任意 SQL。客户端只能按指标名、时间范围、声明过的维度查询；SQL 由
// 目录里的定义生成，请求里的文本永远不进入语句。原因是分析 API 面向运营和
// 前端，一旦接受自由 SQL，它就成了一个连到整个分析库的远程执行口。
//
// 指标的数值语义来自 analytics/semantics/metrics/v1.yaml：本包的目录是它的
// 可执行形式，两者必须一一对应（TestCatalogCoversEveryReviewedMetric）。
package queryapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

var (
	ErrUnknownMetric    = errors.New("query api: the metric is not in the approved catalogue")
	ErrUnknownDimension = errors.New("query api: the dimension is not declared for this metric")
	ErrInvalidRange     = errors.New("query api: the window must be a non-empty range")
	// ErrDimensionsNotSupported is returned for a dimensioned query this release
	// cannot group.
	//
	// Dimensions are validated against the catalogue, but each metric's SQL
	// projects its own columns, so grouping needs a per-metric projection that
	// does not exist yet. Answering with one ungrouped scalar labelled with the
	// dimension names would be a lie the console renders as a one-bar chart; a
	// named refusal is the honest answer until grouping is implemented.
	ErrDimensionsNotSupported = errors.New("query api: dimensioned queries are not implemented in this release")
)

// Runner executes one SQL statement and returns rows of strings.
//
// It is an interface so the catalogue logic is tested without ClickHouse, and
// so the deployment can decide the client (HTTP or native).
type Runner interface {
	Query(ctx context.Context, sql string) ([][]string, error)
}

// Config wires the API.
type Config struct {
	Runner Runner
}

// API answers approved metric queries.
type API struct {
	runner Runner
}

// New builds the API. It fails closed without a runner: an API with nowhere to
// query would otherwise answer every request with an error at request time.
func New(cfg Config) (*API, error) {
	if cfg.Runner == nil {
		return nil, errors.New("query api: a runner is required")
	}
	return &API{runner: cfg.Runner}, nil
}

// Request is one approved query. Metric is a key, never a fragment.
type Request struct {
	Metric     string
	From, To   time.Time
	Dimensions []string
}

// Result is the answer, with the window it measured.
//
// Value is a pointer so an empty cohort can be null rather than zero: zero
// says "nobody converted", null says "nobody was measured".
type Result struct {
	Metric     string   `json:"metric"`
	Kind       string   `json:"kind"`
	From       string   `json:"from"`
	To         string   `json:"to"`
	Value      *float64 `json:"value"`
	Dimensions []string `json:"dimensions,omitempty"`
}

// Definition is one metric's executable form.
//
// Query returns the statement for a window; the SQL is authored here, in code,
// never built from a request. An empty denominator means the metric is a sum,
// not a rate.
type Definition struct {
	Name       string
	Kind       string // "rate" or "sum"
	Dimensions []string
	Query      func(window string) string
}

func (d Definition) hasDimension(name string) bool {
	for _, dimension := range d.Dimensions {
		if dimension == name {
			return true
		}
	}
	return false
}

// catalogue is the executable form of analytics/semantics/metrics/v1.yaml.
//
// Every statement reads the raw tables through FINAL, so a Kafka replay does
// not change a count (see analytics/clickhouse/migrations/0002_projections.sql).
// The reviewed dedup key is applied by the ReplacingMergeTree primary key;
// where a metric counts a business anchor, uniqExact repeats it.
//
// A rate is `if(denominator = 0, NULL, numerator / denominator)` — the reviewed
// rules say an empty cohort is null, not zero.
var catalogue = map[string]Definition{
	"ai_request_success_rate": {
		Name: "ai_request_success_rate", Kind: "rate",
		Dimensions: []string{"workspace_id", "subject_id", "session_id", "model_id"},
		Query: func(window string) string {
			return rateSQL(
				"uniqExactIf(JSONExtractString(payload, 'request_id'), JSONExtractString(payload, 'outcome') = 'success')",
				"uniqExact(JSONExtractString(payload, 'request_id'))",
				"analytics.raw_fact FINAL", "type = 'AIRequestCompleted'", window)
		},
	},
	"provider_p99_ms": {
		Name: "provider_p99_ms", Kind: "sum",
		Dimensions: []string{"provider_id", "model_id"},
		Query: func(window string) string {
			return sumSQL("quantileExact(0.99)(JSONExtractFloat(payload, 'latency_ms'))",
				"analytics.raw_fact FINAL", "type = 'ProviderAttemptCompleted'", window)
		},
	},
	"ai_tokens": {
		Name: "ai_tokens", Kind: "sum",
		Dimensions: []string{"workspace_id", "model_id", "provider_id"},
		Query: func(window string) string {
			return sumSQL("sum(JSONExtractInt(payload, 'input_tokens') + JSONExtractInt(payload, 'output_tokens'))",
				"analytics.raw_fact FINAL", "type = 'AIUsageSettled'", window)
		},
	},
	"ai_cost_rmb_minor": {
		Name: "ai_cost_rmb_minor", Kind: "sum",
		Dimensions: []string{"workspace_id", "model_id", "provider_id"},
		Query: func(window string) string {
			return sumSQL("sum(JSONExtractInt(payload, 'cost_rmb_minor'))",
				"analytics.raw_fact FINAL", "type = 'AIUsageSettled'", window)
		},
	},
	"product_exposure_click_rate": {
		Name: "product_exposure_click_rate", Kind: "rate",
		Dimensions: []string{"subject_id", "session_id", "product_id", "merchant_id", "shop_id"},
		Query: func(window string) string {
			// One exposure clicks at most once: the cohort is exposures that
			// have any matching ProductClicked under the same subject.
			return rateOverJoin(
				"uniqExactIf(b.exposure_id, c.click_id != '')",
				"uniqExact(b.exposure_id)",
				behaviorJoin(window, "ProductExposed",
					"JSONExtractString(payload, 'exposure_id')", "exposure_id", "b",
					"ProductClicked",
					"JSONExtractString(payload, 'exposure_id')", "exposure_id",
					"JSONExtractString(payload, 'click_id')", "click_id", "c"))
		},
	},
	"add_to_cart_rate": {
		Name: "add_to_cart_rate", Kind: "rate",
		Dimensions: []string{"subject_id", "session_id", "product_id", "merchant_id", "shop_id"},
		Query: func(window string) string {
			return rateOverJoin(
				"uniqExactIf(cl.click_id, ca.cart_mutation_id != '')",
				"uniqExact(cl.click_id)",
				"(SELECT JSONExtractString(payload, 'click_id') AS click_id, coalesce(subject_id, '') AS subject_id "+
					"FROM analytics.raw_behavior FINAL WHERE type = 'ProductClicked' AND "+window+") cl "+
					"LEFT JOIN (SELECT JSONExtractString(payload, 'click_id') AS click_id, "+
					"JSONExtractString(payload, 'cart_mutation_id') AS cart_mutation_id, coalesce(subject_id, '') AS subject_id "+
					"FROM analytics.raw_fact FINAL WHERE type = 'CartAdded' AND "+window+") ca "+
					"ON cl.click_id = ca.click_id AND cl.subject_id = ca.subject_id")
		},
	},
	"payment_conversion_rate": {
		Name: "payment_conversion_rate", Kind: "rate",
		Dimensions: []string{"subject_id", "merchant_id", "shop_id", "product_id"},
		Query: func(window string) string {
			return rateOverJoin(
				"uniqExactIf(cc.checkout_id, ps.business_id != '')",
				"uniqExact(cc.checkout_id)",
				"(SELECT JSONExtractString(payload, 'checkout_id') AS checkout_id, coalesce(subject_id, '') AS subject_id "+
					"FROM analytics.raw_fact FINAL WHERE type = 'CheckoutConfirmed' AND "+window+") cc "+
					"LEFT JOIN (SELECT business_id, coalesce(subject_id, '') AS subject_id FROM analytics.raw_fact FINAL "+
					"WHERE type = 'PaymentSucceeded' AND "+window+") ps "+
					"ON cc.checkout_id = ps.business_id AND cc.subject_id = ps.subject_id")
		},
	},
	"refund_quantity_rate": {
		Name: "refund_quantity_rate", Kind: "rate",
		Dimensions: []string{"subject_id", "product_id", "merchant_id", "shop_id"},
		Query: func(window string) string {
			// Refunded units over paid units. Both sides come from one windowed
			// UNION, so a refund without its payment still counts in the
			// numerator only through the same cohort boundary.
			// Numerator: refunded units of paid-line merchandise. Denominator:
			// units on checkouts that were actually paid. Both sides are summed
			// separately, so a refund can never multiply the paid cohort (which
			// is what a CROSS JOIN would do), and a checkout that never paid
			// contributes nothing.
			return rateOverJoin(
				"sumIf(units, side = 'refund')",
				"sumIf(units, side = 'paid')",
				"(SELECT 'refund' AS side, JSONExtractInt(payload, 'refunded_quantity') AS units, "+
					"coalesce(subject_id, '') AS subject_id "+
					"FROM analytics.raw_fact FINAL WHERE type = 'RefundSucceeded' AND "+window+" "+
					"UNION ALL "+
					"SELECT 'paid' AS side, JSONExtractInt(cc.payload, 'paid_quantity') AS units, cc.subject_id "+
					"FROM (SELECT payload, coalesce(subject_id, '') AS subject_id, "+
					"JSONExtractString(payload, 'checkout_id') AS checkout_id "+
					"FROM analytics.raw_fact FINAL WHERE type = 'CheckoutConfirmed' AND "+window+") cc "+
					"INNER JOIN (SELECT business_id, coalesce(subject_id, '') AS subject_id "+
					"FROM analytics.raw_fact FINAL WHERE type = 'PaymentSucceeded' AND "+window+") ps "+
					"ON cc.checkout_id = ps.business_id AND cc.subject_id = ps.subject_id)")
		},
	},
	"review_rate": {
		Name: "review_rate", Kind: "rate",
		Dimensions: []string{"subject_id", "product_id", "merchant_id", "shop_id"},
		Query: func(window string) string {
			return rateOverJoin(
				"uniqExactIf(rs.business_id, rs.business_id != '')",
				"uniqExact(fc.business_id)",
				"(SELECT business_id, coalesce(subject_id, '') AS subject_id FROM analytics.raw_fact FINAL "+
					"WHERE type = 'FulfillmentCompleted' AND "+window+") fc "+
					"LEFT JOIN (SELECT business_id, coalesce(subject_id, '') AS subject_id FROM analytics.raw_fact FINAL "+
					"WHERE type = 'ReviewSubmitted' AND "+window+") rs "+
					"ON fc.business_id = rs.business_id AND fc.subject_id = rs.subject_id")
		},
	},
	"chat_initiated_purchase_rate": {
		Name: "chat_initiated_purchase_rate", Kind: "rate",
		Dimensions: []string{"subject_id", "shop_id", "merchant_id"},
		Query: func(window string) string {
			// A conversation converts when a checkout that names it is paid.
			return rateOverJoin(
				"uniqExactIf(ci.business_id, ps.business_id != '')",
				"uniqExact(ci.business_id)",
				"(SELECT business_id, coalesce(subject_id, '') AS subject_id FROM analytics.raw_fact FINAL "+
					"WHERE type = 'ConversationInitiated' AND "+window+") ci "+
					"LEFT JOIN (SELECT JSONExtractString(payload, 'checkout_id') AS checkout_id, "+
					"JSONExtractString(payload, 'conversation_id') AS conversation_id, "+
					"coalesce(subject_id, '') AS subject_id FROM analytics.raw_fact FINAL "+
					"WHERE type = 'CheckoutConfirmed' AND "+window+") cc "+
					"ON cc.conversation_id = ci.business_id AND cc.subject_id = ci.subject_id "+
					"LEFT JOIN (SELECT business_id, coalesce(subject_id, '') AS subject_id FROM analytics.raw_fact FINAL "+
					"WHERE type = 'PaymentSucceeded' AND "+window+") ps "+
					"ON ps.business_id = cc.checkout_id AND ps.subject_id = cc.subject_id")
		},
	},
	"coupon_claim_rate": {
		Name: "coupon_claim_rate", Kind: "rate",
		Dimensions: []string{"subject_id", "session_id", "coupon_template_id", "shop_id"},
		Query: func(window string) string {
			return rateOverJoin(
				"uniqExactIf(co.exposure_id, cr.coupon_instance_id != '')",
				"uniqExact(co.exposure_id)",
				"(SELECT JSONExtractString(payload, 'exposure_id') AS exposure_id, coalesce(subject_id, '') AS subject_id "+
					"FROM analytics.raw_behavior FINAL WHERE type = 'CouponOfferExposed' AND "+window+") co "+
					"LEFT JOIN (SELECT JSONExtractString(payload, 'exposure_id') AS exposure_id, "+
					"JSONExtractString(payload, 'coupon_instance_id') AS coupon_instance_id, "+
					"coalesce(subject_id, '') AS subject_id FROM analytics.raw_fact FINAL WHERE type = 'CouponClaimed' AND "+window+") cr "+
					"ON co.exposure_id = cr.exposure_id AND co.subject_id = cr.subject_id")
		},
	},
	"coupon_redemption_rate": {
		Name: "coupon_redemption_rate", Kind: "rate",
		Dimensions: []string{"subject_id", "coupon_template_id", "shop_id"},
		Query: func(window string) string {
			return rateOverJoin(
				"uniqExactIf(cr.coupon_instance_id, cd.coupon_instance_id != '')",
				"uniqExact(cr.coupon_instance_id)",
				"(SELECT JSONExtractString(payload, 'coupon_instance_id') AS coupon_instance_id, coalesce(subject_id, '') AS subject_id "+
					"FROM analytics.raw_fact FINAL WHERE type = 'CouponClaimed' AND "+window+") cr "+
					"LEFT JOIN (SELECT JSONExtractString(payload, 'coupon_instance_id') AS coupon_instance_id, "+
					"coalesce(subject_id, '') AS subject_id FROM analytics.raw_fact FINAL WHERE type = 'CouponRedeemed' AND "+window+") cd "+
					"ON cr.coupon_instance_id = cd.coupon_instance_id AND cr.subject_id = cd.subject_id")
		},
	},
	"seckill_success_rate": {
		Name: "seckill_success_rate", Kind: "rate",
		Dimensions: []string{"subject_id", "activity_id", "product_id", "shop_id"},
		Query: func(window string) string {
			return rateOverJoin(
				"uniqExactIf(sa.seckill_attempt_id, sr.reservation_id != '')",
				"uniqExact(sa.seckill_attempt_id)",
				"(SELECT JSONExtractString(payload, 'seckill_attempt_id') AS seckill_attempt_id, coalesce(subject_id, '') AS subject_id "+
					"FROM analytics.raw_fact FINAL WHERE type = 'SeckillAttemptRecorded' AND "+window+") sa "+
					"LEFT JOIN (SELECT JSONExtractString(payload, 'seckill_attempt_id') AS seckill_attempt_id, "+
					"JSONExtractString(payload, 'reservation_id') AS reservation_id, "+
					"coalesce(subject_id, '') AS subject_id FROM analytics.raw_fact FINAL WHERE type = 'SeckillReservationAccepted' AND "+window+") sr "+
					"ON sa.seckill_attempt_id = sr.seckill_attempt_id AND sa.subject_id = sr.subject_id")
		},
	},
	"ai_recommendation_conversion_rate": {
		Name: "ai_recommendation_conversion_rate", Kind: "rate",
		Dimensions: []string{"subject_id", "session_id", "product_id", "merchant_id", "shop_id",
			"model_id", "provider_id", "recommendation_id"},
		Query: func(window string) string {
			// An exposure converts when a checkout that names its recommendation
			// is paid by the same subject.
			return rateOverJoin(
				"uniqExactIf(pe.recommendation_id, ps.business_id != '')",
				"uniqExact(pe.recommendation_id)",
				"(SELECT nullIf(JSONExtractString(payload, 'recommendation_id'), '') AS recommendation_id, "+
					"coalesce(subject_id, '') AS subject_id "+
					"FROM analytics.raw_behavior FINAL WHERE type = 'ProductExposed' "+
					"AND JSONHas(payload, 'recommendation_id') AND "+window+") pe "+
					"LEFT JOIN (SELECT JSONExtractString(payload, 'checkout_id') AS checkout_id, "+
					"JSONExtractString(payload, 'recommendation_id') AS recommendation_id, "+
					"coalesce(subject_id, '') AS subject_id FROM analytics.raw_fact FINAL "+
					"WHERE type = 'CheckoutConfirmed' AND "+window+") cc "+
					"ON cc.recommendation_id = pe.recommendation_id AND cc.subject_id = pe.subject_id "+
					"LEFT JOIN (SELECT business_id, coalesce(subject_id, '') AS subject_id FROM analytics.raw_fact FINAL "+
					"WHERE type = 'PaymentSucceeded' AND "+window+") ps "+
					"ON ps.business_id = cc.checkout_id AND ps.subject_id = cc.subject_id")
		},
	},
}

// behaviorJoin builds a windowed LEFT JOIN between two behaviour types.
func behaviorJoin(window, leftType, leftKeyExpr, leftKeyName, leftAlias,
	rightType, rightKeyExpr, rightKeyName, rightValueExpr, rightValueName, rightAlias string) string {
	return "(SELECT " + leftKeyExpr + " AS " + leftKeyName + ", coalesce(subject_id, '') AS subject_id " +
		"FROM analytics.raw_behavior FINAL WHERE type = '" + leftType + "' AND " + window + ") " + leftAlias + " " +
		"LEFT JOIN (SELECT " + rightKeyExpr + " AS " + rightKeyName + ", " +
		rightValueExpr + " AS " + rightValueName + ", coalesce(subject_id, '') AS subject_id " +
		"FROM analytics.raw_behavior FINAL WHERE type = '" + rightType + "' AND " + window + ") " + rightAlias + " " +
		"ON " + leftAlias + "." + leftKeyName + " = " + rightAlias + "." + rightKeyName + " " +
		"AND " + leftAlias + ".subject_id = " + rightAlias + ".subject_id"
}

// rateSQL assembles a rate statement. The window is already validated by the
// caller and is the only time text in the statement.
func rateSQL(numerator, denominator, source, filter, window string) string {
	return fmt.Sprintf(
		"SELECT if(%[2]s = 0, NULL, toFloat64(%[1]s) / %[2]s) FROM %[3]s WHERE %[4]s AND %[5]s",
		numerator, denominator, source, filter, window)
}

// rateOverJoin is rateSQL for sources that are already windowed subqueries.
// The outer WHERE cannot carry the window: occurred_at is not a column of the
// joined result, and repeating the predicate there would fail at runtime.
func rateOverJoin(numerator, denominator, source string) string {
	return fmt.Sprintf(
		"SELECT if(%[2]s = 0, NULL, toFloat64(%[1]s) / %[2]s) FROM %[3]s",
		numerator, denominator, source)
}

func sumSQL(expression, source, filter, window string) string {
	return fmt.Sprintf("SELECT %s FROM %s WHERE %s AND %s", expression, source, filter, window)
}

// Catalog returns the implemented metrics. It is the test's view of the same
// map the API queries, so a metric cannot exist in one and not the other.
func Catalog() map[string]Definition {
	out := make(map[string]Definition, len(catalogue))
	for name, def := range catalogue {
		out[name] = def
	}
	return out
}

// ReviewedMetrics reads the reviewed metrics document's metric names.
//
// It is used by tests only; the deployment does not read the repository.
func ReviewedMetrics() (map[string]struct{}, error) {
	path, err := reviewedMetricsPath()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var document struct {
		Metrics []struct {
			Name string `json:"name"`
		} `json:"metrics"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, fmt.Errorf("parse metrics document: %w", err)
	}
	out := make(map[string]struct{}, len(document.Metrics))
	for _, metric := range document.Metrics {
		out[metric.Name] = struct{}{}
	}
	return out, nil
}

// reviewedMetricsPath finds analytics/semantics/metrics/v1.yaml from the test's
// working directory upward. The document is JSON-compatible YAML, so stdlib
// JSON reads it without a YAML dependency.
func reviewedMetricsPath() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		candidate := filepath.Join(dir, "analytics", "semantics", "metrics", "v1.yaml")
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("query api: analytics/semantics/metrics/v1.yaml not found above the working directory")
		}
		dir = parent
	}
}

// Query answers one approved metric over [from, to).
//
// The statement is assembled only from the catalogue and the two timestamps;
// dimensions are validated against the definition before they are used.
func (a *API) Query(ctx context.Context, request Request) (Result, error) {
	def, ok := catalogue[request.Metric]
	if !ok {
		return Result{}, fmt.Errorf("%w: %q", ErrUnknownMetric, request.Metric)
	}
	if !request.To.After(request.From) {
		return Result{}, ErrInvalidRange
	}
	for _, dimension := range request.Dimensions {
		if !def.hasDimension(dimension) {
			return Result{}, fmt.Errorf("%w: %q", ErrUnknownDimension, dimension)
		}
	}
	// A declared dimension is not the same as a groupable one: no metric's SQL
	// projects its dimensions yet, so a dimensioned request would return one
	// ungrouped scalar wearing the dimension's name. Refuse it by name.
	if len(request.Dimensions) > 0 {
		return Result{}, ErrDimensionsNotSupported
	}

	// occurred_at is the RFC3339Nano text Go marshals time.Time to. Comparing
	// it as a string only works when both sides carry the same precision: a
	// boundary formatted with RFC3339 (whole seconds) sorts after "…:00.5Z"
	// because '.' < 'Z', so events in the boundary's own first second would be
	// excluded. Formatting with RFC3339Nano keeps the comparison exact.
	window := fmt.Sprintf("occurred_at >= '%s' AND occurred_at < '%s'",
		request.From.UTC().Format(time.RFC3339Nano), request.To.UTC().Format(time.RFC3339Nano))
	rows, err := a.runner.Query(ctx, def.Query(window))
	if err != nil {
		return Result{}, fmt.Errorf("query api: %w", err)
	}

	result := Result{
		Metric: def.Name,
		Kind:   def.Kind,
		From:   request.From.UTC().Format(time.RFC3339),
		To:     request.To.UTC().Format(time.RFC3339),
	}
	if value, ok := firstValue(rows); ok {
		result.Value = &value
	}
	return result, nil
}

func firstValue(rows [][]string) (float64, bool) {
	if len(rows) == 0 || len(rows[0]) == 0 {
		return 0, false
	}
	text := strings.TrimSpace(rows[0][0])
	if text == "" {
		return 0, false
	}
	var value float64
	if _, err := fmt.Sscanf(text, "%g", &value); err != nil {
		return 0, false
	}
	return value, true
}

// sortedNames returns metric names in a stable order, for diagnostics.
func sortedNames() []string {
	names := make([]string, 0, len(catalogue))
	for name := range catalogue {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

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
	"strings"
	"time"
)

var (
	ErrUnknownMetric    = errors.New("query api: the metric is not in the approved catalogue")
	ErrUnknownDimension = errors.New("query api: the dimension is not declared for this metric")
	ErrInvalidRange     = errors.New("query api: the window must be a non-empty range")
	// ErrDimensionsNotSupported is returned when a metric has no grouped query
	// projection for its declared dimensions. Every catalogue metric defines
	// one; this stays as a fail-closed guard if a future metric omits it.
	ErrDimensionsNotSupported = errors.New("query api: dimensioned queries are not implemented for this metric")
	ErrInvalidGranularity     = errors.New("query api: granularity must be day or hour, and the range must fit the bucket cap")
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
	Metric             string
	From, To           time.Time
	Dimensions         []string
	Granularity        string
	IncludeSampleCount bool
}

// Group is one bucket of a dimensioned query.
type Group struct {
	Dimensions  map[string]string `json:"dimensions"`
	Value       *float64          `json:"value"`
	SampleCount *int64            `json:"sample_count,omitempty"`
}

// Point is one bucket of a scalar time series.
type Point struct {
	From        string   `json:"from"`
	To          string   `json:"to"`
	Value       *float64 `json:"value"`
	SampleCount *int64   `json:"sample_count,omitempty"`
}

// Result is the answer, with the window it measured.
//
// Value is a pointer so an empty cohort can be null rather than zero: zero
// says "nobody converted", null says "nobody was measured". A dimensioned
// query leaves Value nil and reports one Group per dimension tuple.
type Result struct {
	Metric          string   `json:"metric"`
	Kind            string   `json:"kind"`
	From            string   `json:"from"`
	To              string   `json:"to"`
	Value           *float64 `json:"value"`
	SampleCount     *int64   `json:"sample_count,omitempty"`
	Dimensions      []string `json:"dimensions,omitempty"`
	Groups          []Group  `json:"groups,omitempty"`
	Granularity     string   `json:"granularity,omitempty"`
	Timeseries      []Point  `json:"timeseries,omitempty"`
	Label           string   `json:"label,omitempty"`
	Description     string   `json:"description,omitempty"`
	Unit            string   `json:"unit,omitempty"`
	Quality         string   `json:"quality,omitempty"`
	SampleCountRule string   `json:"sample_count_rule,omitempty"`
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
	dimensions := uniqueDimensions(request.Dimensions)
	for _, dimension := range dimensions {
		if !def.hasDimension(dimension) {
			return Result{}, fmt.Errorf("%w: %q", ErrUnknownDimension, dimension)
		}
	}
	if request.Granularity != "" && len(dimensions) > 0 {
		return Result{}, ErrInvalidGranularity
	}

	result := Result{
		Metric: def.Name,
		Kind:   def.Kind,
		From:   request.From.UTC().Format(time.RFC3339),
		To:     request.To.UTC().Format(time.RFC3339),
	}
	if meta, ok := metricMetadata[def.Name]; ok {
		result.Label = meta.Label
		result.Description = meta.Description
		result.Unit = meta.Unit
		result.Quality = meta.Quality
		if result.Quality == "" {
			result.Quality = "provisional"
		}
		result.SampleCountRule = meta.SampleCountRule
	}
	if request.Granularity != "" {
		points, err := a.timeseries(ctx, def, request)
		if err != nil {
			return Result{}, err
		}
		result.Granularity = request.Granularity
		result.Timeseries = points
		return result, nil
	}
	if len(dimensions) > 0 {
		builder := groupedQueries[def.Name]
		if builder == nil {
			return Result{}, ErrDimensionsNotSupported
		}
		window := windowSQL(request.From, request.To)
		rows, err := a.runner.Query(ctx, builder(window, dimensions))
		if err != nil {
			return Result{}, fmt.Errorf("query api: %w", err)
		}
		result.Dimensions = dimensions
		result.Groups = groupedValues(rows, dimensions, request.IncludeSampleCount)
		return result, nil
	}

	value, sample, err := a.scalar(ctx, def, request.From, request.To, request.IncludeSampleCount)
	if err != nil {
		return Result{}, err
	}
	result.Value = value
	result.SampleCount = sample
	return result, nil
}

func windowSQL(from, to time.Time) string {
	return fmt.Sprintf("occurred_at >= '%s' AND occurred_at < '%s'",
		from.UTC().Format(time.RFC3339Nano), to.UTC().Format(time.RFC3339Nano))
}

func (a *API) scalar(ctx context.Context, def Definition, from, to time.Time,
	includeSample bool) (*float64, *int64, error) {
	window := windowSQL(from, to)
	rows, err := a.runner.Query(ctx, def.Query(window))
	if err != nil {
		return nil, nil, fmt.Errorf("query api: %w", err)
	}
	var value *float64
	if parsed, ok := firstValue(rows); ok {
		value = &parsed
	}
	var sample *int64
	if includeSample {
		if sampleSQL, ok := sampleQuery(def.Name, window); ok {
			sampleRows, err := a.runner.Query(ctx, sampleSQL)
			if err != nil {
				return nil, nil, fmt.Errorf("query api: %w", err)
			}
			if parsed, ok := firstCount(sampleRows); ok {
				sample = &parsed
			}
		}
	}
	return value, sample, nil
}

func (a *API) timeseries(ctx context.Context, def Definition, request Request) ([]Point, error) {
	step := 24 * time.Hour
	switch request.Granularity {
	case "day":
	case "hour":
		step = time.Hour
	default:
		return nil, ErrInvalidGranularity
	}
	start := request.From.UTC().Truncate(step)
	if start.Before(request.From.UTC()) {
		// Keep the first bucket starting at its natural boundary; the value
		// covers the intersection of the bucket and the requested window.
	}
	const maxBuckets = 400
	points := make([]Point, 0)
	for cursor := start; cursor.Before(request.To); cursor = cursor.Add(step) {
		if len(points) >= maxBuckets {
			return nil, ErrInvalidGranularity
		}
		from := cursor
		if from.Before(request.From) {
			from = request.From.UTC()
		}
		to := cursor.Add(step)
		if to.After(request.To) {
			to = request.To.UTC()
		}
		if !to.After(from) {
			continue
		}
		value, sample, err := a.scalar(ctx, def, from, to, request.IncludeSampleCount)
		if err != nil {
			return nil, err
		}
		points = append(points, Point{
			From: from.Format(time.RFC3339), To: to.Format(time.RFC3339),
			Value: value, SampleCount: sample,
		})
	}
	return points, nil
}

// CatalogMetadata returns the approved metric definitions in name order.
func CatalogMetadata() []Metadata {
	out := make([]Metadata, 0, len(catalogue))
	for name, def := range catalogue {
		meta, ok := metricMetadata[name]
		if !ok {
			meta = Metadata{Name: name, Kind: def.Kind, Unit: "ratio"}
		}
		if meta.Quality == "" {
			meta.Quality = "provisional"
		}
		meta.Dimensions = append([]string(nil), def.Dimensions...)
		out = append(out, meta)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Name < out[j-1].Name; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func firstCount(rows [][]string) (int64, bool) {
	if len(rows) == 0 || len(rows[0]) == 0 {
		return 0, false
	}
	text := strings.TrimSpace(rows[0][0])
	if text == "" {
		return 0, false
	}
	var value int64
	if _, err := fmt.Sscanf(text, "%d", &value); err != nil {
		return 0, false
	}
	return value, true
}

func uniqueDimensions(dimensions []string) []string {
	if len(dimensions) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(dimensions))
	out := make([]string, 0, len(dimensions))
	for _, dimension := range dimensions {
		if seen[dimension] {
			continue
		}
		seen[dimension] = true
		out = append(out, dimension)
	}
	return out
}

// groupedValues decodes rows shaped [dimension values..., value]. A NULL
// aggregate stays nil, the same contract as a scalar rate with no cohort.
func groupedValues(rows [][]string, dimensions []string, includeSample bool) []Group {
	groups := make([]Group, 0, len(rows))
	for _, row := range rows {
		if len(row) < len(dimensions)+1 {
			continue
		}
		bucket := make(map[string]string, len(dimensions))
		for i, dimension := range dimensions {
			bucket[dimension] = row[i]
		}
		var value *float64
		if text := strings.TrimSpace(row[len(dimensions)]); text != "" {
			var parsed float64
			if _, err := fmt.Sscanf(text, "%g", &parsed); err == nil {
				value = &parsed
			}
		}
		group := Group{Dimensions: bucket, Value: value}
		if includeSample && len(row) > len(dimensions)+1 {
			if text := strings.TrimSpace(row[len(dimensions)+1]); text != "" {
				var parsed int64
				if _, err := fmt.Sscanf(text, "%d", &parsed); err == nil {
					group.SampleCount = &parsed
				}
			}
		}
		groups = append(groups, group)
	}
	return groups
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

// ---------- dimensioned projections ----------
//
// Every metric declares dimensions in the reviewed catalogue. A grouped query
// projects those dimensions from the metric's own cohort table (the left side
// of its join), then applies the same numerator/denominator expression as the
// scalar query. Declared names are the only dimension text that can appear in
// SQL; missing values fall into the explicit "unknown" bucket.

const unknownDimensionValue = "'unknown'"

func columnDim(alias, dimension string) string {
	col := func(name string) string {
		if alias == "" {
			return name
		}
		return alias + "." + name
	}
	payload := col("payload")
	nonEmptyPayload := func(field string) string {
		return "nullIf(JSONExtractString(" + payload + ", '" + field + "'), '')"
	}
	switch dimension {
	case "subject_id":
		return "coalesce(nullIf(" + col("subject_id") + ", ''), " + nonEmptyPayload("buyer_subject_id") + ", " +
			nonEmptyPayload("subject_id") + ", " + unknownDimensionValue + ")"
	case "workspace_id":
		return "coalesce(nullIf(" + col("workspace_id") + ", ''), " + nonEmptyPayload("workspace_id") + ", " + unknownDimensionValue + ")"
	case "session_id":
		return "coalesce(nullIf(" + col("session_id") + ", ''), " + nonEmptyPayload("session_id") + ", " + unknownDimensionValue + ")"
	case "product_id", "merchant_id", "shop_id", "model_id", "provider_id", "recommendation_id",
		"coupon_template_id", "activity_id":
		return "coalesce(" + nonEmptyPayload(dimension) + ", " + unknownDimensionValue + ")"
	default:
		// Unreachable: Query validates every dimension against the definition
		// before a builder is called. Keep the value inert if it ever changes.
		return unknownDimensionValue
	}
}

func lineProductDim(lineAlias, payloadExpr string) string {
	return "coalesce(nullIf(JSONExtractString(" + lineAlias + ", 'product_id'), ''), " +
		"nullIf(JSONExtractString(" + payloadExpr + ", 'product_id'), ''), " + unknownDimensionValue + ")"
}

func hasDimension(dimensions []string, wanted string) bool {
	for _, dimension := range dimensions {
		if dimension == wanted {
			return true
		}
	}
	return false
}

func subDimColumns(dimensions []string, expr func(string) string) string {
	parts := make([]string, len(dimensions))
	for i, dimension := range dimensions {
		parts[i] = fmt.Sprintf("%s AS dim%d", expr(dimension), i)
	}
	return strings.Join(parts, ", ")
}

func outerDimColumns(alias string, count int) string {
	parts := make([]string, count)
	for i := range parts {
		parts[i] = fmt.Sprintf("%s.dim%d", alias, i)
	}
	return strings.Join(parts, ", ")
}

func dimAliases(count int) string {
	parts := make([]string, count)
	for i := range parts {
		parts[i] = fmt.Sprintf("dim%d", i)
	}
	return strings.Join(parts, ", ")
}

func groupedAggregateSQL(dimensions []string, selectDims, groupDims, valueExpr, sampleExpr, fromWhere string) string {
	return fmt.Sprintf("SELECT %s, %s, toInt64(%s) AS sample_count FROM %s GROUP BY %s ORDER BY %s",
		selectDims, valueExpr, sampleExpr, fromWhere, groupDims, groupDims)
}

func groupedRateSimple(numerator, denominator, source, filter, window string, dimensions []string) string {
	value := fmt.Sprintf("if(%[2]s = 0, NULL, toFloat64(%[1]s) / %[2]s)", numerator, denominator)
	return groupedAggregateSQL(dimensions,
		subDimColumns(dimensions, func(d string) string { return columnDim("", d) }),
		dimAliases(len(dimensions)), value, denominator,
		fmt.Sprintf("%s WHERE %s AND %s", source, filter, window))
}

func groupedSumSimple(expression, sampleExpr, source, filter, window string, dimensions []string) string {
	return groupedAggregateSQL(dimensions,
		subDimColumns(dimensions, func(d string) string { return columnDim("", d) }),
		dimAliases(len(dimensions)), expression, sampleExpr,
		fmt.Sprintf("%s WHERE %s AND %s", source, filter, window))
}

func groupedJoinRate(leftAlias string, dimensions []string, valueExpr, sampleExpr, from string) string {
	return groupedAggregateSQL(dimensions,
		outerDimColumns(leftAlias, len(dimensions)),
		outerDimColumns(leftAlias, len(dimensions)), valueExpr, sampleExpr, from)
}

// groupedQueries maps each reviewed metric to its grouped SQL builder. The
// map is keyed by metric name so a typo cannot attach a projection to the
// wrong definition.
var groupedQueries = map[string]func(window string, dimensions []string) string{
	"ai_request_success_rate": func(window string, dimensions []string) string {
		return groupedRateSimple(
			"uniqExactIf(JSONExtractString(payload, 'request_id'), JSONExtractString(payload, 'outcome') = 'success')",
			"uniqExact(JSONExtractString(payload, 'request_id'))",
			"analytics.raw_fact FINAL", "type = 'AIRequestCompleted'", window, dimensions)
	},
	"provider_p99_ms": func(window string, dimensions []string) string {
		return groupedSumSimple("quantileExact(0.99)(JSONExtractFloat(payload, 'latency_ms'))",
			"count()", "analytics.raw_fact FINAL", "type = 'ProviderAttemptCompleted'", window, dimensions)
	},
	"ai_tokens": func(window string, dimensions []string) string {
		return groupedSumSimple("sum(JSONExtractInt(payload, 'input_tokens') + JSONExtractInt(payload, 'output_tokens'))",
			"uniqExact(JSONExtractString(payload, 'usage_settlement_id'))",
			"analytics.raw_fact FINAL", "type = 'AIUsageSettled'", window, dimensions)
	},
	"ai_cost_rmb_minor": func(window string, dimensions []string) string {
		return groupedSumSimple("sum(JSONExtractInt(payload, 'cost_rmb_minor'))",
			"uniqExact(JSONExtractString(payload, 'usage_settlement_id'))",
			"analytics.raw_fact FINAL", "type = 'AIUsageSettled'", window, dimensions)
	},
	"product_exposure_click_rate": func(window string, dimensions []string) string {
		left := "(SELECT JSONExtractString(payload, 'exposure_id') AS join_exposure_id, coalesce(subject_id, '') AS join_subject_id, " +
			subDimColumns(dimensions, func(d string) string { return columnDim("", d) }) +
			" FROM analytics.raw_behavior FINAL WHERE type = 'ProductExposed' AND " + window + ") b"
		right := "(SELECT JSONExtractString(payload, 'exposure_id') AS join_exposure_id, " +
			"JSONExtractString(payload, 'click_id') AS join_click_id, coalesce(subject_id, '') AS join_subject_id " +
			"FROM analytics.raw_behavior FINAL WHERE type = 'ProductClicked' AND " + window + ") c"
		value := "if(uniqExact(b.join_exposure_id) = 0, NULL, toFloat64(uniqExactIf(b.join_exposure_id, c.join_click_id != '')) / uniqExact(b.join_exposure_id))"
		from := left + " LEFT JOIN " + right + " ON b.join_exposure_id = c.join_exposure_id AND b.join_subject_id = c.join_subject_id"
		return groupedJoinRate("b", dimensions, value, "uniqExact(b.join_exposure_id)", from)
	},
	"add_to_cart_rate": func(window string, dimensions []string) string {
		left := "(SELECT JSONExtractString(payload, 'click_id') AS join_click_id, coalesce(subject_id, '') AS join_subject_id, " +
			subDimColumns(dimensions, func(d string) string { return columnDim("", d) }) +
			" FROM analytics.raw_behavior FINAL WHERE type = 'ProductClicked' AND " + window + ") cl"
		right := "(SELECT JSONExtractString(payload, 'click_id') AS join_click_id, " +
			"JSONExtractString(payload, 'cart_mutation_id') AS join_cart_mutation_id, coalesce(subject_id, '') AS join_subject_id " +
			"FROM analytics.raw_fact FINAL WHERE type = 'CartAdded' AND " + window + ") ca"
		value := "if(uniqExact(cl.join_click_id) = 0, NULL, toFloat64(uniqExactIf(cl.join_click_id, ca.join_cart_mutation_id != '')) / uniqExact(cl.join_click_id))"
		from := left + " LEFT JOIN " + right + " ON cl.join_click_id = ca.join_click_id AND cl.join_subject_id = ca.join_subject_id"
		return groupedJoinRate("cl", dimensions, value, "uniqExact(cl.join_click_id)", from)
	},
	"payment_conversion_rate": func(window string, dimensions []string) string {
		productSplit := hasDimension(dimensions, "product_id")
		innerCols := "payload, subject_id, workspace_id, session_id"
		arrayJoin := ""
		if productSplit {
			innerCols += ", line"
			arrayJoin = " ARRAY JOIN if(length(JSONExtractArrayRaw(payload, 'lines')) = 0, [payload], JSONExtractArrayRaw(payload, 'lines')) AS line"
		}
		inner := "(SELECT " + innerCols + " FROM analytics.raw_fact FINAL" + arrayJoin +
			" WHERE type = 'CheckoutConfirmed' AND " + window + ") cc"
		dims := subDimColumns(dimensions, func(d string) string {
			if d == "product_id" {
				return lineProductDim("cc.line", "cc.payload")
			}
			return columnDim("cc", d)
		})
		left := "(SELECT JSONExtractString(cc.payload, 'checkout_id') AS join_checkout_id, coalesce(cc.subject_id, '') AS join_subject_id, " +
			dims + " FROM " + inner + ") cc"
		right := "(SELECT business_id, coalesce(subject_id, '') AS join_subject_id FROM analytics.raw_fact FINAL " +
			"WHERE type = 'PaymentSucceeded' AND " + window + ") ps"
		value := "if(uniqExact(cc.join_checkout_id) = 0, NULL, toFloat64(uniqExactIf(cc.join_checkout_id, ps.business_id != '')) / uniqExact(cc.join_checkout_id))"
		from := left + " LEFT JOIN " + right + " ON cc.join_checkout_id = ps.business_id AND cc.join_subject_id = ps.join_subject_id"
		return groupedJoinRate("cc", dimensions, value, "uniqExact(cc.join_checkout_id)", from)
	},
	"refund_quantity_rate": func(window string, dimensions []string) string {
		productSplit := hasDimension(dimensions, "product_id")
		refundDims := subDimColumns(dimensions, func(d string) string {
			if d == "product_id" {
				return lineProductDim("payload", "payload")
			}
			return columnDim("", d)
		})
		refund := "SELECT " + refundDims + ", JSONExtractInt(payload, 'refunded_quantity') AS units, 'refund' AS side " +
			"FROM analytics.raw_fact FINAL WHERE type = 'RefundSucceeded' AND " + window

		innerCols := "payload, subject_id, workspace_id, session_id"
		arrayJoin := ""
		if productSplit {
			innerCols += ", line"
			arrayJoin = " ARRAY JOIN if(length(JSONExtractArrayRaw(payload, 'lines')) = 0, [payload], JSONExtractArrayRaw(payload, 'lines')) AS line"
		}
		inner := "(SELECT " + innerCols + " FROM analytics.raw_fact FINAL" + arrayJoin +
			" WHERE type = 'CheckoutConfirmed' AND " + window + ") cc"
		paidDims := subDimColumns(dimensions, func(d string) string {
			if d == "product_id" {
				return lineProductDim("cc.line", "cc.payload")
			}
			return columnDim("cc", d)
		})
		paidUnits := "JSONExtractInt(cc.payload, 'paid_quantity')"
		if productSplit {
			paidUnits = "if(length(JSONExtractArrayRaw(cc.payload, 'lines')) = 0, JSONExtractInt(cc.payload, 'paid_quantity'), JSONExtractInt(cc.line, 'quantity'))"
		}
		paid := "SELECT " + paidDims + ", " + paidUnits + " AS units, 'paid' AS side FROM " + inner +
			" INNER JOIN (SELECT business_id, coalesce(subject_id, '') AS join_subject_id FROM analytics.raw_fact FINAL " +
			"WHERE type = 'PaymentSucceeded' AND " + window + ") ps " +
			"ON JSONExtractString(cc.payload, 'checkout_id') = ps.business_id AND coalesce(cc.subject_id, '') = ps.join_subject_id"
		value := "if(sumIf(units, side = 'paid') = 0, NULL, toFloat64(sumIf(units, side = 'refund')) / sumIf(units, side = 'paid'))"
		sample := "toInt64(sumIf(units, side = 'paid'))"
		aliases := dimAliases(len(dimensions))
		return fmt.Sprintf("SELECT %s, %s, %s AS sample_count FROM (%s UNION ALL %s) GROUP BY %s ORDER BY %s",
			aliases, value, sample, refund, paid, aliases, aliases)
	},
	"review_rate": func(window string, dimensions []string) string {
		productSplit := hasDimension(dimensions, "product_id")
		arrayJoin := ""
		if productSplit {
			arrayJoin = " ARRAY JOIN if(length(JSONExtractArrayRaw(payload, 'delivered_lines')) = 0, [payload], JSONExtractArrayRaw(payload, 'delivered_lines')) AS delivered_line"
		}
		fcDims := subDimColumns(dimensions, func(d string) string {
			if d == "product_id" {
				return lineProductDim("delivered_line", "payload")
			}
			return columnDim("", d)
		})
		left := "(SELECT business_id, coalesce(subject_id, '') AS join_subject_id, " + fcDims +
			" FROM analytics.raw_fact FINAL" + arrayJoin +
			" WHERE type = 'FulfillmentCompleted' AND " + window + ") fc"
		right := "(SELECT business_id, coalesce(subject_id, '') AS join_subject_id FROM analytics.raw_fact FINAL " +
			"WHERE type = 'ReviewSubmitted' AND " + window + ") rs"
		value := "if(uniqExact(fc.business_id) = 0, NULL, toFloat64(uniqExactIf(fc.business_id, rs.business_id != '')) / uniqExact(fc.business_id))"
		from := left + " LEFT JOIN " + right + " ON fc.business_id = rs.business_id AND fc.join_subject_id = rs.join_subject_id"
		return groupedJoinRate("fc", dimensions, value, "uniqExact(fc.business_id)", from)
	},
	"chat_initiated_purchase_rate": func(window string, dimensions []string) string {
		left := "(SELECT business_id, coalesce(subject_id, '') AS join_subject_id, " +
			subDimColumns(dimensions, func(d string) string { return columnDim("", d) }) +
			" FROM analytics.raw_fact FINAL WHERE type = 'ConversationInitiated' AND " + window + ") ci"
		cc := "(SELECT JSONExtractString(payload, 'checkout_id') AS join_checkout_id, " +
			"JSONExtractString(payload, 'conversation_id') AS join_conversation_id, coalesce(subject_id, '') AS join_subject_id " +
			"FROM analytics.raw_fact FINAL WHERE type = 'CheckoutConfirmed' AND " + window + ") cc"
		ps := "(SELECT business_id, coalesce(subject_id, '') AS join_subject_id FROM analytics.raw_fact FINAL " +
			"WHERE type = 'PaymentSucceeded' AND " + window + ") ps"
		value := "if(uniqExact(ci.business_id) = 0, NULL, toFloat64(uniqExactIf(ci.business_id, ps.business_id != '')) / uniqExact(ci.business_id))"
		from := left + " LEFT JOIN " + cc + " ON cc.join_conversation_id = ci.business_id AND cc.join_subject_id = ci.join_subject_id" +
			" LEFT JOIN " + ps + " ON ps.business_id = cc.join_checkout_id AND ps.join_subject_id = cc.join_subject_id"
		return groupedJoinRate("ci", dimensions, value, "uniqExact(ci.business_id)", from)
	},
	"coupon_claim_rate": func(window string, dimensions []string) string {
		left := "(SELECT JSONExtractString(payload, 'exposure_id') AS join_exposure_id, coalesce(subject_id, '') AS join_subject_id, " +
			subDimColumns(dimensions, func(d string) string { return columnDim("", d) }) +
			" FROM analytics.raw_behavior FINAL WHERE type = 'CouponOfferExposed' AND " + window + ") co"
		right := "(SELECT JSONExtractString(payload, 'exposure_id') AS join_exposure_id, " +
			"JSONExtractString(payload, 'coupon_instance_id') AS join_coupon_instance_id, coalesce(subject_id, '') AS join_subject_id " +
			"FROM analytics.raw_fact FINAL WHERE type = 'CouponClaimed' AND " + window + ") cr"
		value := "if(uniqExact(co.join_exposure_id) = 0, NULL, toFloat64(uniqExactIf(co.join_exposure_id, cr.join_coupon_instance_id != '')) / uniqExact(co.join_exposure_id))"
		from := left + " LEFT JOIN " + right + " ON co.join_exposure_id = cr.join_exposure_id AND co.join_subject_id = cr.join_subject_id"
		return groupedJoinRate("co", dimensions, value, "uniqExact(co.join_exposure_id)", from)
	},
	"coupon_redemption_rate": func(window string, dimensions []string) string {
		left := "(SELECT JSONExtractString(payload, 'coupon_instance_id') AS join_coupon_instance_id, coalesce(subject_id, '') AS join_subject_id, " +
			subDimColumns(dimensions, func(d string) string { return columnDim("", d) }) +
			" FROM analytics.raw_fact FINAL WHERE type = 'CouponClaimed' AND " + window + ") cr"
		right := "(SELECT JSONExtractString(payload, 'coupon_instance_id') AS join_coupon_instance_id, coalesce(subject_id, '') AS join_subject_id " +
			"FROM analytics.raw_fact FINAL WHERE type = 'CouponRedeemed' AND " + window + ") cd"
		value := "if(uniqExact(cr.join_coupon_instance_id) = 0, NULL, toFloat64(uniqExactIf(cr.join_coupon_instance_id, cd.join_coupon_instance_id != '')) / uniqExact(cr.join_coupon_instance_id))"
		from := left + " LEFT JOIN " + right + " ON cr.join_coupon_instance_id = cd.join_coupon_instance_id AND cr.join_subject_id = cd.join_subject_id"
		return groupedJoinRate("cr", dimensions, value, "uniqExact(cr.join_coupon_instance_id)", from)
	},
	"seckill_success_rate": func(window string, dimensions []string) string {
		left := "(SELECT JSONExtractString(payload, 'seckill_attempt_id') AS join_attempt_id, coalesce(subject_id, '') AS join_subject_id, " +
			subDimColumns(dimensions, func(d string) string { return columnDim("", d) }) +
			" FROM analytics.raw_fact FINAL WHERE type = 'SeckillAttemptRecorded' AND " + window + ") sa"
		right := "(SELECT JSONExtractString(payload, 'seckill_attempt_id') AS join_attempt_id, " +
			"JSONExtractString(payload, 'reservation_id') AS join_reservation_id, coalesce(subject_id, '') AS join_subject_id " +
			"FROM analytics.raw_fact FINAL WHERE type = 'SeckillReservationAccepted' AND " + window + ") sr"
		value := "if(uniqExact(sa.join_attempt_id) = 0, NULL, toFloat64(uniqExactIf(sa.join_attempt_id, sr.join_reservation_id != '')) / uniqExact(sa.join_attempt_id))"
		from := left + " LEFT JOIN " + right + " ON sa.join_attempt_id = sr.join_attempt_id AND sa.join_subject_id = sr.join_subject_id"
		return groupedJoinRate("sa", dimensions, value, "uniqExact(sa.join_attempt_id)", from)
	},
	"ai_recommendation_conversion_rate": func(window string, dimensions []string) string {
		left := "(SELECT nullIf(JSONExtractString(payload, 'recommendation_id'), '') AS join_recommendation_id, coalesce(subject_id, '') AS join_subject_id, " +
			subDimColumns(dimensions, func(d string) string { return columnDim("", d) }) +
			" FROM analytics.raw_behavior FINAL WHERE type = 'ProductExposed' AND JSONHas(payload, 'recommendation_id') AND " + window + ") pe"
		cc := "(SELECT JSONExtractString(payload, 'checkout_id') AS join_checkout_id, " +
			"JSONExtractString(payload, 'recommendation_id') AS join_recommendation_id, coalesce(subject_id, '') AS join_subject_id " +
			"FROM analytics.raw_fact FINAL WHERE type = 'CheckoutConfirmed' AND " + window + ") cc"
		ps := "(SELECT business_id, coalesce(subject_id, '') AS join_subject_id FROM analytics.raw_fact FINAL " +
			"WHERE type = 'PaymentSucceeded' AND " + window + ") ps"
		value := "if(uniqExact(pe.join_recommendation_id) = 0, NULL, toFloat64(uniqExactIf(pe.join_recommendation_id, ps.business_id != '')) / uniqExact(pe.join_recommendation_id))"
		from := left + " LEFT JOIN " + cc + " ON cc.join_recommendation_id = pe.join_recommendation_id AND cc.join_subject_id = pe.join_subject_id" +
			" LEFT JOIN " + ps + " ON ps.business_id = cc.join_checkout_id AND ps.join_subject_id = cc.join_subject_id"
		return groupedJoinRate("pe", dimensions, value, "uniqExact(pe.join_recommendation_id)", from)
	},
}

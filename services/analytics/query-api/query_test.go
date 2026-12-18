// query-api 的契约测试：已批准指标目录上的只读查询。
//
// 这个 API 存在的前提是"不接受任意 SQL"。因此测试围绕三件事：
//   - 只有 analytics/semantics/metrics/v1.yaml 里声明过的指标可以被查询；
//   - 时间范围和维度值只能是闭合词表里的值，不拼进 SQL 的自由文本；
//   - 同一批固定事件，返回的数值必须与定义精确相等（黄金数据）。
//
// 每个测试写明会让它失败的实现改动。
package queryapi_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	queryapi "github.com/frostloom/my-market/services/analytics/query-api"
)

// recordingRunner is an in-memory ClickHouse. It records every SQL statement
// the API would have sent, so a test can prove that no request text reaches SQL.
type recordingRunner struct {
	mu    sync.Mutex
	sql   []string
	rows  [][]string
	err   error
	calls int
}

func (r *recordingRunner) Query(_ context.Context, sql string) ([][]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.sql = append(r.sql, sql)
	if r.err != nil {
		return nil, r.err
	}
	return r.rows, nil
}

func (r *recordingRunner) statements() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.sql...)
}

type scriptedRunner struct {
	mu        sync.Mutex
	responses [][][]string
	calls     int
	sql       []string
}

func (r *scriptedRunner) Query(_ context.Context, sql string) ([][]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sql = append(r.sql, sql)
	if r.calls >= len(r.responses) {
		return nil, nil
	}
	rows := r.responses[r.calls]
	r.calls++
	return rows, nil
}

func (r *scriptedRunner) statements() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.sql...)
}

func newAPIWithRunner(t *testing.T, runner queryapi.Runner) *queryapi.API {
	t.Helper()
	api, err := queryapi.New(queryapi.Config{Runner: runner})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

func newAPI(t *testing.T, runner *recordingRunner) *queryapi.API {
	t.Helper()
	api, err := queryapi.New(queryapi.Config{Runner: runner})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

func query(api *queryapi.API, name string, from, to time.Time) (queryapi.Result, error) {
	return api.Query(context.Background(), queryapi.Request{
		Metric: name,
		From:   from,
		To:     to,
	})
}

// Fails if an unknown metric is looked up. A typo or a new name must not fall
// through to a default query: a metric the catalogue does not define has no
// owner and no agreed definition, so any number it returned would be invented.
func TestQueryRefusesAnUnknownMetric(t *testing.T) {
	runner := &recordingRunner{}
	api := newAPI(t, runner)

	_, err := query(api, "ai_request_success_rate_v2", day(), day().Add(24*time.Hour))
	if !errors.Is(err, queryapi.ErrUnknownMetric) {
		t.Fatalf("an unknown metric was queried: %v", err)
	}
	if got := runner.statements(); len(got) != 0 {
		t.Fatalf("an unknown metric reached ClickHouse: %v", got)
	}
}

// Fails if a metric name carrying SQL syntax is accepted. The name is a key
// into the catalogue, never a fragment of a statement.
func TestQueryRefusesSqlInTheMetricName(t *testing.T) {
	runner := &recordingRunner{}
	api := newAPI(t, runner)

	for _, name := range []string{
		"ai_request_success_rate; DROP TABLE analytics.raw_fact",
		"ai_request_success_rate' OR '1'='1",
		"../ai_request_success_rate",
		"AI_REQUEST_SUCCESS_RATE",
	} {
		if _, err := query(api, name, day(), day().Add(24*time.Hour)); !errors.Is(err, queryapi.ErrUnknownMetric) {
			t.Fatalf("%q was accepted: %v", name, err)
		}
	}
	if got := runner.statements(); len(got) != 0 {
		t.Fatalf("request text reached ClickHouse: %v", got)
	}
}

// Fails if an inverted or empty range is queried. A range with from after to
// is a client bug, and answering it with 0 hides the bug behind a plausible
// number.
func TestQueryRefusesAnInvalidRange(t *testing.T) {
	runner := &recordingRunner{}
	api := newAPI(t, runner)

	if _, err := query(api, "ai_request_success_rate", day().Add(24*time.Hour), day()); !errors.Is(err, queryapi.ErrInvalidRange) {
		t.Fatalf("an inverted range was queried: %v", err)
	}
	if _, err := query(api, "ai_request_success_rate", day(), day()); !errors.Is(err, queryapi.ErrInvalidRange) {
		t.Fatalf("an empty range was queried: %v", err)
	}
}

// Fails if a dimension outside the metric's declared set is accepted. An
// undeclared dimension has no agreed semantics, and interpolating one would be
// arbitrary SQL through a side door.
func TestQueryRefusesAnUndeclaredDimension(t *testing.T) {
	runner := &recordingRunner{}
	api := newAPI(t, runner)

	_, err := api.Query(context.Background(), queryapi.Request{
		Metric:     "ai_request_success_rate",
		From:       day(),
		To:         day().Add(24 * time.Hour),
		Dimensions: []string{"payload"},
	})
	if !errors.Is(err, queryapi.ErrUnknownDimension) {
		t.Fatalf("an undeclared dimension was accepted: %v", err)
	}
	if got := runner.statements(); len(got) != 0 {
		t.Fatalf("an undeclared dimension reached ClickHouse: %v", got)
	}
}

// Fails if the catalogue and the reviewed metrics document disagree. The API's
// catalogue is the executable form of analytics/semantics/metrics/v1.yaml; a
// metric defined in one and missing from the other is a silent gap.
func TestCatalogCoversEveryReviewedMetric(t *testing.T) {
	reviewed, err := queryapi.ReviewedMetrics()
	if err != nil {
		t.Fatalf("ReviewedMetrics: %v", err)
	}
	implemented := queryapi.Catalog()
	if len(reviewed) != len(implemented) {
		t.Fatalf("catalogue has %d metrics, the reviewed document has %d", len(implemented), len(reviewed))
	}
	for name := range reviewed {
		if _, ok := implemented[name]; !ok {
			t.Fatalf("reviewed metric %q has no query definition", name)
		}
	}
	for name := range implemented {
		if _, ok := reviewed[name]; !ok {
			t.Fatalf("query metric %q is not in the reviewed document", name)
		}
	}
}

// Fails if a rate is computed by dividing two counts that are not scoped to the
// same window and grain. The golden values below are hand-computed from the
// fixture in analytics/clickhouse/models/golden: 4 requests, 3 successful.
func TestGoldenAiSuccessRate(t *testing.T) {
	runner := &recordingRunner{rows: [][]string{{"0.75"}}}
	api := newAPI(t, runner)

	result, err := query(api, "ai_request_success_rate", day(), day().Add(24*time.Hour))
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if result.Value == nil || *result.Value != 0.75 {
		t.Fatalf("value = %v, want 0.75", result.Value)
	}
	statements := runner.statements()
	if len(statements) != 1 {
		t.Fatalf("sent %d statements, want 1", len(statements))
	}
	// The statement must be the catalogue's, with the window bound as an
	// RFC3339 constant — not request text spliced into SQL.
	if !strings.Contains(statements[0], "AIRequestCompleted") {
		t.Fatalf("statement does not read the declared source: %s", statements[0])
	}
	if strings.Contains(statements[0], ";") {
		t.Fatalf("statement carries a second statement: %s", statements[0])
	}
	// The window must actually bound the statement. A metric that silently
	// reads all of time returns a plausible number for the wrong period.
	if !strings.Contains(statements[0], "occurred_at >= '2026-12-01T00:00:00Z'") ||
		!strings.Contains(statements[0], "occurred_at < '2026-12-02T00:00:00Z'") {
		t.Fatalf("statement is not bounded by the requested window: %s", statements[0])
	}
}

// Fails if a metric with no denominator (a sum) reports a rate. The catalogue
// declares not-applicable; returning 0 or 1 would be a fabricated rate.
func TestGoldenSumMetricHasNoRate(t *testing.T) {
	runner := &recordingRunner{rows: [][]string{{"1234"}}}
	api := newAPI(t, runner)

	result, err := query(api, "ai_tokens", day(), day().Add(24*time.Hour))
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if result.Value == nil || *result.Value != 1234 {
		t.Fatalf("value = %v, want 1234", result.Value)
	}
	if result.Kind != "sum" {
		t.Fatalf("kind = %q, want sum", result.Kind)
	}
}

// Fails if an empty cohort is reported as zero. The reviewed rules say an empty
// ingress is null, not a zero rate: zero claims "nobody converted" when in fact
// "nobody was measured".
func TestEmptyCohortIsNullNotZero(t *testing.T) {
	// ClickHouse renders SQL NULL as an empty field in TSV; the API must keep
	// it null rather than coerce it to zero.
	runner := &recordingRunner{rows: [][]string{{""}}}
	api := newAPI(t, runner)

	result, err := query(api, "payment_conversion_rate", day(), day().Add(24*time.Hour))
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if result.Value != nil {
		t.Fatalf("an empty cohort reported %v, want null", *result.Value)
	}
}

// Fails if the HTTP surface accepts a metric through a query string that the
// library would never accept. The handler is the only door clients have.
func TestHandlerRefusesAnUnknownMetricOverHttp(t *testing.T) {
	runner := &recordingRunner{}
	api := newAPI(t, runner)
	handler := queryapi.HTTPHandler(api)

	req := httptest.NewRequest(http.MethodGet,
		"/v1/metrics/ai_request_success_rate%3B%20DROP%20TABLE?from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown metric = %d, want 404: %s", rec.Code, rec.Body.String())
	}
	if got := runner.statements(); len(got) != 0 {
		t.Fatalf("request text reached ClickHouse: %v", got)
	}
}

// Fails if the handler answers a valid request with a body that does not state
// the window it measured. A number without its window cannot be interpreted.
func TestHandlerReportsTheWindow(t *testing.T) {
	runner := &recordingRunner{rows: [][]string{{"0.5"}}}
	api := newAPI(t, runner)
	handler := queryapi.HTTPHandler(api)

	req := httptest.NewRequest(http.MethodGet,
		"/v1/metrics/ai_request_success_rate?from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("valid request = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{`"metric":"ai_request_success_rate"`, `"from":"2026-12-01T00:00:00Z"`, `"to":"2026-12-02T00:00:00Z"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("response does not state %s: %s", want, body)
		}
	}
}

func day() time.Time {
	return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
}

// Fails if a dimensioned query returns one ungrouped scalar instead of one
// bucket per dimension value, or drops the requested dimension names.
func TestDimensionedQueryGroupsByRequestedDimensions(t *testing.T) {
	runner := &recordingRunner{rows: [][]string{{"shop-1", "0.5"}, {"shop-2", "1"}, {"unknown", ""}}}
	api := newAPI(t, runner)

	result, err := api.Query(context.Background(), queryapi.Request{
		Metric: "product_exposure_click_rate", From: day(), To: day().Add(24 * time.Hour),
		Dimensions: []string{"shop_id"},
	})
	if err != nil {
		t.Fatalf("dimensioned Query: %v", err)
	}
	if result.Value != nil {
		t.Fatalf("grouped result also carried a scalar value: %v", *result.Value)
	}
	if len(result.Dimensions) != 1 || result.Dimensions[0] != "shop_id" {
		t.Fatalf("dimensions = %v, want [shop_id]", result.Dimensions)
	}
	if len(result.Groups) != 3 {
		t.Fatalf("groups = %+v, want 3 buckets", result.Groups)
	}
	if result.Groups[0].Dimensions["shop_id"] != "shop-1" || result.Groups[0].Value == nil || *result.Groups[0].Value != 0.5 {
		t.Fatalf("first group = %+v", result.Groups[0])
	}
	if result.Groups[2].Dimensions["shop_id"] != "unknown" || result.Groups[2].Value != nil {
		t.Fatalf("empty aggregate bucket = %+v, want null value", result.Groups[2])
	}
	statements := runner.statements()
	if len(statements) != 1 {
		t.Fatalf("sent %d statements, want 1", len(statements))
	}
	for _, want := range []string{"GROUP BY", "ProductExposed", "occurred_at >= '2026-12-01T00:00:00Z'"} {
		if !strings.Contains(statements[0], want) {
			t.Fatalf("grouped statement missing %q: %s", want, statements[0])
		}
	}
	if strings.Contains(statements[0], ";") {
		t.Fatalf("grouped statement carries a second statement: %s", statements[0])
	}
}

// Fails if any reviewed metric declares a dimension without a grouped
// projection, or if a grouped statement loses its GROUP BY.
func TestEveryDeclaredDimensionHasAGroupedProjection(t *testing.T) {
	api := newAPI(t, &recordingRunner{rows: [][]string{}})
	for name, definition := range queryapi.Catalog() {
		if len(definition.Dimensions) == 0 {
			t.Fatalf("%s declares no dimensions", name)
		}
		for _, dimensions := range [][]string{definition.Dimensions, definition.Dimensions[:1]} {
			runner := &recordingRunner{rows: [][]string{}}
			api := newAPI(t, runner)
			result, err := api.Query(context.Background(), queryapi.Request{
				Metric: name, From: day(), To: day().Add(24 * time.Hour), Dimensions: dimensions,
			})
			if err != nil {
				t.Fatalf("%s dimensions %v: %v", name, dimensions, err)
			}
			if len(result.Dimensions) != len(dimensions) {
				t.Fatalf("%s dimensions = %v, want %v", name, result.Dimensions, dimensions)
			}
			if len(result.Groups) != 0 {
				t.Fatalf("%s empty rows produced groups %+v", name, result.Groups)
			}
			statements := runner.statements()
			if len(statements) != 1 || !strings.Contains(statements[0], "GROUP BY") {
				t.Fatalf("%s dimensions %v did not build a grouped query: %v", name, dimensions, statements)
			}
		}
	}
	_ = api
}

// Fails if the HTTP surface still rejects a valid dimensioned query or omits
// the requested dimension list from the response.
func TestHandlerAnswersDimensionedQuery(t *testing.T) {
	runner := &recordingRunner{rows: [][]string{{"shop-1", "0.5"}}}
	api := newAPI(t, runner)
	handler := queryapi.HTTPHandler(api)
	req := httptest.NewRequest(http.MethodGet,
		"/v1/metrics/product_exposure_click_rate?from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z&dimensions=shop_id", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dimensioned request = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{`"dimensions":["shop_id"]`, `"groups":[`, `"shop_id":"shop-1"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("response missing %s: %s", want, body)
		}
	}
}

// Fails if an undeclared dimension is silently accepted. The check exists; this
// pins that a dimensioned query still runs it before grouping.
func TestAnUndeclaredDimensionIsRefused(t *testing.T) {
	api := newAPI(t, &recordingRunner{})
	if _, err := api.Query(context.Background(), queryapi.Request{
		Metric: "product_exposure_click_rate", From: day(), To: day().Add(24 * time.Hour),
		Dimensions: []string{"not_a_dimension"},
	}); !errors.Is(err, queryapi.ErrUnknownDimension) {
		t.Fatalf("an undeclared dimension was accepted: %v", err)
	}
}

// Fails if the window is built with RFC3339 (whole seconds). occurred_at is
// stored as the RFC3339Nano text Go marshals time.Time to, where "…:00.5Z"
// sorts before "…:00Z" because '.' < 'Z'. A boundary built without fractional
// precision therefore excludes the events in its own first second.
func TestTheWindowKeepsFractionalPrecision(t *testing.T) {
	runner := &recordingRunner{rows: [][]string{{"1"}}}
	api := newAPI(t, runner)
	from := time.Date(2026, 12, 1, 0, 0, 0, 500_000_000, time.UTC)

	if _, err := api.Query(context.Background(), queryapi.Request{
		Metric: "ai_tokens", From: from, To: from.Add(time.Hour),
	}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	sql := runner.statements()[0]
	if !strings.Contains(sql, "2026-12-01T00:00:00.5Z") {
		t.Fatalf("the window dropped fractional seconds:\n%s", sql)
	}
}

// Fails if sample_count is not returned alongside a scalar value when asked.
func TestScalarQueryIncludesSampleCount(t *testing.T) {
	runner := &scriptedRunner{responses: [][][]string{
		{{"0.75"}},
		{{"4"}},
	}}
	api := newAPIWithRunner(t, runner)
	result, err := api.Query(context.Background(), queryapi.Request{
		Metric: "ai_request_success_rate", From: day(), To: day().Add(24 * time.Hour),
		IncludeSampleCount: true,
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if result.SampleCount == nil || *result.SampleCount != 4 {
		t.Fatalf("sample_count = %v, want 4", result.SampleCount)
	}
	if result.Quality != "provisional" || result.Unit != "ratio" || result.Label == "" {
		t.Fatalf("metadata missing: %+v", result)
	}
	if len(runner.statements()) != 2 {
		t.Fatalf("sent %d statements, want value + sample_count", len(runner.statements()))
	}
}


// Fails if grouped rows omit the sample-count column when asked.
func TestGroupedQueryIncludesSampleCount(t *testing.T) {
	runner := &scriptedRunner{responses: [][][]string{
		{{"shop-1", "0.5", "7"}, {"shop-2", "", "0"}},
	}}
	api := newAPIWithRunner(t, runner)
	result, err := api.Query(context.Background(), queryapi.Request{
		Metric: "product_exposure_click_rate", From: day(), To: day().Add(24 * time.Hour),
		Dimensions: []string{"shop_id"}, IncludeSampleCount: true,
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(result.Groups) != 2 || result.Groups[0].SampleCount == nil || *result.Groups[0].SampleCount != 7 {
		t.Fatalf("groups = %+v", result.Groups)
	}
	if result.Groups[1].Value != nil || result.Groups[1].SampleCount == nil || *result.Groups[1].SampleCount != 0 {
		t.Fatalf("null bucket = %+v", result.Groups[1])
	}
	if !strings.Contains(runner.statements()[0], "sample_count") {
		t.Fatalf("grouped SQL missing sample_count: %s", runner.statements()[0])
	}
}

// Fails if a time series returns one scalar instead of aligned buckets.
func TestTimeseriesReturnsDailyBuckets(t *testing.T) {
	runner := &scriptedRunner{responses: [][][]string{
		{{"0.5"}}, {{"0.25"}},
	}}
	api := newAPIWithRunner(t, runner)
	result, err := api.Query(context.Background(), queryapi.Request{
		Metric: "ai_request_success_rate", From: day(), To: day().Add(48 * time.Hour),
		Granularity: "day",
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if result.Value != nil {
		t.Fatalf("timeseries also carried a scalar value")
	}
	if len(result.Timeseries) != 2 || result.Granularity != "day" {
		t.Fatalf("timeseries = %+v granularity=%q", result.Timeseries, result.Granularity)
	}
	if result.Timeseries[0].From != "2026-12-01T00:00:00Z" ||
		result.Timeseries[1].To != "2026-12-03T00:00:00Z" {
		t.Fatalf("buckets = %+v", result.Timeseries)
	}
	if result.Timeseries[1].Value == nil || *result.Timeseries[1].Value != 0.25 {
		t.Fatalf("second bucket = %+v", result.Timeseries[1])
	}
}

// Fails if the metadata endpoint omits reviewed metrics or dimensions.
func TestMetadataListsAllMetrics(t *testing.T) {
	runner := &scriptedRunner{}
	api := newAPIWithRunner(t, runner)
	handler := queryapi.HTTPHandler(api)
	req := httptest.NewRequest(http.MethodGet, "/v1/metrics", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		`"name":"ai_request_success_rate"`, `"label":"AI 请求成功率"`,
		`"quality":"provisional"`, `"sample_count_rule"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metadata missing %s: %s", want, body)
		}
	}
	if len(queryapi.CatalogMetadata()) != len(queryapi.Catalog()) {
		t.Fatalf("metadata count != catalogue count")
	}
}

// Fails if invalid granularity or unsupported combinations are accepted.
func TestInvalidGranularityIsRefused(t *testing.T) {
	runner := &scriptedRunner{}
	api := newAPIWithRunner(t, runner)
	if _, err := api.Query(context.Background(), queryapi.Request{
		Metric: "ai_tokens", From: day(), To: day().Add(24 * time.Hour),
		Granularity: "week",
	}); !errors.Is(err, queryapi.ErrInvalidGranularity) {
		t.Fatalf("bad granularity error = %v", err)
	}
	if _, err := api.Query(context.Background(), queryapi.Request{
		Metric: "ai_tokens", From: day(), To: day().Add(24 * time.Hour),
		Granularity: "day", Dimensions: []string{"model_id"},
	}); !errors.Is(err, queryapi.ErrInvalidGranularity) {
		t.Fatalf("dimensioned timeseries error = %v", err)
	}
}

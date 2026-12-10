package chaos_test

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Fails if an alert expression reads a series nothing produces.
//
// <p>An alert on a series that does not exist never fires, and a dashboard
// showing "no data" looks the same as a healthy service. The coverage test
// beside this one checks that an operational surface is mentioned; this one
// checks that the mention is real.
//
// <p>Three sources count as "produces it": a metric this repository declares
// (read out of the Go sources), a series the deployment's exporters provide
// (named below), and a series Prometheus itself provides (`up`).
func TestEveryAlertReadsAMetricThatExists(t *testing.T) {
	// Series an exporter provides. Named here so an alert that leans on one has
	// to say so; each is a series the kafka/rocketmq exporters publish.
	external := map[string]bool{
		"kafka_consumergroup_lag_sum": true,
		"rocketmq_consumer_backlog":   true,
		"rocketmq_dlq_messages_total": true,
		// Prometheus synthesises `up` for every scrape target.
		"up": true,
	}

	declared, families := declaredMetrics(t)

	for path, body := range alertRules(t) {
		for _, block := range splitAlerts(body, regexp.MustCompile(`(?m)^\s*- alert:\s*(\w+)`)) {
			expr := regexp.MustCompile(`(?m)expr:\s*\|?\s*(.+(?:\n\s{8,}.+)*)`).FindStringSubmatch(block)
			if expr == nil {
				continue
			}
			for _, series := range seriesRead(expr[1]) {
				if emitted(series, declared, families) || external[series] {
					continue
				}
				t.Errorf("%s: alert reads %q, which no code emits and no exporter provides:\n%s",
					path, series, strings.TrimSpace(expr[1]))
			}
		}
	}
}

// nameLiteral is a Prometheus metric declaration. A literal that ends in `_` is
// a family the code builds by concatenation (`"agent_langfuse_" + name + "_total"`);
// it contributes a prefix rather than a whole name.
var nameLiteral = regexp.MustCompile(`Name:\s*"([a-zA-Z_:][a-zA-Z0-9_:]*)"`)

// declaredMetrics reads every metric this repository declares, and the prefix
// families it builds dynamically.
func declaredMetrics(t *testing.T) (map[string]bool, []string) {
	t.Helper()
	declared := map[string]bool{}
	var families []string
	for _, root := range []string{"../../pkg", "../../services", "../../libs"} {
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			for _, match := range nameLiteral.FindAllStringSubmatch(string(raw), -1) {
				if strings.HasSuffix(match[1], "_") {
					families = append(families, match[1])
					continue
				}
				declared[match[1]] = true
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	if len(declared) == 0 {
		t.Fatal("found no metric declarations; the scan proved nothing")
	}
	sort.Strings(families)
	return declared, families
}

// emitted reports whether the series is produced: declared directly, by a
// declared histogram (which also publishes _bucket/_sum/_count), or by a
// dynamically built family.
func emitted(series string, declared map[string]bool, families []string) bool {
	if declared[series] {
		return true
	}
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		if strings.HasSuffix(series, suffix) && declared[strings.TrimSuffix(series, suffix)] {
			return true
		}
	}
	for _, family := range families {
		if strings.HasPrefix(series, family) {
			return true
		}
	}
	return false
}

// seriesRead returns the metric selectors in a PromQL expression. PromQL
// function names, aggregation keywords and label names are not selectors, so
// they are filtered out; what remains is the set of series the query touches.
func seriesRead(expr string) []string {
	// Label matchers and keywords can look like identifiers; drop them first.
	cleaned := regexp.MustCompile(`\{[^}]*\}`).ReplaceAllString(expr, " ")
	identifier := regexp.MustCompile(`[a-zA-Z_:][a-zA-Z0-9_:]*`)
	notASeries := map[string]bool{
		"rate": true, "sum": true, "increase": true, "histogram_quantile": true,
		"avg": true, "max": true, "min": true, "by": true, "le": true, "and": true,
		"or": true, "unless": true, "on": true, "group_left": true, "group_right": true,
		"expr": true, "for": true,
	}
	seen := map[string]bool{}
	var out []string
	for _, token := range identifier.FindAllString(cleaned, -1) {
		// A metric name carries an underscore; `5m`/`10m` durations do not, and
		// a bare word is a keyword or a unit.
		if notASeries[token] || !strings.Contains(token, "_") || seen[token] {
			continue
		}
		seen[token] = true
		out = append(out, token)
	}
	return out
}

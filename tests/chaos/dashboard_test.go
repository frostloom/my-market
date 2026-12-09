package chaos_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fails if a dashboard panel reads a series nothing produces.
//
// <p>The dashboard is the other half of the alert set: an alert that fires
// sends an operator to a panel, and a panel that reads a series that does not
// exist shows "no data" — which looks the same as a healthy service. This
// reuses the same rule as the alert check: a series counts when this repository
// declares it, a named exporter publishes it, or Prometheus provides `up`.
func TestEveryDashboardPanelReadsAMetricThatExists(t *testing.T) {
	declared, families := declaredMetrics(t)
	external := map[string]bool{
		"kafka_consumergroup_lag_sum": true,
		"rocketmq_consumer_backlog":   true,
		"rocketmq_dlq_messages_total": true,
		"up":                          true,
	}

	entries, err := os.ReadDir("../../ops/observability/dashboards")
	if err != nil {
		t.Fatalf("read dashboards: %v", err)
	}
	found := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		found++
		raw, err := os.ReadFile(filepath.Join("../../ops/observability/dashboards", entry.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		var dashboard struct {
			Panels []struct {
				Title   string `json:"title"`
				Targets []struct {
					Expr string `json:"expr"`
				} `json:"targets"`
			} `json:"panels"`
		}
		if err := json.Unmarshal(raw, &dashboard); err != nil {
			t.Fatalf("%s is not valid dashboard JSON: %v", entry.Name(), err)
		}
		for _, panel := range dashboard.Panels {
			for _, target := range panel.Targets {
				for _, series := range seriesRead(target.Expr) {
					if emitted(series, declared, families) || external[series] {
						continue
					}
					t.Errorf("%s panel %q reads %q, which no code emits and no exporter provides:\n%s",
						entry.Name(), panel.Title, series, target.Expr)
				}
			}
		}
	}
	if found == 0 {
		t.Fatal("no dashboard was found; the check proved nothing")
	}
}

// Fails if a dashboard is not valid Grafana JSON or has no panels. An empty
// dashboard is a link an alert points at that shows nothing.
func TestDashboardsHavePanels(t *testing.T) {
	entries, err := os.ReadDir("../../ops/observability/dashboards")
	if err != nil {
		t.Fatalf("read dashboards: %v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("../../ops/observability/dashboards", entry.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		var dashboard struct {
			Title  string `json:"title"`
			Panels []struct {
				ID int `json:"id"`
			} `json:"panels"`
		}
		if err := json.Unmarshal(raw, &dashboard); err != nil {
			t.Fatalf("%s is not valid JSON: %v", entry.Name(), err)
		}
		if dashboard.Title == "" {
			t.Errorf("%s has no title", entry.Name())
		}
		if len(dashboard.Panels) == 0 {
			t.Errorf("%s has no panels", entry.Name())
		}
	}
}

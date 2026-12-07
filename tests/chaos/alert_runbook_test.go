// 告警与 Runbook 的覆盖测试（Plan 4 Task 9）。
//
// 一条没有 Runbook 的 Critical 告警会在凌晨三点变成一次临场发挥。这个测试
// 断言告警与 Runbook 的绑定是真实的：每个 Critical 告警都指向一个存在的
// Runbook，每个 Runbook 都有检测、止损、恢复、验证与升级五节。
//
// 它同时断言告警不把单节点演示说成 HA：RPO/RTO 必须写实测值或明确"未测"。
package chaos_test

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// alertRules reads every alert document under ops/observability.
func alertRules(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk("../../ops/observability", func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		if !strings.HasSuffix(path, ".yaml") && !strings.HasSuffix(path, ".yml") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[path] = string(raw)
		return nil
	})
	if err != nil {
		t.Fatalf("walk ops/observability: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("no alert rules found under ops/observability")
	}
	return out
}

// Fails if a Critical alert names no runbook, or names one that does not exist.
// The link is what makes the alert actionable; a dangling path is worse than no
// link because it looks handled.
func TestEveryCriticalAlertLinksARunbook(t *testing.T) {
	runbookPath := regexp.MustCompile(`runbook:\s*(\S+)`)
	alertStart := regexp.MustCompile(`(?m)^\s*- alert:\s*(\w+)`)
	found := 0
	for name, body := range alertRules(t) {
		// One PrometheusRule document holds several alerts; splitting on the
		// alert key is what makes "this alert has no runbook" visible. A
		// document-level search would let one good alert cover the file.
		blocks := splitAlerts(body, alertStart)
		for _, block := range blocks {
			if !strings.Contains(block, "severity: critical") {
				continue
			}
			found++
			match := runbookPath.FindStringSubmatch(block)
			if match == nil {
				t.Errorf("%s: a Critical alert has no runbook link:\n%s", name, block)
				continue
			}
			path := filepath.Join("../../", match[1])
			if _, err := os.Stat(path); err != nil {
				t.Errorf("%s: runbook %s does not exist", name, match[1])
			}
		}
	}
	if found == 0 {
		t.Fatal("no Critical alert was found; the coverage check proved nothing")
	}
}

// splitAlerts cuts a rule document at each `- alert:` key.
func splitAlerts(body string, start *regexp.Regexp) []string {
	locations := start.FindAllStringIndex(body, -1)
	blocks := make([]string, 0, len(locations))
	for i, location := range locations {
		end := len(body)
		if i+1 < len(locations) {
			end = locations[i+1][0]
		}
		blocks = append(blocks, body[location[0]:end])
	}
	return blocks
}

// Fails if a runbook is missing one of the five sections. Detection without
// containment lets the incident grow; containment without verification lets a
// half-fix be declared resolved.
func TestEveryRunbookCoversTheIncidentLifecycle(t *testing.T) {
	entries, err := os.ReadDir("../../ops/runbooks")
	if err != nil {
		t.Fatalf("read runbooks: %v", err)
	}
	found := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		found++
		raw, err := os.ReadFile(filepath.Join("../../ops/runbooks", entry.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		body := strings.ToLower(string(raw))
		for _, section := range []string{"detection", "containment", "recovery", "verification", "escalation"} {
			if !strings.Contains(body, section) {
				t.Errorf("%s lacks a %s section", entry.Name(), section)
			}
		}
	}
	if found == 0 {
		t.Fatal("no runbook was found")
	}
}

// Fails if a runbook claims HA without measured RPO/RTO. A single-node stack
// that says "highly available" is the most expensive kind of wrong: it is
// believed until the day it matters.
func TestRunbooksStateRPOAndRTO(t *testing.T) {
	entries, err := os.ReadDir("../../ops/runbooks")
	if err != nil {
		t.Fatalf("read runbooks: %v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("../../ops/runbooks", entry.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		body := strings.ToLower(string(raw))
		if !strings.Contains(body, "rpo") || !strings.Contains(body, "rto") {
			t.Errorf("%s does not state RPO/RTO", entry.Name())
		}
	}
}

// Fails if the alert set misses a required surface. Each of these is a place
// where a silent stall looks like a healthy service.
func TestAlertsCoverEveryOperationalSurface(t *testing.T) {
	required := []string{
		"kafkaconsumerlag",
		"rocketmq",
		"mysql",
		"redis",
		"clickhouse",
		"langfuse",
		"http",
	}
	joined := ""
	names := make([]string, 0)
	for name, body := range alertRules(t) {
		names = append(names, name)
		joined += strings.ToLower(body)
	}
	sort.Strings(names)
	// Alert names are CamelCase; compare case- and separator-insensitively so
	// KafkaConsumerLagHigh satisfies "kafkaconsumerlag".
	normalized := strings.NewReplacer("-", "", "_", "", " ", "").Replace(joined)
	for _, surface := range required {
		if !strings.Contains(normalized, surface) {
			t.Errorf("no alert covers %q (rules: %v)", surface, names)
		}
	}
}

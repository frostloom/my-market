package main

import (
	"context"
	"testing"

	"github.com/frostloom/my-market/services/agent/agent"
)

func TestExecutableRoutingConfiguration(t *testing.T) {
	for _, tc := range []struct {
		mode      string
		min       float64
		wantError bool
	}{
		{"legacy", .80, false},
		{"jev_selective", .80, true},
		{"jev_selective", .90, false},
		{"model", .80, false},
		{"jev_hint", .80, false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			h := agent.NewHandler(nil, nil, nil, nil, nil, nil)
			err := configureRouting(h, tc.mode, false, tc.min)
			if (err != nil) != tc.wantError {
				t.Fatalf("mode %s threshold %.2f error=%v", tc.mode, tc.min, err)
			}
			if err == nil && h.RoutingMode() != agent.RoutingMode(tc.mode) {
				t.Fatalf("configured mode=%s", h.RoutingMode())
			}
		})
	}
}

func TestA2AConfigValidation(t *testing.T) {
	getter := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}
	for _, tc := range []struct {
		name      string
		env       map[string]string
		wantError bool
	}{
		{"default off", map[string]string{}, false},
		{"explicit off", map[string]string{"AGENT_A2A_ENABLED": "0"}, false},
		{"invalid enabled", map[string]string{"AGENT_A2A_ENABLED": "yes"}, true},
		{"enabled empty urls", map[string]string{"AGENT_A2A_ENABLED": "1"}, false},
		{"invalid interval", map[string]string{"AGENT_A2A_ENABLED": "1", "AGENT_SUBAGENTS_REFRESH_INTERVAL": "soon"}, true},
		{"zero interval", map[string]string{"AGENT_A2A_ENABLED": "1", "AGENT_SUBAGENTS_REFRESH_INTERVAL": "0s"}, true},
		{"negative interval", map[string]string{"AGENT_A2A_ENABLED": "1", "AGENT_SUBAGENTS_REFRESH_INTERVAL": "-1m"}, true},
		{"enabled unreachable url continues", map[string]string{
			"AGENT_A2A_ENABLED": "1",
			"AGENT_SUBAGENTS":   " http://127.0.0.1:1/a2a/knowledge , ",
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := agent.NewHandler(nil, nil, nil, nil, nil, nil)
			stop, err := configureSubagents(h, nil, getter(tc.env), "test-control-token")
			if (err != nil) != tc.wantError {
				t.Fatalf("configureSubagents error = %v, wantError %v", err, tc.wantError)
			}
			if err == nil {
				if stop == nil {
					t.Fatal("configureSubagents returned nil stop")
				}
				stop()
				stop()
			}
		})
	}
}

func TestExecutableObservabilityDefaultsOffAndValidatesEnabled(t *testing.T) {
	observer, err := configureObservability(context.Background(), func(string) string { return "" })
	if observer != nil || err != nil {
		t.Fatal("observability not default-off")
	}
	observer, err = configureObservability(context.Background(), func(key string) string {
		if key == "AGENT_LANGFUSE_ENABLED" {
			return "true"
		}
		return ""
	})
	if observer != nil || err == nil {
		t.Fatal("enabled configuration not validated")
	}
}

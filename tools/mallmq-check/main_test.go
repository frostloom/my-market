package main

import (
	"strings"
	"testing"
)

func TestFix1ProbeGuardsRejectBeforeSDK(t *testing.T) {
	for _, tt := range []struct{ name, endpoint, owner, project string }{
		{"owner", "127.0.0.1:28081", "wrong", "my-market-r4-verify"},
		{"project", "127.0.0.1:28081", owner, "my-market"},
		{"external", "example.org:28081", owner, "my-market-r4-verify"},
		{"lowport", "127.0.0.1:8081", owner, "my-market-r4-verify"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("MALLMQ_VERIFY_ENDPOINT", tt.endpoint)
			t.Setenv("R4_VERIFICATION_OWNER", tt.owner)
			t.Setenv("R4_VERIFICATION_PROJECT", tt.project)
			err := run()
			if err == nil || !strings.HasPrefix(err.Error(), "refuse endpoint:") {
				t.Fatalf("guard must fail before SDK/runtime: %v", err)
			}
		})
	}
}

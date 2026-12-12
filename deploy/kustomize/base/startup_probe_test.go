package base_test

import (
	"strings"
	"testing"
)

// Fails if a first-party Deployment has no startupProbe. Without one, a slow
// cold start is indistinguishable from a hang and liveness can restart a pod
// before it ever becomes ready.
func TestEveryDeploymentHasAStartupProbe(t *testing.T) {
	for file, body := range manifests(t, ".") {
		for _, document := range deploymentDocuments(body) {
			if !strings.Contains(document, "startupProbe:") {
				t.Errorf("%s: %s has no startupProbe", file, field(document, "name"))
			}
		}
	}
}

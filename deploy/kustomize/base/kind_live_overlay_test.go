package base_test

import (
	"strings"
	"testing"
)

// Fails if the live API acceptance overlay drifts from the two-workload shape
// the CI script builds for: only Edge and Trade Java images, MySQL, Keycloak
// and Mailpit run, and payment/refund stay on local mock channels.
func TestKindLiveOverlayKeepsTheMinimalLiveStack(t *testing.T) {
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	rendered, err := render(t, kubectl, "../overlays/kind-live")
	if err != nil {
		t.Fatalf("the kind-live overlay does not render: %v", err)
	}

	deployments := map[string]bool{}
	configFound := false
	for _, document := range documents(t, rendered) {
		if strings.Contains(document, "kind: Deployment") {
			name := field(document, "name")
			deployments[name] = true
		}
		if strings.Contains(document, "kind: ConfigMap") &&
			strings.Contains(document, "name: commerce-config\n") {
			configFound = true
			for _, want := range []string{
				"COMMERCE_PAYMENT_CHANNEL: mock",
				"COMMERCE_REFUND_CHANNEL: mock",
			} {
				if !strings.Contains(document, want) {
					t.Errorf("kind-live commerce-config is missing %q", want)
				}
			}
		}
	}
	for _, want := range []string{"commerce-edge", "trade-service", "mysql", "keycloak", "mailpit"} {
		if !deployments[want] {
			t.Errorf("kind-live overlay does not deploy %q", want)
		}
	}
	for _, unwanted := range []string{"commerce-core", "gateway", "billing", "mall-bff", "customer-web"} {
		if deployments[unwanted] {
			t.Errorf("kind-live overlay still deploys unrelated workload %q", unwanted)
		}
	}
	if !configFound {
		t.Fatal("kind-live overlay renders no commerce-config ConfigMap")
	}
	for _, want := range []string{
		"image: my-market/commerce-edge:local",
		"image: my-market/trade-service:local",
		"name: commerce-migrate",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("kind-live overlay is missing %q", want)
		}
	}
}

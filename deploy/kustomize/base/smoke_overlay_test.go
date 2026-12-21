// Kind 冒烟 overlay 的清单测试（Plan 4 Task 8 Step 6）。
//
// 冒烟 overlay 的存在意义是"让 base 的清单在真集群里跑起来"，所以它最容易
// 犯的错恰恰是悄悄地不再验证 base：用 patch 改探针、删掉 NetworkPolicy、或者
// 引入一个自己并不提供的依赖名。这些断言把这个 overlay 钉在"只加依赖"上。
package base_test

import (
	"regexp"
	"strings"
	"testing"
)

// Fails if the smoke overlay patches the workloads instead of adding the
// dependencies they assume. A patch here would mean the smoke verifies a
// manifest nobody deploys.
func TestTheSmokeOverlayAddsDependenciesWithoutPatchingWorkloads(t *testing.T) {
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	rendered, err := render(t, kubectl, "../overlays/kind")
	if err != nil {
		t.Fatalf("the kind overlay does not render: %v", err)
	}

	// Every workload the base defines is still present, unchanged in kind.
	for _, expected := range []string{
		"name: commerce-core", "name: commerce-edge", "name: trade-service",
		"name: commerce-migrate", "name: billing", "name: agent", "name: mall-bff",
		"name: behavior-collector",
	} {
		if !strings.Contains(rendered, expected) {
			t.Errorf("the kind overlay dropped %q; the smoke must verify the base's workloads", expected)
		}
	}
	// The properties the smoke exists to observe must survive the overlay.
	for _, property := range []string{
		"kind: PodDisruptionBudget",
		"kind: HorizontalPodAutoscaler",
		"kind: NetworkPolicy",
		"readOnlyRootFilesystem: true",
		"readinessProbe:",
		"livenessProbe:",
	} {
		if !strings.Contains(rendered, property) {
			t.Errorf("the kind overlay renders no %q; the smoke would not observe it", property)
		}
	}
	for _, job := range []string{"name: kafka-init", "name: analytics-connect-init"} {
		if !strings.Contains(rendered, job) {
			t.Errorf("the kind overlay renders no %q; the analytics/seckill smoke cannot start", job)
		}
	}
}

// Fails if a smoke dependency accepts connections from any pod in the cluster.
//
// Found while probing the live cluster: a pod labelled np-probe could open a TCP
// connection to mysql:3306 and rocketmq-proxy:8081. The base's policies select
// the three workloads, so an unlabelled pod cannot reach them — but a pod with
// no policy at all accepts every connection, and the dependency pods had none.
// "The services are isolated" was true; "the database is isolated" was not.
func TestEverySmokeDependencyIsSelectedByADenyByDefaultPolicy(t *testing.T) {
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	rendered, err := render(t, kubectl, "../overlays/kind")
	if err != nil {
		t.Fatalf("the kind overlay does not render: %v", err)
	}
	// The dependency workloads the smoke runs, by pod label.
	dependencies := []string{
		"mysql", "keycloak", "mailpit", "rocketmq-namesrv", "rocketmq-broker", "rocketmq-proxy",
		"redis", "kafka", "clickhouse", "kafka-connect",
	}
	var policies []string
	for _, document := range documents(t, rendered) {
		if strings.Contains(document, "kind: NetworkPolicy") {
			policies = append(policies, document)
		}
	}
	for _, dependency := range dependencies {
		selected := false
		for _, policy := range policies {
			// A policy selects it when its podSelector names this label and it
			// declares an Ingress type — a policy with only Egress leaves
			// inbound connections open.
			if strings.Contains(policy, "app.kubernetes.io/name: "+dependency+"\n") &&
				strings.Contains(policy, "- Ingress") {
				selected = true
				break
			}
		}
		if !selected {
			t.Errorf("%s has no deny-by-default ingress policy; any pod in the cluster can connect to it", dependency)
		}
	}
}

// Fails if an Ingress routes to a workload whose NetworkPolicy does not admit
// the ingress controller.
//
// Found in the live canary run: the canary overlay adds two Ingresses pointing
// at trade-service and trade-service-canary. The canary workload's own policy
// admits ingress-nginx; the stable one did not — its base policy allows only
// commerce-edge and mall-bff. The result was a correct-looking Ingress and a
// 504 on every request, with the ingress controller logging "upstream timed
// out" and no hint that a policy was the cause. An Ingress is a claim that the
// controller can reach the backend; this test checks that claim.
func TestEveryIngressBackendAdmitsTheIngressController(t *testing.T) {
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	for _, overlay := range []string{"../overlays/canary", "../overlays/kind"} {
		rendered, err := render(t, kubectl, overlay)
		if err != nil {
			t.Fatalf("render %s: %v", overlay, err)
		}
		// Service name → the pod label its selector uses.
		services := map[string]string{}
		for _, document := range documents(t, rendered) {
			if !strings.Contains(document, "kind: Service") {
				continue
			}
			name := field(document, "name")
			if selector := regexp.MustCompile(`(?s)selector:\s*\n\s*app\.kubernetes\.io/name:\s*(\S+)`).
				FindStringSubmatch(document); selector != nil {
				services[name] = selector[1]
			}
		}
		// Pod label → whether some policy admits ingress-nginx to it.
		admitsController := map[string]bool{}
		for _, document := range documents(t, rendered) {
			if !strings.Contains(document, "kind: NetworkPolicy") {
				continue
			}
			selected := regexp.MustCompile(`(?m)^\s*app\.kubernetes\.io/name:\s*(\S+)\s*$`).FindStringSubmatch(document)
			if selected == nil {
				continue
			}
			if strings.Contains(document, "kubernetes.io/metadata.name: ingress-nginx") {
				admitsController[selected[1]] = true
			}
		}

		for _, document := range documents(t, rendered) {
			if !strings.Contains(document, "kind: Ingress") {
				continue
			}
			for _, backend := range regexp.MustCompile(`(?s)backend:\s*\n\s*service:\s*\n\s*name:\s*(\S+)`).
				FindAllStringSubmatch(document, -1) {
				label, known := services[backend[1]]
				if !known {
					continue
				}
				if !admitsController[label] {
					t.Errorf("%s: Ingress %s routes to Service %s (pods labelled %s), but no policy admits the ingress controller to those pods; every request will time out",
						overlay, field(document, "name"), backend[1], label)
				}
			}
		}
	}
}

// Fails if the smoke overlay's services are not the names the base ConfigMap
// resolves. The base deliberately uses short names; this pins the other half of
// that contract, so a rename on either side fails here rather than as
// UnknownHostException inside a pod.
func TestTheSmokeOverlayProvidesTheNamesTheBaseResolves(t *testing.T) {
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	rendered, err := render(t, kubectl, "../overlays/kind")
	if err != nil {
		t.Fatalf("the kind overlay does not render: %v", err)
	}
	// The dependency names the base names, and the DB host the overlay's Secret
	// carries. Each must be a Service in this same render.
	for _, service := range []string{
		"mysql", "keycloak", "rocketmq-proxy", "rocketmq-namesrv", "rocketmq-broker",
		"redis", "kafka", "clickhouse",
	} {
		found := false
		for _, document := range documents(t, rendered) {
			if strings.Contains(document, "kind: Service") &&
				strings.Contains(document, "name: "+service+"\n") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("the base resolves %q but the kind overlay renders no Service with that name", service)
		}
	}
}

// Fails if the Kind overlay stops selecting local payment/refund channels or
// starts auto-shipping physical parcels. Local live acceptance needs mock
// payment and mock refund to close the paid/refund chain, while shipping stays
// none so the merchant hand-over path is exercised as the merchant's action.
func TestKindOverlaySelectsLocalPaymentAndRefundChannels(t *testing.T) {
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	rendered, err := render(t, kubectl, "../overlays/kind")
	if err != nil {
		t.Fatalf("the kind overlay does not render: %v", err)
	}
	found := false
	for _, document := range documents(t, rendered) {
		if strings.Contains(document, "kind: ConfigMap") &&
			strings.Contains(document, "name: commerce-config\n") {
			found = true
			for _, want := range []string{
				"COMMERCE_PAYMENT_CHANNEL: mock",
				"COMMERCE_REFUND_CHANNEL: mock",
				"COMMERCE_SHIPPING_CHANNEL: none",
			} {
				if !strings.Contains(document, want) {
					t.Errorf("kind commerce-config is missing %q", want)
				}
			}
		}
	}
	if !found {
		t.Fatal("kind overlay renders no commerce-config ConfigMap")
	}
	base := readFile(t, "configmap.yaml")
	for _, stay := range []string{
		`COMMERCE_PAYMENT_CHANNEL: "none"`,
		`COMMERCE_REFUND_CHANNEL: "none"`,
		`COMMERCE_SHIPPING_CHANNEL: "none"`,
	} {
		if !strings.Contains(base, stay) {
			t.Errorf("base configmap no longer keeps the dark default %s", stay)
		}
	}
}

// Fails if trade-service cannot reach the coupon ledger in a rendered cluster
// or diverges from the database Secret's connection settings. The review,
// coupon and seckill-operations controllers are conditional on the ledger URL
// and password; taking URL, username and password from commerce-db keeps the
// ledger aligned with the runtime database host, credentials and TLS policy.
func TestTradeServiceReceivesCouponLedgerConfiguration(t *testing.T) {
	configMap := readFile(t, "configmap.yaml")
	for _, key := range []string{
		"COMMERCE_COUPONS_LEDGER_URL:",
		"COMMERCE_COUPONS_LEDGER_USERNAME:",
	} {
		if strings.Contains(configMap, key) {
			t.Errorf("base configmap must not hardcode %s; it belongs in commerce-db", key)
		}
	}
	rendered := ""
	for _, body := range manifests(t, ".") {
		for _, document := range deploymentDocuments(body) {
			if field(document, "name") == "trade-service" {
				rendered = document
			}
		}
	}
	if rendered == "" {
		t.Fatal("trade-service Deployment not found")
	}
	for _, env := range []struct {
		name      string
		secretKey string
	}{
		{"COMMERCE_COUPONS_LEDGER_URL", "url"},
		{"COMMERCE_COUPONS_LEDGER_USERNAME", "username"},
		{"COMMERCE_COUPONS_LEDGER_PASSWORD", "password"},
	} {
		want := "- name: " + env.name + "\n" +
			"              valueFrom:\n" +
			"                secretKeyRef:\n" +
			"                  name: commerce-db\n" +
			"                  key: " + env.secretKey
		if !strings.Contains(rendered, want) {
			t.Errorf("trade-service does not read %s from commerce-db/%s", env.name, env.secretKey)
		}
	}
}

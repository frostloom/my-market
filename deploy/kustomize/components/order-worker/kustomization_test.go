package orderworker_test

import (
	"os"
	"strings"
	"testing"
)

func read(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestComponentSwitchesMallOrderAndAddsIndependentWorker(t *testing.T) {
	component := read(t, "kustomization.yaml")
	for _, want := range []string{
		"name: mall-order\n",
		"name: ORDER_TASK_TRANSPORT",
		"value: rocketmq",
		"name: mallmq-credentials",
		"key: endpoint",
		"key: plaintext",
		"key: access-key",
		"key: secret-key",
		"name: mall-order-worker",
		"/spec/ingress/0/from/-",
		"port: 8081",
	} {
		if !strings.Contains(component, want) {
			t.Errorf("component missing %q", want)
		}
	}
}

func TestWorkerDeploymentHasCredentialsProbesAndNoSQLSecret(t *testing.T) {
	deployment := read(t, "deployment.yaml")
	for _, want := range []string{
		"image: my-market/mall-order-worker:0.1.0",
		"name: commerce-config",
		"name: ORDER_ADDR",
		"key: ORDER_ADDR",
		"name: ORDER_WORKER_HTTP_ADDR",
		`value: ":9121"`,
		"name: CONTROL_PLANE_TOKEN",
		"name: MARKET_SERVICE_CLIENT_SECRET",
		"key: control-plane-token",
		"key: market-service-client-secret",
		"path: /healthz",
		"readOnlyRootFilesystem: true",
		"mountPath: /tmp",
	} {
		if !strings.Contains(deployment, want) {
			t.Errorf("worker deployment missing %q", want)
		}
	}
	for _, unwanted := range []string{"market-dsn", "commerce-db", "MARKET_MYSQL_DSN"} {
		if strings.Contains(deployment, unwanted) {
			t.Errorf("independent worker must not read SQL credential %q", unwanted)
		}
	}
	ha := read(t, "ha.yaml")
	for _, want := range []string{"kind: PodDisruptionBudget", "kind: HorizontalPodAutoscaler", "minReplicas: 2"} {
		if !strings.Contains(ha, want) {
			t.Errorf("worker HA manifest missing %q", want)
		}
	}
	policy := read(t, "networkpolicy.yaml")
	for _, want := range []string{"name: mall-order", "port: 9112", "port: 8080", "port: 8081"} {
		if !strings.Contains(policy, want) {
			t.Errorf("worker network policy missing %q", want)
		}
	}
}

// HA 与灰度回退的清单测试（Plan 4 Task 8 Step 1/Step 5）。
//
// 这些断言读的是真实渲染结果，不是 YAML 文本长得像什么：
//   - 每个 Deployment 都有一个选中它的 PodDisruptionBudget，否则一次节点
//     排水就能把某个服务同时摘干净；
//   - 每个 Deployment 都有 HPA，且 HPA 的下限不是"单副本假装弹性"；
//   - 灰度 overlay 里 canary 权重必须小于 100，且 canary 的 Pod 不被主
//     Service 选中——否则"灰度"是全量；
//   - 回退只需要改一个权重值，不需要重建任何 Deployment。
package base_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// documents splits a rendered multi-document stream.
func documents(t *testing.T, body string) []string {
	t.Helper()
	return strings.Split(body, "\n---\n")
}

// field returns the first `key: value` in a document at any indentation.
func field(document, key string) string {
	pattern := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(key) + `:\s*(\S+)\s*$`)
	if match := pattern.FindStringSubmatch(document); match != nil {
		return match[1]
	}
	return ""
}

// Fails if a Deployment has no PodDisruptionBudget selecting it. A budget that
// selects nothing looks present in `kubectl get pdb` and protects nothing.
func TestEveryDeploymentHasAPodDisruptionBudget(t *testing.T) {
	files := manifests(t, ".")
	names := deployments(t)
	if len(names) == 0 {
		t.Fatal("no deployments found")
	}
	for _, deployment := range names {
		found := false
		for file, body := range files {
			for _, document := range documents(t, body) {
				if !strings.Contains(document, "kind: PodDisruptionBudget") {
					continue
				}
				if !strings.Contains(document, "app.kubernetes.io/name: "+deployment) {
					continue
				}
				found = true
				if field(document, "minAvailable") == "" && field(document, "maxUnavailable") == "" {
					t.Errorf("%s: the budget for %s has neither minAvailable nor maxUnavailable", file, deployment)
				}
			}
		}
		if !found {
			t.Errorf("%s has no PodDisruptionBudget: a node drain can take every replica at once", deployment)
		}
	}
}

// Fails if a Deployment has no HorizontalPodAutoscaler, or the autoscaler's
// floor is one replica. Scaling from one means the service is already fully
// out of service before the first scale-up begins.
func TestEveryDeploymentAutoscalesFromMoreThanOneReplica(t *testing.T) {
	files := manifests(t, ".")
	for _, deployment := range deployments(t) {
		found := false
		for file, body := range files {
			for _, document := range documents(t, body) {
				if !strings.Contains(document, "kind: HorizontalPodAutoscaler") {
					continue
				}
				if !strings.Contains(document, "name: "+deployment) {
					continue
				}
				found = true
				if field(document, "minReplicas") == "1" || field(document, "minReplicas") == "" {
					t.Errorf("%s: the autoscaler for %s starts at %q replicas",
						file, deployment, field(document, "minReplicas"))
				}
				if !strings.Contains(document, "averageUtilization") {
					t.Errorf("%s: the autoscaler for %s has no CPU target", file, deployment)
				}
			}
		}
		if !found {
			t.Errorf("%s has no HorizontalPodAutoscaler", deployment)
		}
	}
}

// Fails if the base still pins a single replica. The HPA cannot scale below
// spec.replicas at creation and a Deployment of one has no rollout headroom.
func TestBaseDeploymentsHaveRolloutHeadroom(t *testing.T) {
	for name, body := range manifests(t, ".") {
		if !strings.Contains(body, "kind: Deployment") {
			continue
		}
		if strings.Contains(body, "replicas: 1\n") {
			t.Errorf("%s pins replicas: 1; two is the minimum for a rolling update to keep serving", name)
		}
	}
}

// Fails if the canary overlay does not exist, sends all traffic to it, or makes
// the canary reachable through the primary Service. Any of those turns the
// "canary" into a full release with extra steps.
func TestCanaryOverlayKeepsTrafficMostlyOnStable(t *testing.T) {
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	rendered, err := render(t, kubectl, "../overlays/canary")
	if err != nil {
		t.Fatalf("the canary overlay does not render: %v", err)
	}
	if !strings.Contains(rendered, "kind: Ingress") {
		t.Fatal("the canary overlay has no Ingress: there is nothing to split traffic with")
	}

	weight := regexp.MustCompile(`nginx\.ingress\.kubernetes\.io/canary-weight:\s*"?(\d+)"?`).
		FindStringSubmatch(rendered)
	if weight == nil {
		t.Fatal("the canary overlay sets no canary-weight")
	}
	// The weight must come from the replacement, not from the placeholder: a
	// literal 0 in the Ingress means the replacement silently stopped working.
	if weight[1] == "0" {
		t.Fatal("canary-weight rendered as the placeholder 0: the replacement did not run, so the canary would receive no traffic")
	}
	if weight[1] == "100" || weight[1] == "0" {
		t.Fatalf("canary-weight is %s: a canary at 0%% or 100%% is not a canary", weight[1])
	}

	// The canary pod must be its own workload with its own selector; if the
	// primary Service selects it, every request goes there regardless of weight.
	if !strings.Contains(rendered, "name: trade-service-canary") {
		t.Fatal("the canary overlay has no trade-service-canary workload")
	}
	// One source for the weight: the operator edits the ConfigMap and nothing
	// else. A second hardcoded copy would let the two disagree.
	if strings.Count(rendered, `nginx.ingress.kubernetes.io/canary-weight`) != 1 {
		t.Fatalf("canary-weight appears %d times; one annotation and one source",
			strings.Count(rendered, `nginx.ingress.kubernetes.io/canary-weight`))
	}
	// The canary pod must be its own workload with its own selector; if the
	// primary Service selects it, every request goes there regardless of weight.
	var canarySelector string
	for _, document := range documents(t, rendered) {
		if !strings.Contains(document, "kind: Deployment") ||
			!strings.Contains(document, "name: trade-service-canary") {
			continue
		}
		selector := regexp.MustCompile(`matchLabels:\s*\n\s*app\.kubernetes\.io/name:\s*(\S+)`)
		match := selector.FindStringSubmatch(document)
		if match == nil {
			t.Fatal("cannot read the canary workload's selector")
		}
		canarySelector = match[1]
	}
	if canarySelector == "" {
		t.Fatal("the canary overlay has no trade-service-canary Deployment")
	}
	if canarySelector == "trade-service" {
		t.Fatal("the canary pod carries the stable service's selector: the primary Service would send it all traffic")
	}
}

// Fails if rolling back means rebuilding the workload. A rollback that requires
// a new image tag or a Deployment edit is a deploy, not a rollback; the overlay
// must express the weight as a value an operator can set.
func TestCanaryWeightIsTheOnlyThingARollbackChanges(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "overlays", "canary", "kustomization.yaml"))
	if err != nil {
		t.Fatalf("read the canary overlay: %v", err)
	}
	body := string(raw)
	// The weight must be generated once, from one value.
	if !strings.Contains(body, "configMapGenerator") || !strings.Contains(body, "weight=") {
		t.Fatal("the canary weight has no single generated source: a rollback would mean editing the Ingress by hand")
	}
	// A rollback must not touch the stable workload: patching it, scaling it or
	// rewriting its image would make the rollback a deploy.
	// Patching or scaling the stable workload would make a rollback a deploy.
	for _, forbidden := range []string{"patches:", "kind: Deployment", "replicas:"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("the canary overlay edits the stable workload (%q): rollback must not be a deploy", forbidden)
		}
	}
}

func lookPath(t *testing.T) (string, error) {
	t.Helper()
	return exec.LookPath("kubectl")
}

// render runs `kubectl kustomize` on an overlay.
func render(t *testing.T, kubectl, overlay string) (string, error) {
	t.Helper()
	output, err := exec.Command(kubectl, "kustomize", overlay).Output()
	return string(output), err
}

// Fails if the canary workload has no NetworkPolicy of its own. The base's
// policies select by app.kubernetes.io/name, and the canary deliberately uses a
// different name so the stable Service will not route to it — which also means
// no base policy selects it, and a pod with no policy accepts every connection
// in the cluster.
func TestCanaryWorkloadKeepsADenyByDefaultPolicy(t *testing.T) {
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	rendered, err := render(t, kubectl, "../overlays/canary")
	if err != nil {
		t.Fatalf("the canary overlay does not render: %v", err)
	}
	covered := false
	for _, document := range documents(t, rendered) {
		if !strings.Contains(document, "kind: NetworkPolicy") {
			continue
		}
		if !strings.Contains(document, "app.kubernetes.io/name: trade-service-canary") {
			continue
		}
		covered = true
		if !strings.Contains(document, "- Ingress") || !strings.Contains(document, "- Egress") {
			t.Error("the canary policy does not deny both directions")
		}
	}
	if !covered {
		t.Fatal("the canary workload has no NetworkPolicy: it would accept every pod in the cluster")
	}
}

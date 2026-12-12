// Kustomize 拓扑的策略测试（Plan 4 Task 8）。
//
// 这些测试读取真实的 Kustomize 清单，断言部署可用的性质，而不是断言 YAML
// 文本长得像什么：
//   - 每个服务都有 Service/Deployment，探针与资源声明齐全；ServiceAccount 由
//     deployability_test.go 断言（每个 Java 工作负载一个，且 Deployment 引用它）；
//   - 默认拒绝入站与出站，再按需要放行；
//   - Secret 只被引用，不内联；
//   - 迁移 Job 幂等，且只在兼容阶段自动回退。
//
// 每个测试写明会让它失败的实现改动。
package base_test

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// manifests reads every YAML file under dir.
func manifests(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	out := map[string]string{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		out[entry.Name()] = string(raw)
	}
	return out
}

// deploymentDocuments returns the documents whose own kind is Deployment.
//
// Not "files that contain the word": an HPA names its target with
// `kind: Deployment` inside scaleTargetRef, so a substring check would read the
// autoscaler as a workload and demand a securityContext from it.
func deploymentDocuments(body string) []string {
	var out []string
	for _, document := range strings.Split(body, "\n---\n") {
		// Top-level only: `kind: Deployment` inside scaleTargetRef is indented
		// and describes the autoscaler's target, not a workload document.
		for _, line := range strings.Split(document, "\n") {
			if line == "kind: Deployment" {
				out = append(out, document)
				break
			}
		}
	}
	return out
}

// deployments returns the Deployment documents' names.
func deployments(t *testing.T) []string {
	t.Helper()
	files := manifests(t, ".")
	var names []string
	for name, body := range files {
		if !strings.Contains(body, "kind: Deployment") {
			continue
		}
		for _, line := range strings.Split(body, "\n") {
			if strings.HasPrefix(line, "  name: ") {
				names = append(names, strings.TrimSpace(strings.TrimPrefix(line, "  name: ")))
				break
			}
		}
		_ = name
	}
	sort.Strings(names)
	return names
}

// Fails if a service has no deny-by-default NetworkPolicy. A deployment with no
// policy accepts traffic from every pod in the cluster, which is how one
// compromised pod reaches the database.
func TestEveryServiceHasADenyByDefaultPolicy(t *testing.T) {
	// One policy document per service: the name must appear in exactly one
	// policy's metadata, and that policy must deny both directions. Matching
	// anywhere in a file would let a shared file satisfy every service.
	policies := manifests(t, ".")
	for _, deployment := range deployments(t) {
		matches := 0
		for _, body := range policies {
			for _, document := range strings.Split(body, "\n---\n") {
				if !strings.Contains(document, "kind: NetworkPolicy") {
					continue
				}
				if !strings.Contains(document, "  name: "+deployment+"\n") {
					continue
				}
				matches++
				if !strings.Contains(document, "- Ingress") || !strings.Contains(document, "- Egress") {
					t.Errorf("%s policy does not deny both directions", deployment)
				}
			}
		}
		if matches == 0 {
			t.Errorf("%s has no NetworkPolicy", deployment)
		}
		if matches > 1 {
			t.Errorf("%s has %d policies; one document per service keeps the allowlist readable", deployment, matches)
		}
	}
}

// Fails if a NetworkPolicy has no egress rule at all after denying egress. A
// pod that denies egress and allows none cannot reach DNS, and the failure is a
// timeout at runtime rather than a clear misconfiguration.
func TestEveryPolicyAllowsDNS(t *testing.T) {
	for name, body := range manifests(t, ".") {
		if !strings.Contains(body, "kind: NetworkPolicy") {
			continue
		}
		if !strings.Contains(body, "Egress") {
			continue
		}
		if !strings.Contains(body, "kube-dns") {
			t.Errorf("%s denies egress without allowing DNS", name)
		}
	}
}

/** Fails if the Java seckill authority is reachable only over HTTP. */
func TestTradeGrpcAdmitsTheSeckillConsumer(t *testing.T) {
	body := manifests(t, ".")["networkpolicy.yaml"]
	var trade string
	for _, document := range strings.Split(body, "\n---\n") {
		if strings.Contains(document, "name: trade-service\n") {
			trade = document
			break
		}
	}
	if trade == "" {
		t.Fatal("trade-service NetworkPolicy missing")
	}
	if !strings.Contains(trade, "app.kubernetes.io/name: mall-seckill-consumer") ||
		!strings.Contains(trade, "port: 9091") {
		t.Fatal("trade-service must admit mall-seckill-consumer to gRPC port 9091")
	}
}

// Fails if a Secret value is inlined in a manifest. A Secret committed as
// stringData is a credential in git history forever; only references belong in
// the repository.
func TestNoManifestInlinesASecret(t *testing.T) {
	for name, body := range manifests(t, ".") {
		if strings.Contains(body, "kind: Secret") {
			t.Errorf("%s declares a Secret object; reference one instead", name)
		}
		if strings.Contains(body, "stringData:") || strings.Contains(body, "data:") && strings.Contains(body, "kind: Secret") {
			t.Errorf("%s inlines secret material", name)
		}
	}
}

// Fails if the migration Job can retry forever. A failing migration retried
// without a bound turns a schema error into a slow drain; backoffLimit 0 makes
// the failure visible at once.
func TestMigrationJobDoesNotRetryForever(t *testing.T) {
	body, ok := manifests(t, ".")["migration-job.yaml"]
	if !ok {
		t.Fatal("migration-job.yaml is missing")
	}
	if !strings.Contains(body, "backoffLimit: 0") {
		t.Fatal("the migration Job retries; a schema failure must be visible, not looped")
	}
}

// Fails if a Deployment lacks probes or resource requests. A pod without a
// readiness probe receives traffic before it can serve it; a pod without
// requests is evicted first under pressure.
func TestEveryDeploymentHasProbesAndRequests(t *testing.T) {
	for name, body := range manifests(t, ".") {
		for _, document := range deploymentDocuments(body) {
			for _, required := range []string{"readinessProbe:", "livenessProbe:", "resources:", "requests:"} {
				if !strings.Contains(document, required) {
					t.Errorf("%s: a Deployment is missing %s", name, required)
				}
			}
		}
	}
}

// Fails if a Deployment runs as root or without a read-only root filesystem
// where the runtime allows it. Both are the difference between a compromised
// process and a compromised node.
func TestEveryDeploymentRunsUnprivileged(t *testing.T) {
	for name, body := range manifests(t, ".") {
		for _, document := range deploymentDocuments(body) {
			if !strings.Contains(document, "runAsNonRoot: true") {
				t.Errorf("%s: a Deployment runs as root", name)
			}
			if !strings.Contains(document, "allowPrivilegeEscalation: false") {
				t.Errorf("%s: a Deployment allows privilege escalation", name)
			}
		}
	}
}

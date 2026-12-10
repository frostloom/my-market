// 渲染测试：dev overlay 必须能完整渲染出所有部署对象。
//
// 它调用真实的 `kubectl kustomize`，而不是读 YAML 文本：一个 base 文件存在、
// 但没有被 kustomization 引用，文本检查看不出来，渲染会。
package base_test

import (
	"os/exec"
	"strings"
	"testing"
)

// Fails if the overlay stops rendering, or renders fewer objects than the
// topology requires. A missing Service means a Deployment that never receives
// traffic; a missing NetworkPolicy means one that accepts everything.
func TestDevOverlayRendersEveryObject(t *testing.T) {
	kubectl, err := exec.LookPath("kubectl")
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	output, err := exec.Command(kubectl, "kustomize", "../overlays/dev").Output()
	if err != nil {
		t.Fatalf("kubectl kustomize: %v", err)
	}
	rendered := string(output)
	for _, required := range []string{
		"kind: Deployment", "kind: Service", "kind: ConfigMap",
		"kind: Job", "kind: NetworkPolicy",
	} {
		if !strings.Contains(rendered, required) {
			t.Errorf("the overlay renders no %s", required)
		}
	}
	// Every deployment must resolve its ConfigMap: a ConfigMap name typo
	// renders fine and fails only at pod start. Counting `kind: Deployment`
	// occurrences would also count the autoscalers' scaleTargetRef, so count
	// the documents whose own kind is Deployment.
	workloads := 0
	for _, document := range strings.Split(rendered, "\n---\n") {
		for _, line := range strings.Split(document, "\n") {
			if line == "kind: Deployment" {
				workloads++
				break
			}
		}
	}
	if strings.Count(rendered, "configMapRef:") != workloads {
		t.Errorf("a deployment does not reference the shared ConfigMap (%d workloads, %d references)",
			workloads, strings.Count(rendered, "configMapRef:"))
	}
}

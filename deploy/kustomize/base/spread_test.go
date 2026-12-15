// 多节点调度的清单测试：每个多副本 Deployment 都声明按节点反亲和，副本优先分散到不同主机。
package base_test

import (
	"os/exec"
	"strings"
	"testing"
)

func topLevelKind(document, kind string) bool {
	for _, line := range strings.Split(document, "\n") {
		if line == "kind: "+kind {
			return true
		}
	}
	return false
}

// Fails if a rendered multi-replica Deployment can place both replicas on the
// same node by default. A two-replica workload with no scheduling preference is
// co-located whenever the scheduler happens to fill one node first, so one node
// loss takes the whole service down.
func TestEveryDeploymentPrefersSeparateNodes(t *testing.T) {
	kubectl, err := exec.LookPath("kubectl")
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	for _, overlay := range []string{"../overlays/dev", "../overlays/canary", "../overlays/kind"} {
		rendered, err := render(t, kubectl, overlay)
		if err != nil {
			t.Fatalf("%s does not render: %v", overlay, err)
		}
		checked := 0
		for _, document := range documents(t, rendered) {
			if !topLevelKind(document, "Deployment") {
				continue
			}
			if field(document, "replicas") != "2" {
				continue
			}
			checked++
			name := field(document, "name")
			if name == "" {
				t.Fatalf("%s rendered a Deployment without a name", overlay)
			}
			if !strings.Contains(document, "podAntiAffinity:") ||
				!strings.Contains(document, "preferredDuringSchedulingIgnoredDuringExecution:") ||
				!strings.Contains(document, "topologyKey: kubernetes.io/hostname") ||
				!strings.Contains(document, "app.kubernetes.io/name: "+name+"\n") {
				t.Errorf("%s: Deployment %s has no preferred hostname podAntiAffinity selecting itself", overlay, name)
			}
		}
		if checked == 0 {
			t.Fatalf("%s rendered no multi-replica Deployments to check", overlay)
		}
	}
}

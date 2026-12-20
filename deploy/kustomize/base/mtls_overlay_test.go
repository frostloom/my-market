// mTLS overlay wiring tests (Plan 4 Task 8 Step 4).
//
// Certificates alone prove nothing if no overlay deploys them or no workload
// mounts them. These tests render the real overlays and require the Issuer,
// service Certificates, and the mall-goods/mall-bff TLS wiring to be present.
package base_test

import (
	"strings"
	"testing"
)

func TestEveryOverlayIncludesTheMTLSIssuerAndServiceCertificates(t *testing.T) {
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	for _, overlay := range []string{"../overlays/dev", "../overlays/canary", "../overlays/kind"} {
		rendered, err := render(t, kubectl, overlay)
		if err != nil {
			t.Fatalf("render %s: %v", overlay, err)
		}
		if !strings.Contains(rendered, "kind: Issuer") ||
			!strings.Contains(rendered, "name: my-market-internal") {
			t.Errorf("%s does not deploy the internal CA Issuer", overlay)
		}
		for _, certificate := range []string{
			"trade-service", "commerce-edge", "commerce-core", "mall-goods", "mall-bff", "mall-seckill",
		} {
			document := ""
			for _, candidate := range documents(t, rendered) {
				if strings.Contains(candidate, "kind: Certificate") &&
					strings.Contains(candidate, "name: "+certificate+"\n") {
					document = candidate
					break
				}
			}
			if document == "" {
				t.Errorf("%s renders no Certificate named %s", overlay, certificate)
			}
		}
	}
}

func TestMallGoodsAndBFFMountTheirOwnTLSCertificates(t *testing.T) {
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	for _, overlay := range []string{"../overlays/dev", "../overlays/kind"} {
		rendered, err := render(t, kubectl, overlay)
		if err != nil {
			t.Fatalf("render %s: %v", overlay, err)
		}
		for workload, secretName := range map[string]string{
			"mall-goods":   "mall-goods-tls",
			"mall-bff":     "mall-bff-tls",
			"mall-seckill": "mall-seckill-tls",
		} {
			var document string
			for _, candidate := range documents(t, rendered) {
				if strings.Contains(candidate, "kind: Deployment") &&
					strings.Contains(candidate, "name: "+workload+"\n") {
					document = candidate
					break
				}
			}
			if document == "" {
				t.Fatalf("%s: Deployment %s missing", overlay, workload)
			}
			for _, required := range []string{
				"secretName: " + secretName,
				"mountPath: /etc/my-market/tls",
				"name: GOODS_TLS_CERT_FILE",
				"name: GOODS_TLS_KEY_FILE",
			} {
				if !strings.Contains(document, required) {
					t.Errorf("%s %s does not wire %q", overlay, workload, required)
				}
			}
		}
	}
}

func TestMallGoodsAdmitsSeckillClientIdentity(t *testing.T) {
	all := manifests(t, ".")
	for _, body := range all {
		for _, document := range deploymentDocuments(body) {
			if field(document, "name") != "mall-goods" {
				continue
			}
			if !strings.Contains(document, "name: GOODS_TLS_ALLOWED_CLIENTS\n              value: mall-bff,mall-seckill") {
				t.Error("mall-goods does not admit the mall-seckill mTLS client identity")
			}
			return
		}
	}
	t.Fatal("mall-goods Deployment not found")
}

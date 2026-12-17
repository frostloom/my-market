package base_test

import (
	"strings"
	"testing"
)

// Fails if a normal-chain Go / AI analytics workload lacks one of the objects
// that makes it independently deployable and isolated.
func TestEveryPlatformWorkloadHasItsTopologyObjects(t *testing.T) {
	expected := []string{
		"agent", "behavior-collector", "billing", "gateway", "mall-bff",
		"mall-goods", "mall-order", "query-api", "router",
	}
	all := manifests(t, ".")
	for _, name := range expected {
		for kind, marker := range map[string]string{
			"Deployment":              "kind: Deployment",
			"Service":                 "kind: Service",
			"ServiceAccount":          "kind: ServiceAccount",
			"PodDisruptionBudget":     "kind: PodDisruptionBudget",
			"HorizontalPodAutoscaler": "kind: HorizontalPodAutoscaler",
			"NetworkPolicy":           "kind: NetworkPolicy",
		} {
			found := false
			for _, body := range all {
				for _, document := range documents(t, body) {
					if strings.Contains(document, marker) && strings.Contains(document, "  name: "+name+"\n") {
						found = true
					}
				}
			}
			if !found {
				t.Errorf("%s has no %s", name, kind)
			}
		}
	}
}

func TestAgentCommerceCallsAreAdmittedByTheirServers(t *testing.T) {
	for _, service := range []string{"commerce-edge", "trade-service"} {
		document := policyDocument(t, readFile(t, "networkpolicy.yaml"), service)
		ingress := document[strings.Index(document, "ingress:"):strings.Index(document, "egress:")]
		if !strings.Contains(ingress, "app.kubernetes.io/name: agent") {
			t.Errorf("%s does not admit the agent's commerce tool calls", service)
		}
	}
}

func TestGoWorkloadsReadCredentialsFromSecretsAndOIDCFromConfig(t *testing.T) {
	wantSecrets := map[string][]string{
		"billing":            {"billing-dsn", "control-plane-token"},
		"router":             {"billing-dsn", "control-plane-token"},
		"agent":              {"billing-dsn", "control-plane-token"},
		"mall-bff":           {"market-service-client-secret", "pay-callback-secret", "control-plane-token"},
		"mall-goods":         {"market-dsn"},
		"mall-order":         {"market-dsn", "control-plane-token"},
		"behavior-collector": {"actor-salt"},
	}
	all := manifests(t, ".")
	for workload, keys := range wantSecrets {
		var body string
		for _, candidate := range all {
			for _, document := range deploymentDocuments(candidate) {
				if field(document, "name") == workload {
					body = document
				}
			}
		}
		if body == "" {
			t.Errorf("%s Deployment not found", workload)
			continue
		}
		if !strings.Contains(body, "configMapRef:") ||
			!strings.Contains(body, "name: commerce-config") {
			t.Errorf("%s does not receive commerce-config", workload)
		}
		for _, key := range keys {
			if !strings.Contains(body, "key: "+key) {
				t.Errorf("%s does not read Secret key %s", workload, key)
			}
		}
	}
}

// Fails if a commerce deployment can reach Billing admin but has no token to
// authenticate. BILLING_ADMIN_ADDR comes from commerce-config; the token must
// come from the gateway-tokens Secret.
func TestCommerceWorkloadsReadBillingControlTokenFromSecret(t *testing.T) {
	all := manifests(t, ".")
	want := "- name: BILLING_CONTROL_TOKEN\n" +
		"              valueFrom:\n" +
		"                secretKeyRef:\n" +
		"                  name: gateway-tokens\n" +
		"                  key: control-plane-token"
	for _, workload := range []string{"commerce-edge", "trade-service"} {
		var body string
		for _, candidate := range all {
			for _, document := range deploymentDocuments(candidate) {
				if field(document, "name") == workload {
					body = document
				}
			}
		}
		if body == "" {
			t.Errorf("%s Deployment not found", workload)
			continue
		}
		if !strings.Contains(body, "name: commerce-config") {
			t.Errorf("%s does not receive commerce-config", workload)
		}
		if !strings.Contains(body, want) {
			t.Errorf("%s does not read BILLING_CONTROL_TOKEN from gateway-tokens/control-plane-token", workload)
		}
	}
}

// Fails if the agent Deployment does not enable the bundled platform knowledge
// corpus shipped at /knowledge/platform, or points at a path the image lacks.
func TestAgentDeploymentLoadsBundledKnowledgeCorpus(t *testing.T) {
	all := manifests(t, ".")
	var body string
	for _, candidate := range all {
		for _, document := range deploymentDocuments(candidate) {
			if field(document, "name") == "agent" {
				body = document
			}
		}
	}
	if body == "" {
		t.Fatal("agent Deployment not found")
	}
	for _, want := range []string{
		"name: AGENT_KNOWLEDGE_ENABLED\n              value: \"1\"",
		"name: AGENT_KNOWLEDGE_DIR\n              value: /knowledge/platform",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("agent Deployment missing %q", want)
		}
	}
}

// Fails if a service using config.ListenAddr does not opt into 0.0.0.0:
// LISTEN_HOST defaults to 127.0.0.1, so a Service would never reach the pod.
func TestControlPlaneServicesListenOnAllInterfaces(t *testing.T) {
	all := manifests(t, ".")
	for _, workload := range []string{"billing", "router", "agent"} {
		var body string
		for _, candidate := range all {
			for _, document := range deploymentDocuments(candidate) {
				if field(document, "name") == workload {
					body = document
				}
			}
		}
		if body == "" {
			t.Errorf("%s Deployment not found", workload)
			continue
		}
		if !strings.Contains(body, "name: LISTEN_HOST\n              value: 0.0.0.0") {
			t.Errorf("%s does not set LISTEN_HOST=0.0.0.0; it binds loopback inside the pod", workload)
		}
	}
}

func TestPlatformWorkloadsUseSharedConfigAddresses(t *testing.T) {
	configMap := readFile(t, "configmap.yaml")
	for _, key := range []string{
		"KAFKA_BROKERS", "MARKET_SERVICE_CLIENT_ID",
		"BILLING_ADDR", "BILLING_ADMIN_ADDR", "BILLING_TARGET",
		"ROUTER_ADDR", "AGENT_ADDR", "GATEWAY_ADDR",
		"GOODS_ADDR", "ORDER_ADDR", "COMMERCE_TRADE_URL",
	} {
		if !strings.Contains(configMap, key+":") {
			t.Errorf("commerce-config does not define %s", key)
		}
	}
	all := manifests(t, ".")
	var bff string
	for _, candidate := range all {
		for _, document := range deploymentDocuments(candidate) {
			if field(document, "name") == "mall-bff" {
				bff = document
			}
		}
	}
	if !strings.Contains(bff, "name: COMMERCE_ENTRY\n              value: java") {
		t.Error("mall-bff does not select the default Java commerce entry")
	}
}

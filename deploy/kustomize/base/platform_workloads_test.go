package base_test

import (
	"strings"
	"testing"
)

// Fails if a normal-chain Go / AI analytics workload lacks one of the objects
// that makes it independently deployable and isolated.
func TestEveryPlatformWorkloadHasItsTopologyObjects(t *testing.T) {
	expected := []string{
		"agent", "behavior-collector", "billing", "gateway", "reconciler", "mall-bff",
		"mall-goods", "mall-order", "query-api", "router",
		"subagents", "mall-seckill", "mall-seckill-consumer",
		"customer-web", "operations-web",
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
		"billing":               {"billing-dsn", "control-plane-token"},
		"router":                {"billing-dsn", "control-plane-token"},
		"agent":                 {"billing-dsn", "control-plane-token"},
		"reconciler":            {"billing-dsn", "control-plane-token"},
		"mall-bff":              {"market-service-client-secret", "pay-callback-secret", "control-plane-token"},
		"mall-goods":            {"market-dsn"},
		"mall-order":            {"market-dsn", "control-plane-token"},
		"behavior-collector":    {"actor-salt"},
		"subagents":             {"billing-dsn", "control-plane-token"},
		"mall-seckill":          {"market-dsn", "market-service-client-secret", "control-plane-token"},
		"mall-seckill-consumer": {"market-dsn", "market-service-client-secret", "control-plane-token"},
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
	for _, workload := range []string{"billing", "router", "agent", "reconciler", "subagents"} {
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
		"ROUTER_ADDR", "RECONCILER_ADDR", "AGENT_ADDR", "GATEWAY_ADDR", "SUBAGENTS_ADDR",
		"GOODS_ADDR", "ORDER_ADDR", "SECKILL_ADDR", "SECKILL_ORDER_ADDR",
		"COMMERCE_TRADE_URL",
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

func TestA2AAndSeckillWiringIsRenderedInBase(t *testing.T) {
	configMap := readFile(t, "configmap.yaml")
	for _, want := range []string{
		`AGENT_A2A_ENABLED: "1"`,
		"http://subagents:9106/a2a/knowledge",
		`SECKILL_ADDR: "mall-seckill:9113"`,
		`SECKILL_ORDER_ADDR: "mall-order:9112"`,
	} {
		if !strings.Contains(configMap, want) {
			t.Errorf("commerce-config missing %q", want)
		}
	}
	consumer := deploymentDocument(t, "mall-seckill-consumer")
	for _, want := range []string{
		"name: ORDER_ADDR",
		"key: SECKILL_ORDER_ADDR",
	} {
		if !strings.Contains(consumer, want) {
			t.Errorf("mall-seckill-consumer Deployment missing %q", want)
		}
	}
	for _, service := range []string{"trade-service", "commerce-edge"} {
		ingress := policyIngress(t, policyDocument(t, readFile(t, "networkpolicy.yaml"), service))
		for _, caller := range []string{"customer-web", "operations-web"} {
			if !strings.Contains(ingress, "app.kubernetes.io/name: "+caller) {
				t.Errorf("%s ingress does not admit %s", service, caller)
			}
		}
	}
	tradeIngress := policyIngress(t, policyDocument(t, readFile(t, "networkpolicy.yaml"), "trade-service"))
	if !strings.Contains(tradeIngress, "app.kubernetes.io/name: subagents") {
		t.Error("trade-service ingress does not admit subagents")
	}
	subagents := policyDocument(t, readFile(t, "networkpolicy-platform.yaml"), "subagents")
	subIngress := policyIngress(t, subagents)
	for _, caller := range []string{"agent", "gateway"} {
		if !strings.Contains(subIngress, "app.kubernetes.io/name: "+caller) {
			t.Errorf("subagents ingress does not admit %s", caller)
		}
	}
	billingIngress := policyIngress(t, policyDocument(t, readFile(t, "networkpolicy-platform.yaml"), "billing"))
	if !strings.Contains(billingIngress, "subagents") {
		t.Error("billing NetworkPolicy does not admit subagents to admin/grpc")
	}
}

func TestTradeHTTPChannelsHaveConfigSecretsAndHttpsEgress(t *testing.T) {
	configMap := readFile(t, "configmap.yaml")
	for _, key := range []string{
		"COMMERCE_PAYMENT_HTTP_ENDPOINT", "COMMERCE_PAYMENT_HTTP_TIMEOUT_SECONDS",
		"COMMERCE_SHIPPING_HTTP_ENDPOINT", "COMMERCE_SHIPPING_HTTP_TIMEOUT_SECONDS",
		"COMMERCE_REFUND_HTTP_ENDPOINT", "COMMERCE_REFUND_HTTP_TIMEOUT_SECONDS",
	} {
		if !strings.Contains(configMap, key+":") {
			t.Errorf("commerce-config missing channel key %s", key)
		}
	}
	trade := deploymentDocument(t, "trade-service")
	for _, secret := range []string{
		"name: COMMERCE_PAYMENT_HTTP_SECRET",
		"key: payment-http-secret",
		"name: COMMERCE_SHIPPING_HTTP_SECRET",
		"key: shipping-http-secret",
		"name: COMMERCE_REFUND_HTTP_SECRET",
		"key: refund-http-secret",
	} {
		if !strings.Contains(trade, secret) {
			t.Errorf("trade-service Deployment missing channel secret wiring %q", secret)
		}
	}
	tradePolicy := policyDocument(t, readFile(t, "networkpolicy.yaml"), "trade-service")
	egress := tradePolicy[strings.Index(tradePolicy, "egress:"):]
	if !strings.Contains(egress, "port: 443") {
		t.Error("trade-service egress does not allow HTTPS provider endpoints")
	}
}

func TestWebImagesProxySameOriginsAsDevelopmentConfig(t *testing.T) {
	cases := map[string][]string{
		"customer-web.conf": {
			"proxy_pass http://commerce-edge:8080;",
			"proxy_pass http://trade-service:8080;",
			"proxy_pass http://gateway:18080;",
			"proxy_pass http://mall-bff:18090/api/v1/seckill/;",
			"/api/(ai|events)", "/api/seckill", "/api/me/(context|profile|addresses|favorites)",
			"/api/messaging/socket", "/api/messaging/", "location ~ ^/api/media(/|$)", "client_max_body_size 4m", "ws-proxy.conf",
		},
		"operations-web.conf": {
			"proxy_pass http://commerce-edge:8080;",
			"proxy_pass http://trade-service:8080;",
			"proxy_pass http://gateway:18080;",
			"/api/(ai|analytics)", "/api/shops/[^/]+/(orders|after-sales|reviews|inventory|overview)",
			"/api/messaging/socket", "/api/messaging/", "location ~ ^/api/media(/|$)", "client_max_body_size 4m", "ws-proxy.conf",
			"proxy_pass http://mall-bff:18090;", "/api/seckill/admin", "/api/v1/admin/seckill",
		},
	}
	for file, wants := range cases {
		body := readFile(t, "../../docker/nginx/"+file)
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s missing %q", file, want)
			}
		}
	}
}

func TestWebProxyEgressAllowsMallBff(t *testing.T) {
	for _, workload := range []string{"customer-web", "operations-web"} {
		document := policyDocument(t, readFile(t, "networkpolicy-web.yaml"), workload)
		egress := document[strings.Index(document, "egress:"):]
		if !strings.Contains(egress, "port: 18090") {
			t.Errorf("%s egress does not allow mall-bff port 18090", workload)
		}
	}
}

func TestAPINginxProxyPreservesBrowserHostForSameOriginChecks(t *testing.T) {
	body := readFile(t, "../../docker/nginx/api-proxy.conf")
	if !strings.Contains(body, "proxy_set_header Host $http_host;") {
		t.Fatal("api-proxy.conf must preserve the browser Host for backend same-origin checks")
	}
}

func TestReconcilerDeploymentIsAdmittedToBillingAndMySQL(t *testing.T) {
	reconciler := deploymentDocument(t, "reconciler")
	for _, want := range []string{
		"name: RECONCILER_PORT\n              value: \"9106\"",
		"key: billing-dsn",
		"key: control-plane-token",
		"path: /healthz",
	} {
		if !strings.Contains(reconciler, want) {
			t.Errorf("reconciler Deployment missing %q", want)
		}
	}
	billingIngress := policyIngress(t, policyDocument(t, readFile(t, "networkpolicy-platform.yaml"), "billing"))
	if !strings.Contains(billingIngress, "reconciler") {
		t.Error("billing NetworkPolicy does not admit reconciler to gRPC")
	}
	policy := policyDocument(t, readFile(t, "networkpolicy-platform.yaml"), "reconciler")
	ingress := policyIngress(t, policy)
	if !strings.Contains(ingress, "app.kubernetes.io/name: gateway") {
		t.Error("reconciler ingress does not admit gateway health checks")
	}
}

func TestOIDCVerifiersCanReachKeycloakJWKS(t *testing.T) {
	gatewayPolicy := policyDocument(t, readFile(t, "networkpolicy-ai.yaml"), "gateway")
	egress := gatewayPolicy[strings.Index(gatewayPolicy, "egress:"):]
	if !strings.Contains(egress, "port: 8080") {
		t.Error("gateway egress does not allow Keycloak JWKS access")
	}
	keycloakPolicy := policyDocument(t, readFile(t, "../overlays/kind/dependency-networkpolicy.yaml"), "keycloak")
	for _, verifier := range []string{"gateway", "agent", "subagents"} {
		if !strings.Contains(keycloakPolicy, "app.kubernetes.io/name: "+verifier) {
			t.Errorf("keycloak ingress does not admit %s for OIDC JWKS", verifier)
		}
	}
}

func deploymentDocument(t *testing.T, name string) string {
	t.Helper()
	for _, body := range manifests(t, ".") {
		for _, document := range deploymentDocuments(body) {
			if field(document, "name") == name {
				return document
			}
		}
	}
	t.Fatalf("Deployment %s not found", name)
	return ""
}

func policyIngress(t *testing.T, document string) string {
	t.Helper()
	start := strings.Index(document, "ingress:")
	end := strings.Index(document, "egress:")
	if start < 0 || end < 0 || end < start {
		t.Fatalf("policy has no ingress/egress sections: %s", document)
	}
	return document[start:end]
}

// 网络策略与"服务启动时真的要连什么"的一致性测试。
//
// 这一条来自 Kind 冒烟：trade-service 的 NetworkPolicy 只放行 MySQL、RocketMQ
// 与 Billing 的端口，而它在启动时就要连 OIDC issuer 去取发现文档。策略是
// 正确的 deny-by-default——错的是放行清单少了一个端口，于是 Pod 以
// "Unable to resolve the Configuration with the provided Issuer" 退出，
// 消息里只有 issuer 地址，没有"被网络策略拦了"。
//
// 判据不写死端口表，而是从服务自己的 application.yml 读：
//
//	commerce.health.required-config-keys 声明了 readiness 依赖哪些配置键；
//	每个键在 base ConfigMap 里对应一个 URL；URL 里的端口就是必须放行的端口。
//
// 这样配置与策略同源，任何一边加依赖、另一边忘记放行，都会在这里失败。
package base_test

import (
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
)

// requiredEgressPorts maps a service module to the ports its declared readiness
// keys point at.
func requiredEgressPorts(t *testing.T) map[string][]int {
	t.Helper()
	configMap := readFile(t, "configmap.yaml")
	// ConfigMap key → value, for the keys a URL lives in.
	configValues := map[string]string{}
	for _, key := range []string{"MARKET_OIDC_ISSUER", "ROCKETMQ_ENDPOINTS"} {
		pattern := regexp.MustCompile(`(?m)^\s*` + key + `:\s*"([^"]+)"`)
		if match := pattern.FindStringSubmatch(configMap); match != nil {
			configValues[key] = match[1]
		}
	}
	// Readiness key → the ConfigMap entry that supplies it.
	supplier := map[string]string{
		"spring.security.oauth2.resourceserver.jwt.issuer-uri": "MARKET_OIDC_ISSUER",
		"rocketmq.endpoints": "ROCKETMQ_ENDPOINTS",
	}

	services := map[string]string{
		"commerce-edge": "../../../services/commerce/edge/src/main/resources/application.yml",
		"commerce-core": "../../../services/commerce/commerce-core/src/main/resources/application.yml",
		"trade-service": "../../../services/commerce/trade-service/src/main/resources/application.yml",
	}
	out := map[string][]int{}
	for service, path := range services {
		body := readFile(t, path)
		block := regexp.MustCompile(`(?s)required-config-keys:(.*?)\n\S`).FindStringSubmatch(body)
		if block == nil {
			t.Fatalf("%s declares no required-config-keys; this test reads the service's own readiness contract", path)
		}
		for _, line := range strings.Split(block[1], "\n") {
			key := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "-"))
			name, ok := supplier[key]
			if !ok {
				continue
			}
			raw, ok := configValues[name]
			if !ok {
				t.Fatalf("%s requires %s, but the base ConfigMap does not define %s", service, key, name)
			}
			port := portOf(t, service, raw)
			out[service] = append(out[service], port)
		}
	}
	return out
}

// portOf returns the explicit port in a host:port or URL value.
func portOf(t *testing.T, service, raw string) int {
	t.Helper()
	// rocketmq.endpoints is a bare host:port; the issuer is a URL.
	candidate := raw
	if !strings.Contains(raw, "://") {
		candidate = "scheme://" + raw
	}
	parsed, err := url.Parse(candidate)
	if err != nil || parsed.Port() == "" {
		t.Fatalf("%s: cannot read a port from %q; readiness checks it, so the policy needs to allow it", service, raw)
	}
	port := 0
	for _, digit := range parsed.Port() {
		port = port*10 + int(digit-'0')
	}
	return port
}

// Fails if a workload is not allowed to reach a port its own readiness contract
// names. That is the exact shape of the Kind failure: a correct deny-by-default
// policy with one port missing from its allow list.
func TestEveryWorkloadMayReachWhatItsReadinessRequires(t *testing.T) {
	policy := readFile(t, "networkpolicy.yaml")
	required := requiredEgressPorts(t)

	for service, ports := range required {
		document := policyDocument(t, policy, service)
		for _, port := range ports {
			// `port: N` under a policy's egress rules. A port in the ingress
			// rule would not help, so require it below the egress key.
			egress := document[strings.Index(document, "egress:"):]
			pattern := regexp.MustCompile(`(?m)^\s*-\s*port:\s*` + itoa(port) + `\s*$`)
			if !pattern.MatchString(egress) {
				t.Errorf("%s requires port %d (declared in its required-config-keys), but its NetworkPolicy does not allow egress to it; the pod starts and then fails to reach its dependency",
					service, port)
			}
		}
	}
}

// Fails if the workspace authorization path to Billing admin is blocked by a
// policy. Edge writes mappings and Trade previews/confirms AI checkout, so both
// callers need egress and Billing ingress must admit both.
func TestBillingAdminCallsAreAllowedByPolicies(t *testing.T) {
	configMap := readFile(t, "configmap.yaml")
	match := regexp.MustCompile(`(?m)^\s*BILLING_ADMIN_ADDR:\s*"([^"]+)"`).FindStringSubmatch(configMap)
	if match == nil {
		t.Fatal("configmap.yaml does not define BILLING_ADMIN_ADDR")
	}
	port := portOf(t, "billing-admin", match[1])
	portPattern := regexp.MustCompile(`(?m)^\s*-\s*port:\s*` + itoa(port) + `\s*$`)

	commercePolicy := readFile(t, "networkpolicy.yaml")
	for _, service := range []string{"commerce-edge", "trade-service"} {
		document := policyDocument(t, commercePolicy, service)
		idx := strings.Index(document, "egress:")
		if idx < 0 {
			t.Errorf("%s NetworkPolicy has no egress rules", service)
			continue
		}
		if !portPattern.MatchString(document[idx:]) {
			t.Errorf("%s NetworkPolicy egress does not allow Billing admin port %d", service, port)
		}
	}

	billing := policyDocument(t, readFile(t, "networkpolicy-platform.yaml"), "billing")
	ingressEnd := strings.Index(billing, "egress:")
	if ingressEnd < 0 {
		t.Fatal("billing NetworkPolicy has no egress section boundary")
	}
	ingress := billing[strings.Index(billing, "ingress:"):ingressEnd]
	if !portPattern.MatchString(ingress) {
		t.Errorf("billing NetworkPolicy ingress does not allow admin port %d", port)
	}
	for _, caller := range []string{"commerce-edge", "trade-service"} {
		if !strings.Contains(ingress, caller) {
			t.Errorf("billing NetworkPolicy ingress does not admit %s", caller)
		}
	}
}

func policyDocument(t *testing.T, body, name string) string {
	t.Helper()
	for _, document := range documents(t, body) {
		if strings.Contains(document, "kind: NetworkPolicy") &&
			strings.Contains(document, "name: "+name+"\n") {
			return document
		}
	}
	t.Fatalf("no NetworkPolicy named %s", name)
	return ""
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

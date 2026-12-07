// mTLS 组件的身份测试（Plan 4 Task 8）。
//
// 它断言证书的绑定关系，而不是证书文本：每张证书只为一个服务签发，
// SAN 是那个服务的 DNS 名，并且同时可用于 server auth 与 client auth。
// 一张通配所有服务的证书会让 mTLS 只剩加密、没有身份。
package mtls_test

import (
	"os"
	"strings"
	"testing"
)

func read(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(raw)
}

// Fails if a Certificate covers more than one service, or its SAN is not the
// service's own DNS name. A certificate for service A must be useless as B.
func TestEachCertificateBindsOneServiceIdentity(t *testing.T) {
	body := read(t, "certificate.yaml")
	documents := strings.Split(body, "\n---\n")
	seen := map[string]string{}
	for _, document := range documents {
		if !strings.Contains(document, "kind: Certificate") {
			continue
		}
		var name, common string
		var dns []string
		inDNS := false
		for _, line := range strings.Split(document, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "name: ") && name == "" {
				name = strings.TrimPrefix(trimmed, "name: ")
			}
			if strings.HasPrefix(trimmed, "commonName: ") {
				common = strings.TrimPrefix(trimmed, "commonName: ")
			}
			if strings.HasPrefix(trimmed, "dnsNames:") {
				inDNS = true
				continue
			}
			if inDNS {
				if strings.HasPrefix(trimmed, "- ") {
					dns = append(dns, strings.TrimPrefix(trimmed, "- "))
				} else {
					inDNS = false
				}
			}
		}
		if common != name {
			t.Errorf("certificate %q has commonName %q", name, common)
		}
		if len(dns) == 0 || dns[0] != name {
			t.Errorf("certificate %q does not name itself first: %v", name, dns)
		}
		for _, san := range dns {
			if !strings.HasPrefix(san, name) {
				t.Errorf("certificate %q carries a foreign SAN %q", name, san)
			}
		}
		if previous, duplicate := seen[name]; duplicate {
			t.Errorf("two certificates for %q: %s", name, previous)
		}
		seen[name] = document
	}
	if len(seen) < 3 {
		t.Fatalf("expected a certificate per service, found %d", len(seen))
	}
}

// Fails if a certificate is server-only. Mutual TLS needs both usages on the
// same identity: the pod is a server to its callers and a client to its
// dependencies.
func TestCertificatesAreUsableBothWays(t *testing.T) {
	body := read(t, "certificate.yaml")
	for _, document := range strings.Split(body, "\n---\n") {
		if !strings.Contains(document, "kind: Certificate") {
			continue
		}
		for _, usage := range []string{"server auth", "client auth"} {
			if !strings.Contains(document, usage) {
				t.Errorf("a certificate lacks %q", usage)
			}
		}
	}
}

// Fails if certificates are not renewed before they expire. A certificate that
// only renews at expiry has a window where every call fails.
func TestCertificatesRenewBeforeExpiry(t *testing.T) {
	body := read(t, "certificate.yaml")
	for _, document := range strings.Split(body, "\n---\n") {
		if !strings.Contains(document, "kind: Certificate") {
			continue
		}
		if !strings.Contains(document, "renewBefore:") {
			t.Error("a certificate has no renewBefore")
		}
		if !strings.Contains(document, "duration:") {
			t.Error("a certificate has no duration")
		}
	}
}

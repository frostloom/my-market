package mallmq

import (
	"crypto/tls"
	"testing"
)

func TestTransportPolicyRestrictsPlaintextAndVerifiesTLS(t *testing.T) {
	for _, ep := range []string{"example.org:28081", "ip:///127.0.0.1:28081;evil:8081", "ip:///", "https://evil.example/127.0.0.1:28081", "ip://evil.example/127.0.0.1:28081", "192.168.1.2:28081", "evil:8081", "passthrough:///127.0.0.1:8081,evil:8081"} {
		c := validConfig()
		c.Endpoint = ep
		if _, _, err := transportSettings(c); err == nil {
			t.Fatalf("arbitrary plaintext %s accepted", ep)
		}
	}
	for _, ep := range []string{"127.0.0.1:28081", "[::1]:28081", "rmq-proxy:8081", "ip:///127.0.0.1:28081;[::1]:28081"} {
		c := validConfig()
		c.Endpoint = ep
		if _, _, err := transportSettings(c); err != nil {
			t.Fatal(err)
		}
	}
	c := validConfig()
	c.Plaintext = false
	c.Endpoint = "secure.example:8081"
	_, cfg, err := transportSettings(c)
	if err != nil {
		t.Fatal(err)
	}
	if cfg == nil || cfg.InsecureSkipVerify || cfg.RootCAs == nil || cfg.MinVersion < tls.VersionTLS12 {
		t.Fatal("unverified production TLS")
	}
	c.TLSRootCAPEM = []byte("invalid cert")
	if _, _, err := transportSettings(c); err == nil {
		t.Fatal("invalid CA accepted")
	}
	c = validConfig()
	c.TLSServerName = "secure.example"
	if _, _, err := transportSettings(c); err == nil {
		t.Fatal("plaintext with TLS fields accepted")
	}
}

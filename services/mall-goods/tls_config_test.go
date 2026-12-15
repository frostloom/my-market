package main

import "testing"

func TestGoodsTLSConfigFromEnvFailsClosed(t *testing.T) {
	t.Setenv("GOODS_TLS_CERT_FILE", "")
	t.Setenv("GOODS_TLS_KEY_FILE", "")
	t.Setenv("GOODS_TLS_CLIENT_CA_FILE", "")
	t.Setenv("GOODS_TLS_ALLOWED_CLIENTS", "mall-bff")
	if cfg, err := goodsTLSConfigFromEnv(); err != nil || cfg != nil {
		t.Fatalf("unset TLS env = (%v, %v), want plaintext disabled", cfg, err)
	}

	t.Setenv("GOODS_TLS_CERT_FILE", "/etc/my-market/tls/tls.crt")
	if _, err := goodsTLSConfigFromEnv(); err == nil {
		t.Fatal("partial TLS env was accepted; it must fail closed")
	}
}

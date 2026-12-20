package app

import "testing"

func TestGoodsClientTLSConfigFromEnvFailsClosed(t *testing.T) {
	t.Setenv("GOODS_TLS_CERT_FILE", "")
	t.Setenv("GOODS_TLS_KEY_FILE", "")
	t.Setenv("GOODS_TLS_CA_FILE", "")
	t.Setenv("GOODS_TLS_SERVER_NAME", "")
	if cfg, err := goodsClientTLSConfigFromEnv("mall-goods:9111"); err != nil || cfg != nil {
		t.Fatalf("unset TLS env = (%v, %v), want plaintext disabled", cfg, err)
	}

	t.Setenv("GOODS_TLS_CERT_FILE", "/etc/my-market/tls/tls.crt")
	if _, err := goodsClientTLSConfigFromEnv("mall-goods:9111"); err == nil {
		t.Fatal("partial TLS env was accepted; it must fail closed")
	}
}

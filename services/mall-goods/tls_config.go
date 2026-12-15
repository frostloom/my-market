package main

import (
	"crypto/tls"
	"os"
	"strings"

	"github.com/frostloom/my-market/libs/go/mtls"
)

// goodsTLSConfigFromEnv enables mTLS when GOODS_TLS_* is configured. All three
// file paths (certificate, key, client CA) and at least one allowed client are
// required together; a partial configuration fails startup instead of falling
// back to plaintext.
func goodsTLSConfigFromEnv() (*tls.Config, error) {
	certFile := strings.TrimSpace(os.Getenv("GOODS_TLS_CERT_FILE"))
	keyFile := strings.TrimSpace(os.Getenv("GOODS_TLS_KEY_FILE"))
	clientCAFile := strings.TrimSpace(os.Getenv("GOODS_TLS_CLIENT_CA_FILE"))
	if certFile == "" && keyFile == "" && clientCAFile == "" {
		return nil, nil
	}
	allowedClients := strings.Split(os.Getenv("GOODS_TLS_ALLOWED_CLIENTS"), ",")
	return mtls.ServerConfig(certFile, keyFile, clientCAFile, allowedClients)
}

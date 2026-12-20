package app

import (
	"crypto/tls"
	"net"
	"os"
	"strings"

	"github.com/frostloom/my-market/libs/go/mtls"
)

// goodsClientTLSConfigFromEnv configures the mall-seckill -> mall-goods mTLS
// client when GOODS_TLS_* is set. The server name defaults to the host in the
// configured goods address so callers verify the mall-goods identity.
func goodsClientTLSConfigFromEnv(addr string) (*tls.Config, error) {
	certFile := strings.TrimSpace(os.Getenv("GOODS_TLS_CERT_FILE"))
	keyFile := strings.TrimSpace(os.Getenv("GOODS_TLS_KEY_FILE"))
	caFile := strings.TrimSpace(os.Getenv("GOODS_TLS_CA_FILE"))
	if certFile == "" && keyFile == "" && caFile == "" {
		return nil, nil
	}
	serverName := strings.TrimSpace(os.Getenv("GOODS_TLS_SERVER_NAME"))
	if serverName == "" {
		if host, _, err := net.SplitHostPort(addr); err == nil {
			serverName = host
		} else {
			serverName = addr
		}
	}
	return mtls.ClientConfig(certFile, keyFile, caFile, serverName)
}

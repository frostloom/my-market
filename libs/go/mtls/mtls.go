// Package mtls builds the mutual-TLS configuration for service-to-service
// traffic. Certificates are re-read on every handshake so that a rotated
// Secret mounted into a pod takes effect without restarting the process.
//
// mTLS is the transport identity layer. The application still verifies the
// OIDC bearer token and its audience on every business call; a valid
// certificate without a valid token is rejected by the auth interceptor.
package mtls

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"
)

// ServerConfig requires a client certificate signed by the internal CA and,
// when allowedClients is non-empty, one whose SAN or common name is one of the
// named callers. Certificates for other services are rejected at handshake.
func ServerConfig(certFile, keyFile, clientCAFile string, allowedClients []string) (*tls.Config, error) {
	if err := requireFiles(certFile, keyFile, clientCAFile); err != nil {
		return nil, err
	}
	allowed := make([]string, 0, len(allowedClients))
	for _, client := range allowedClients {
		if name := strings.TrimSpace(client); name != "" {
			allowed = append(allowed, name)
		}
	}
	if len(allowed) == 0 {
		return nil, errors.New("mtls: at least one allowed client identity is required")
	}
	clientCAs, err := loadPool(clientCAFile)
	if err != nil {
		return nil, err
	}

	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs:  clientCAs,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			cert, err := loadKeyPair(certFile, keyFile)
			if err != nil {
				return nil, err
			}
			return &cert, nil
		},
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return errors.New("mtls: client presented no certificate")
			}
			leaf := state.PeerCertificates[0]
			for _, allowedName := range allowed {
				if certNamesIdentity(leaf, allowedName) {
					return nil
				}
			}
			return fmt.Errorf("mtls: client certificate identity %q is not allowed", leaf.Subject.CommonName)
		},
	}
	return cfg, nil
}

// ClientConfig presents the caller's service certificate and verifies the
// server against the internal CA and serverName. The client certificate is
// loaded on every handshake so rotation takes effect without a restart.
func ClientConfig(certFile, keyFile, caFile, serverName string) (*tls.Config, error) {
	if err := requireFiles(certFile, keyFile, caFile); err != nil {
		return nil, err
	}
	if strings.TrimSpace(serverName) == "" {
		return nil, errors.New("mtls: server name is required")
	}
	roots, err := loadPool(caFile)
	if err != nil {
		return nil, err
	}

	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    roots,
		ServerName: serverName,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			cert, err := loadKeyPair(certFile, keyFile)
			if err != nil {
				return nil, err
			}
			return &cert, nil
		},
	}
	return cfg, nil
}

func requireFiles(files ...string) error {
	for _, file := range files {
		if strings.TrimSpace(file) == "" {
			return errors.New("mtls: certificate, key and CA file paths are required")
		}
	}
	return nil
}

func loadPool(caFile string) (*x509.CertPool, error) {
	pemBytes, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("mtls: read CA %s: %w", caFile, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, fmt.Errorf("mtls: CA %s contains no certificate", caFile)
	}
	return pool, nil
}

func loadKeyPair(certFile, keyFile string) (tls.Certificate, error) {
	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("mtls: read certificate %s: %w", certFile, err)
	}
	keyPEM, err := os.ReadFile(keyFile)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("mtls: read key %s: %w", keyFile, err)
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("mtls: load key pair: %w", err)
	}
	return pair, nil
}

func certNamesIdentity(cert *x509.Certificate, name string) bool {
	if cert.Subject.CommonName == name {
		return true
	}
	for _, dnsName := range cert.DNSNames {
		if dnsName == name {
			return true
		}
	}
	return false
}

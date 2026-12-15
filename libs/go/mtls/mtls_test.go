package mtls_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/frostloom/my-market/libs/go/mtls"
)

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newTestCA(t *testing.T, name string) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create CA certificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse CA certificate: %v", err)
	}
	return &testCA{
		cert: cert,
		key:  key,
		pem:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
	}
}

func (ca *testCA) issue(t *testing.T, name string, serial int64, notBefore, notAfter time.Time) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate %s key: %v", name, err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: name},
		DNSNames:     []string{name},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatalf("create %s certificate: %v", name, err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal %s key: %v", name, err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

type pairFiles struct {
	certFile string
	keyFile  string
}

func writePair(t *testing.T, dir, prefix string, certPEM, keyPEM []byte) pairFiles {
	t.Helper()
	certFile := filepath.Join(dir, prefix+".crt")
	keyFile := filepath.Join(dir, prefix+".key")
	writeFile(t, certFile, certPEM)
	writeFile(t, keyFile, keyPEM)
	return pairFiles{certFile: certFile, keyFile: keyFile}
}

func writeFile(t *testing.T, name string, body []byte) {
	t.Helper()
	if err := os.WriteFile(name, body, 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func replacePair(t *testing.T, pair pairFiles, certPEM, keyPEM []byte) {
	t.Helper()
	// Kubernetes swaps mounted Secret symlinks atomically; rename mirrors that
	// so neither file is observed half-written.
	for suffix, body := range map[string][]byte{".new.crt": certPEM, ".new.key": keyPEM} {
		tmp := pair.certFile + suffix
		if suffix == ".new.key" {
			tmp = pair.keyFile + suffix
		}
		writeFile(t, tmp, body)
		target := pair.certFile
		if suffix == ".new.key" {
			target = pair.keyFile
		}
		if err := os.Rename(tmp, target); err != nil {
			t.Fatalf("replace %s: %v", target, err)
		}
	}
}

type fixtures struct {
	dir       string
	caFile    string
	server    pairFiles
	client    pairFiles
	otherName pairFiles
	expired   pairFiles
	rogue     pairFiles
	ca        *testCA
	rogueCA   *testCA
}

func newFixtures(t *testing.T) fixtures {
	t.Helper()
	dir := t.TempDir()
	ca := newTestCA(t, "my-market-internal")
	rogueCA := newTestCA(t, "untrusted")
	caFile := filepath.Join(dir, "ca.crt")
	writeFile(t, caFile, ca.pem)

	now := time.Now()
	validFrom, validTo := now.Add(-time.Hour), now.Add(24*time.Hour)
	serverCert, serverKey := ca.issue(t, "mall-goods", 1001, validFrom, validTo)
	clientCert, clientKey := ca.issue(t, "mall-bff", 2001, validFrom, validTo)
	otherCert, otherKey := ca.issue(t, "commerce-edge", 3001, validFrom, validTo)
	expiredCert, expiredKey := ca.issue(t, "mall-bff", 4001, now.Add(-2*time.Hour), now.Add(-time.Hour))
	rogueCert, rogueKey := rogueCA.issue(t, "mall-bff", 5001, validFrom, validTo)

	return fixtures{
		dir:       dir,
		caFile:    caFile,
		server:    writePair(t, dir, "server", serverCert, serverKey),
		client:    writePair(t, dir, "client", clientCert, clientKey),
		otherName: writePair(t, dir, "other", otherCert, otherKey),
		expired:   writePair(t, dir, "expired", expiredCert, expiredKey),
		rogue:     writePair(t, dir, "rogue", rogueCert, rogueKey),
		ca:        ca,
		rogueCA:   rogueCA,
	}
}

func startEchoServer(t *testing.T, cfg *tls.Config) (string, <-chan *x509.Certificate) {
	t.Helper()
	serverCfg := cfg.Clone()
	seen := make(chan *x509.Certificate, 8)
	verify := serverCfg.VerifyConnection
	serverCfg.VerifyConnection = func(state tls.ConnectionState) error {
		if verify != nil {
			if err := verify(state); err != nil {
				return err
			}
		}
		if len(state.PeerCertificates) > 0 {
			seen <- state.PeerCertificates[0]
		}
		return nil
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", serverCfg)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				tlsConn, ok := c.(*tls.Conn)
				if !ok {
					return
				}
				if err := tlsConn.Handshake(); err != nil {
					return
				}
				_, _ = io.Copy(tlsConn, tlsConn)
			}(conn)
		}
	}()
	return ln.Addr().String(), seen
}

func connectAndCheck(t *testing.T, addr string, cfg *tls.Config, seen <-chan *x509.Certificate) (*tls.Conn, *x509.Certificate, *x509.Certificate) {
	t.Helper()
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp", addr, cfg)
	if err != nil {
		t.Fatalf("tls dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	state := conn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		t.Fatal("client saw no server certificate")
	}
	serverLeaf := state.PeerCertificates[0]
	select {
	case clientLeaf := <-seen:
		return conn, serverLeaf, clientLeaf
	case <-time.After(2 * time.Second):
		t.Fatal("server did not observe the client certificate")
		return nil, nil, nil
	}
}

func roundTrip(t *testing.T, conn *tls.Conn) {
	t.Helper()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(buf) != "ping" {
		t.Fatalf("echo = %q, want ping", string(buf))
	}
}

func TestMutualHandshakeSucceedsAndExposesServiceIdentities(t *testing.T) {
	f := newFixtures(t)
	serverCfg, err := mtls.ServerConfig(f.server.certFile, f.server.keyFile, f.caFile, []string{"mall-bff"})
	if err != nil {
		t.Fatalf("server config: %v", err)
	}
	clientCfg, err := mtls.ClientConfig(f.client.certFile, f.client.keyFile, f.caFile, "mall-goods")
	if err != nil {
		t.Fatalf("client config: %v", err)
	}
	addr, seen := startEchoServer(t, serverCfg)
	conn, serverLeaf, clientLeaf := connectAndCheck(t, addr, clientCfg, seen)
	if serverLeaf.Subject.CommonName != "mall-goods" {
		t.Errorf("client verified server identity %q, want mall-goods", serverLeaf.Subject.CommonName)
	}
	if clientLeaf.Subject.CommonName != "mall-bff" {
		t.Errorf("server verified client identity %q, want mall-bff", clientLeaf.Subject.CommonName)
	}
	roundTrip(t, conn)
}

func TestHandshakeRejectsWrongCertificates(t *testing.T) {
	f := newFixtures(t)
	now := time.Now()
	expiredServerCert, expiredServerKey := f.ca.issue(t, "mall-goods", 6001, now.Add(-2*time.Hour), now.Add(-time.Hour))
	expiredServer := writePair(t, f.dir, "expired-server", expiredServerCert, expiredServerKey)
	otherServerCert, otherServerKey := f.ca.issue(t, "other-service", 6002, now.Add(-time.Hour), now.Add(24*time.Hour))
	otherServer := writePair(t, f.dir, "other-server", otherServerCert, otherServerKey)
	rogueServerCert, rogueServerKey := f.rogueCA.issue(t, "mall-goods", 6003, now.Add(-time.Hour), now.Add(24*time.Hour))
	rogueServer := writePair(t, f.dir, "rogue-server", rogueServerCert, rogueServerKey)

	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(f.ca.pem) {
		t.Fatal("append CA")
	}
	noClientCert := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: "mall-goods"}

	tests := []struct {
		name       string
		server     pairFiles
		client     func() (*tls.Config, error)
		serverCA   string
		serverName string
	}{
		{
			name: "client signed by untrusted CA", server: f.server, serverCA: f.caFile,
			client: func() (*tls.Config, error) {
				return mtls.ClientConfig(f.rogue.certFile, f.rogue.keyFile, f.caFile, "mall-goods")
			},
		},
		{
			name: "expired client certificate", server: f.server, serverCA: f.caFile,
			client: func() (*tls.Config, error) {
				return mtls.ClientConfig(f.expired.certFile, f.expired.keyFile, f.caFile, "mall-goods")
			},
		},
		{
			name: "client certificate for another service", server: f.server, serverCA: f.caFile,
			client: func() (*tls.Config, error) {
				return mtls.ClientConfig(f.otherName.certFile, f.otherName.keyFile, f.caFile, "mall-goods")
			},
		},
		{
			name: "server signed by untrusted CA", server: rogueServer, serverCA: f.caFile,
			client: func() (*tls.Config, error) {
				return mtls.ClientConfig(f.client.certFile, f.client.keyFile, f.caFile, "mall-goods")
			},
		},
		{
			name: "expired server certificate", server: expiredServer, serverCA: f.caFile,
			client: func() (*tls.Config, error) {
				return mtls.ClientConfig(f.client.certFile, f.client.keyFile, f.caFile, "mall-goods")
			},
		},
		{
			name: "server certificate for another service", server: otherServer, serverCA: f.caFile,
			client: func() (*tls.Config, error) {
				return mtls.ClientConfig(f.client.certFile, f.client.keyFile, f.caFile, "mall-goods")
			},
		},
		{
			name: "no client certificate", server: f.server, serverCA: f.caFile,
			client: func() (*tls.Config, error) { return noClientCert, nil },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			serverCfg, err := mtls.ServerConfig(tc.server.certFile, tc.server.keyFile, tc.serverCA, []string{"mall-bff"})
			if err != nil {
				t.Fatalf("server config: %v", err)
			}
			clientCfg, err := tc.client()
			if err != nil {
				t.Fatalf("client config: %v", err)
			}
			addr, _ := startEchoServer(t, serverCfg)
			conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp", addr, clientCfg)
			if err != nil {
				return
			}
			defer conn.Close()
			// Under TLS 1.3 the client can finish its side of the handshake
			// before it reads the server's certificate alert. The connection
			// must fail before any application byte is echoed back.
			_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
			_, _ = conn.Write([]byte("x"))
			buf := make([]byte, 1)
			if _, readErr := conn.Read(buf); readErr == nil {
				t.Fatal("handshake succeeded; the invalid certificate must be rejected")
			}
		})
	}
}

func TestCertificateRotationTakesEffectWithoutRestart(t *testing.T) {
	f := newFixtures(t)
	serverCfg, err := mtls.ServerConfig(f.server.certFile, f.server.keyFile, f.caFile, []string{"mall-bff"})
	if err != nil {
		t.Fatalf("server config: %v", err)
	}
	clientCfg, err := mtls.ClientConfig(f.client.certFile, f.client.keyFile, f.caFile, "mall-goods")
	if err != nil {
		t.Fatalf("client config: %v", err)
	}
	addr, seen := startEchoServer(t, serverCfg)

	conn1, serverLeaf1, clientLeaf1 := connectAndCheck(t, addr, clientCfg, seen)
	if serverLeaf1.SerialNumber.Int64() != 1001 || clientLeaf1.SerialNumber.Int64() != 2001 {
		t.Fatalf("initial serials = server %s client %s, want 1001/2001", serverLeaf1.SerialNumber, clientLeaf1.SerialNumber)
	}
	roundTrip(t, conn1)

	// Rotate the server certificate while the old connection stays open.
	now := time.Now()
	newServerCert, newServerKey := f.ca.issue(t, "mall-goods", 1002, now.Add(-time.Minute), now.Add(24*time.Hour))
	replacePair(t, f.server, newServerCert, newServerKey)

	roundTrip(t, conn1)
	conn2, serverLeaf2, clientLeaf2 := connectAndCheck(t, addr, clientCfg, seen)
	if serverLeaf2.SerialNumber.Int64() != 1002 {
		t.Fatalf("server serial after rotation = %s, want 1002", serverLeaf2.SerialNumber)
	}
	if clientLeaf2.SerialNumber.Int64() != 2001 {
		t.Fatalf("client serial unexpectedly changed to %s", clientLeaf2.SerialNumber)
	}
	roundTrip(t, conn2)

	// Rotate the client certificate too; existing connections and new ones both work.
	newClientCert, newClientKey := f.ca.issue(t, "mall-bff", 2002, now.Add(-time.Minute), now.Add(24*time.Hour))
	replacePair(t, f.client, newClientCert, newClientKey)

	roundTrip(t, conn1)
	roundTrip(t, conn2)
	conn3, serverLeaf3, clientLeaf3 := connectAndCheck(t, addr, clientCfg, seen)
	if serverLeaf3.SerialNumber.Int64() != 1002 || clientLeaf3.SerialNumber.Int64() != 2002 {
		t.Fatalf("serials after client rotation = server %s client %s, want 1002/2002",
			serverLeaf3.SerialNumber, clientLeaf3.SerialNumber)
	}
	roundTrip(t, conn3)
}

func TestConfigRejectsIncompleteSettings(t *testing.T) {
	f := newFixtures(t)
	if _, err := mtls.ServerConfig(f.server.certFile, f.server.keyFile, f.caFile, nil); err == nil {
		t.Fatal("server config accepted an empty allowed-client list")
	}
	if _, err := mtls.ClientConfig("", f.client.keyFile, f.caFile, "mall-goods"); err == nil {
		t.Fatal("client config accepted a missing certificate path")
	}
	if _, err := mtls.ClientConfig(f.client.certFile, f.client.keyFile, f.caFile, ""); err == nil {
		t.Fatal("client config accepted an empty server name")
	}
}

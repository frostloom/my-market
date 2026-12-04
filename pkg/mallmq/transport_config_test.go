package mallmq

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	rmq "github.com/apache/rocketmq-clients/golang/v5"
	v2 "github.com/apache/rocketmq-clients/golang/v5/protocol/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"math/big"
	"net"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
)

func TestProcessFactoryRejectsBadAck(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeProxy{response: &v2.AckMessageResponse{Status: &v2.Status{Code: v2.Code_OK}}}
	s := grpc.NewServer()
	v2.RegisterMessagingServiceServer(s, f)
	go s.Serve(l)
	defer s.Stop()
	c := validConfig()
	c.Plaintext = true
	c.DialTimeout = 5 * time.Second
	c.Endpoint = l.Addr().String()
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := initTransport(c); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	// Same-policy constructors must not write the factory while clients run.
	c.ConsumerGroup = "mall_verify_factory"
	c.Topics = map[string]TopicType{"mall_verify_normal": Normal}
	port := l.Addr().(*net.TCPAddr).Port
	f.endpoints = &v2.Endpoints{Scheme: v2.AddressScheme_IPv4, Addresses: []*v2.Address{{Host: "127.0.0.1", Port: int32(port)}}}
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%2 == 0 {
				p, err := NewPublisher(c)
				if err != nil {
					t.Error(err)
					return
				}
				if err := p.Close(); err != nil {
					t.Error(err)
				}
				return
			}
			r, err := NewReceiver(c)
			if err != nil {
				t.Error(err)
				return
			}
			if err := r.Close(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for _, change := range []func(*Config){func(c *Config) { c.RequestTimeout += time.Second }, func(c *Config) { c.DialTimeout += time.Second }, func(c *Config) { c.Plaintext = false }} {
		different := c
		change(&different)
		if initTransport(different) == nil {
			t.Fatal("conflicting process transport accepted")
		}
	}
	if err := initTransport(c); err != nil {
		t.Fatal("conflict altered initial policy", err)
	}
	if _, err := rmq.NewRpcClient("example.org:28081"); err == nil {
		t.Fatal("arbitrary plaintext RPC target accepted")
	}
	// The original RED passed explicit public plaintext credentials. After
	// initialization the immutable policy supplies these to all actual RPCs.
	rpc, err := rmq.NewRpcClient(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer rpc.GracefulStop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = rpc.AckMessage(ctx, ackReq())
	if err == nil {
		t.Fatal("actual public SDK factory accepted empty OK ACK; interceptor not installed")
	}
}

// TLS policy runs in a fresh test process: never restore/swap global factories
// in a process containing already running plaintext clients.
func TestProcessFactoryVerifiedTLS(t *testing.T) {
	if os.Getenv("MALLMQ_TEST_TLS_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestProcessFactoryVerifiedTLS$", "-test.v")
		cmd.Env = append(os.Environ(), "MALLMQ_TEST_TLS_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("TLS child: %v %s", err, out)
		}
		return
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mallmq-test"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"mallmq-test"}, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, _ := x509.MarshalECPrivateKey(key)
	pair, err := tls.X509KeyPair(certPEM, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}})))
	v2.RegisterMessagingServiceServer(server, &fakeProxy{response: okAck()})
	go server.Serve(listener)
	defer server.Stop()
	c := validConfig()
	c.Endpoint = listener.Addr().String()
	c.Plaintext = false
	c.TLSRootCAPEM = certPEM
	c.TLSServerName = "mallmq-test"
	if err := initTransport(c); err != nil {
		t.Fatal(err)
	}
	rpc, err := rmq.NewRpcClient(c.Endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer rpc.GracefulStop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := rpc.AckMessage(ctx, ackReq()); err != nil {
		t.Fatal(err)
	}
	other := c
	other.TLSServerName = "wrong"
	if initTransport(other) == nil {
		t.Fatal("TLS fingerprint conflict accepted")
	}
	other = c
	other.TLSRootCAPEM = nil
	if initTransport(other) == nil {
		t.Fatal("TLS root fingerprint conflict accepted")
	}
}

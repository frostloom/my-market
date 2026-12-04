package mallmq

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	rmq "github.com/apache/rocketmq-clients/golang/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

// The SDK drops NewClient's ConnOptions. The controller explicitly permits one
// startup-only installation on exported NewRpcClient, before any SDK client.
// All SDK construction in this process must be owned by mallmq; no restoring,
// per-test swapping, or later global mutation is supported.
type transportPolicy struct {
	plaintext     bool
	ca            [32]byte
	serverName    string
	dial, request time.Duration
}

var processTransport struct {
	mu        sync.Mutex
	installed bool
	policy    transportPolicy
}

func privateTarget(target string) bool {
	if strings.Contains(target, "://") {
		u, err := url.Parse(target)
		if err != nil || u.Scheme != "ip" || u.Host != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			return false
		}
		target = strings.TrimPrefix(u.Path, "/")
		if target == "" {
			target = u.Host
		}
	}
	// The SDK resolver may produce a list; every address must be private.
	addresses := strings.FieldsFunc(target, func(r rune) bool { return r == ',' || r == ';' })
	if len(addresses) == 0 {
		return false
	}
	for _, endpoint := range addresses {
		host, _, err := net.SplitHostPort(endpoint)
		if err != nil {
			return false
		}
		if host == "rmq-proxy" {
			continue
		}
		ip := net.ParseIP(host)
		if !ip.IsLoopback() {
			return false
		}
	}
	return true
}
func transportSettings(c Config) (transportPolicy, *tls.Config, error) {
	p := transportPolicy{plaintext: c.Plaintext, ca: sha256.Sum256(c.TLSRootCAPEM), serverName: c.TLSServerName, dial: c.DialTimeout, request: c.RequestTimeout}
	if c.DialTimeout <= 0 || c.DialTimeout > time.Minute {
		return p, nil, errors.New("mallmq: dial timeout must be 0..1m exclusive of zero")
	}
	if c.Plaintext {
		if len(c.TLSRootCAPEM) > 0 || c.TLSServerName != "" || !privateTarget(c.Endpoint) {
			return p, nil, errors.New("mallmq: plaintext only for loopback or approved private rmq-proxy; no TLS options")
		}
		return p, nil, nil
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		roots = x509.NewCertPool()
	}
	if len(c.TLSRootCAPEM) > 0 && !roots.AppendCertsFromPEM(c.TLSRootCAPEM) {
		return p, nil, errors.New("mallmq: invalid TLS CA PEM")
	}
	return p, &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: c.TLSServerName}, nil
}
func initTransport(c Config) error {
	policy, tlsConfig, err := transportSettings(c)
	if err != nil {
		return err
	}
	processTransport.mu.Lock()
	defer processTransport.mu.Unlock()
	if processTransport.installed {
		if processTransport.policy != policy {
			return errors.New("mallmq: conflicting immutable process transport policy")
		}
		return nil
	}
	original := rmq.NewRpcClient
	var transportCredentials credentials.TransportCredentials
	if policy.plaintext {
		transportCredentials = insecure.NewCredentials()
	} else {
		transportCredentials = credentials.NewTLS(tlsConfig)
	}
	rmq.NewRpcClient = func(target string, opts ...rmq.RpcClientOption) (rmq.RpcClient, error) {
		if policy.plaintext && !privateTarget(target) {
			return nil, fmt.Errorf("mallmq: refuse non-private plaintext RPC target")
		}
		// Preserve caller/default options; final secure policy overrides TLS defaults
		// and any caller dial credentials. No secret or receipt appears in errors.
		opts = append(opts, rmq.WithRpcClientTimeout(policy.request), rmq.WithRpcClientConnOption(rmq.WithTLSConfig(tlsConfig), rmq.WithDialTimeout(policy.dial), rmq.WithDialOptions(grpc.WithTransportCredentials(transportCredentials), grpc.WithChainUnaryInterceptor(ackInterceptor))))
		return original(target, opts...)
	}
	processTransport.policy = policy
	processTransport.installed = true
	return nil
}

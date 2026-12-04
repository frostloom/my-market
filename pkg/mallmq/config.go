package mallmq

import (
	"errors"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type TopicType string

const (
	Normal TopicType = "NORMAL"
	Delay  TopicType = "DELAY"
)

// Config declares initialized topics explicitly; publisher instances cannot mix types.
// Credentials come from the caller's environment, never from global SDK settings.
type Config struct {
	Endpoint             string
	Topics               map[string]TopicType
	ConsumerGroup        string
	RequestTimeout       time.Duration
	AwaitDuration        time.Duration
	MaxDelay             time.Duration
	AccessKey, SecretKey string
	// Plaintext is restricted to loopback and the approved private rmq-proxy.
	Plaintext     bool
	TLSRootCAPEM  []byte
	TLSServerName string
	DialTimeout   time.Duration
}

var resourceName = regexp.MustCompile(`^[%|a-zA-Z0-9_-]+$`)

func (c Config) Validate() error {
	host, port, err := net.SplitHostPort(c.Endpoint)
	n, perr := strconv.Atoi(port)
	if err != nil || perr != nil || n < 1 || n > 65535 || host == "" || strings.ContainsAny(host, " /?#@\t\n\r") || (net.ParseIP(host) == nil && !regexp.MustCompile(`^[a-zA-Z0-9.-]+$`).MatchString(host)) {
		return errors.New("mallmq: endpoint must be host:port without scheme or path")
	}
	if c.RequestTimeout <= 0 || c.RequestTimeout > time.Minute || c.AwaitDuration <= 0 || c.AwaitDuration > time.Minute {
		return errors.New("mallmq: require independent 0 < await, request timeout <= 1m")
	}
	if c.MaxDelay <= 0 || c.MaxDelay > 24*time.Hour {
		return errors.New("mallmq: delay window must be positive and at most 24h")
	}
	if len(c.Topics) == 0 {
		return errors.New("mallmq: explicit topics required")
	}
	for name, kind := range c.Topics {
		if !resourceName.MatchString(name) || len(name) > 127 || (kind != Normal && kind != Delay) {
			return errors.New("mallmq: invalid topic name or unsupported type")
		}
	}
	if c.ConsumerGroup != "" && (!resourceName.MatchString(c.ConsumerGroup) || len(c.ConsumerGroup) > 120) {
		return errors.New("mallmq: invalid consumer group")
	}
	if (c.AccessKey == "") != (c.SecretKey == "") {
		return errors.New("mallmq: credentials must be supplied together")
	}
	_, _, transportErr := transportSettings(c)
	return transportErr
}
func (c Config) snapshot() Config {
	c.TLSRootCAPEM = append([]byte(nil), c.TLSRootCAPEM...)
	topics := make(map[string]TopicType, len(c.Topics))
	for k, v := range c.Topics {
		topics[k] = v
	}
	c.Topics = topics
	return c
}

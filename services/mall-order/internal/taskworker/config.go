package taskworker

import (
	"errors"
	"github.com/frostloom/my-market/pkg/mallmq"
	"net"
	"os"
	"regexp"
	"strconv"
	"time"
)

// ConfigFromEnv constructs one immutable process policy. Both publishers,
// route checks and the receiver derive from it; no SDK global/env mutation.
func ConfigFromEnv(getenv func(string) string) (mallmq.Config, error) {
	c := mallmq.Config{Endpoint: getenv("MALLMQ_ENDPOINT"), AccessKey: getenv("MALLMQ_ACCESS_KEY"), SecretKey: getenv("MALLMQ_SECRET_KEY"), TLSServerName: getenv("MALLMQ_TLS_SERVER_NAME"), RequestTimeout: 5 * time.Second, AwaitDuration: 5 * time.Second, DialTimeout: 5 * time.Second, MaxDelay: 24 * time.Hour, Topics: map[string]mallmq.TopicType{WorkTopic: mallmq.Normal, DeadlineTopic: mallmq.Delay, EventsTopic: mallmq.Normal}}
	if v := getenv("MALLMQ_PLAINTEXT"); v != "" {
		value, err := strconv.ParseBool(v)
		if err != nil {
			return c, errors.New("invalid MALLMQ_PLAINTEXT")
		}
		c.Plaintext = value
	}
	if path := getenv("MALLMQ_TLS_CA_FILE"); path != "" {
		pem, err := os.ReadFile(path)
		if err != nil {
			return c, errors.New("cannot read MALLMQ_TLS_CA_FILE")
		}
		c.TLSRootCAPEM = pem
	}
	return c, c.Validate()
}
func ConsumerGroupFromEnv(getenv func(string) string) (string, error) {
	group := getenv("TASK4B_VERIFY_GROUP")
	if group == "" {
		return Group, nil
	}
	loopback := func(addr string) bool {
		host, _, e := net.SplitHostPort(addr)
		ip := net.ParseIP(host)
		return e == nil && ip != nil && ip.IsLoopback()
	}
	if getenv("TASK4B_REAL_PROBE") != "1" || getenv("R4_VERIFICATION_OWNER") != "task9-020a775-r4-seckill" || getenv("R4_VERIFICATION_PROJECT") != "my-market-r4-verify" || !regexp.MustCompile(`^mall_order_worker_verify_[0-9a-f]{32}$`).MatchString(group) || !loopback(getenv("MALLMQ_ENDPOINT")) || !loopback(getenv("ORDER_ADDR")) {
		return "", errors.New("verification group requires exact owned probe on loopback")
	}
	return group, nil
}
func TopicConfig(c mallmq.Config, topics map[string]mallmq.TopicType) mallmq.Config {
	c.Topics = topics
	return c
}

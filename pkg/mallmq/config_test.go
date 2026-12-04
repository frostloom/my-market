package mallmq

import (
	"strings"
	"testing"
	"time"
)

func validConfig() Config {
	return Config{Endpoint: "127.0.0.1:28081", Topics: map[string]TopicType{"mall_verify_normal": Normal, "mall_verify_delay": Delay}, DialTimeout: 5 * time.Second, Plaintext: true, RequestTimeout: 5 * time.Second, AwaitDuration: time.Second, MaxDelay: 24 * time.Hour}
}
func TestBrokerResourceNamesRejectDotsAndLength(t *testing.T) {
	for _, name := range []string{"mall.verify.task1.normal", strings.Repeat("a", 128)} {
		c := validConfig()
		c.Topics = map[string]TopicType{name: Normal}
		if c.Validate() == nil {
			t.Errorf("broker-invalid topic accepted len=%d", len(name))
		}
	}
	for _, name := range []string{"mall.verify.task1.normal", strings.Repeat("a", 121)} {
		c := validConfig()
		c.ConsumerGroup = name
		if c.Validate() == nil {
			t.Errorf("broker-invalid group accepted len=%d", len(name))
		}
	}
	for _, name := range []string{"mall_verify_task1_normal", "A_|%z-1", strings.Repeat("a", 127)} {
		c := validConfig()
		c.Topics = map[string]TopicType{name: Normal}
		if err := c.Validate(); err != nil {
			t.Errorf("valid topic %q rejected: %v", name, err)
		}
	}
	c := validConfig()
	c.Topics = map[string]TopicType{"mall_verify_task1_normal": Normal}
	c.ConsumerGroup = strings.Repeat("a", 120)
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestFix1ConfigAllowsIndependentPollingWindows(t *testing.T) {
	for _, await := range []time.Duration{5 * time.Second, 6 * time.Second, time.Minute} {
		c := validConfig()
		c.AwaitDuration = await
		if err := c.Validate(); err != nil {
			t.Errorf("independent await %v rejected: %v", await, err)
		}
	}
	for _, d := range []time.Duration{0, -1, time.Minute + time.Nanosecond} {
		c := validConfig()
		c.AwaitDuration = d
		if c.Validate() == nil {
			t.Errorf("out of bounds await %v accepted", d)
		}
	}
}
func TestConfigRejectsInvalidEndpointAndWindow(t *testing.T) {
	for _, ep := range []string{"", "https://localhost:8081", "localhost", "host:0", "host:65536", "host:abc", "host:8081/path", " host:8081"} {
		t.Run(ep, func(t *testing.T) {
			c := validConfig()
			c.Endpoint = ep
			if c.Validate() == nil {
				t.Fatal("invalid endpoint accepted")
			}
		})
	}
	for _, d := range []time.Duration{-1, 0, 25 * time.Hour} {
		c := validConfig()
		c.MaxDelay = d
		if c.Validate() == nil {
			t.Errorf("invalid delay window %v accepted", d)
		}
	}
	c := validConfig()
	c.RequestTimeout = 0
	if c.Validate() == nil {
		t.Fatal("unbounded timeout accepted")
	}
	c = validConfig()
	c.Topics["mall_verify_normal"] = "FIFO"
	if c.Validate() == nil {
		t.Fatal("unsupported type accepted")
	}
	if err := validConfig().Validate(); err != nil {
		t.Fatal(err)
	}
}

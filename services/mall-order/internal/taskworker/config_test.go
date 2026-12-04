package taskworker

import (
	"strings"
	"testing"
	"time"
)

func TestConfigExplicitEnvAndDefaults(t *testing.T) {
	env := map[string]string{"MALLMQ_ENDPOINT": "127.0.0.1:28081", "MALLMQ_PLAINTEXT": "true"}
	cfg, err := ConfigFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RequestTimeout != 5*time.Second || cfg.AwaitDuration != 5*time.Second || cfg.DialTimeout != 5*time.Second || cfg.MaxDelay != 24*time.Hour || !cfg.Plaintext {
		t.Fatalf("unexpected config: timeout=%s await=%s dial=%s", cfg.RequestTimeout, cfg.AwaitDuration, cfg.DialTimeout)
	}
	for _, key := range []string{"MALLMQ_PLAINTEXT", "MALLMQ_ACCESS_KEY", "MALLMQ_TLS_CA_FILE"} {
		t.Run(key, func(t *testing.T) {
			bad := map[string]string{"MALLMQ_ENDPOINT": "127.0.0.1:28081", key: "bad-value"}
			if _, err := ConfigFromEnv(func(k string) string { return bad[k] }); err == nil {
				t.Fatal("invalid env accepted")
			}
		})
	}
	delete(env, "MALLMQ_PLAINTEXT")
	cfg, err = ConfigFromEnv(func(k string) string { return env[k] })
	if err != nil || cfg.Plaintext {
		t.Fatalf("default plaintext=%v err=%v", cfg.Plaintext, err)
	}
}
func TestVerificationGroupGuard(t *testing.T) {
	env := map[string]string{"TASK4B_VERIFY_GROUP": "mall_order_worker_verify_" + strings.Repeat("a", 32), "TASK4B_REAL_PROBE": "1", "R4_VERIFICATION_OWNER": "task9-020a775-r4-seckill", "R4_VERIFICATION_PROJECT": "my-market-r4-verify", "MALLMQ_ENDPOINT": "127.0.0.1:28081", "ORDER_ADDR": "127.0.0.1:29912"}
	get := func(k string) string { return env[k] }
	if got, e := ConsumerGroupFromEnv(get); e != nil || got != env["TASK4B_VERIFY_GROUP"] {
		t.Fatalf("group=%s err=%v", got, e)
	}
	for _, key := range []string{"TASK4B_REAL_PROBE", "R4_VERIFICATION_OWNER", "R4_VERIFICATION_PROJECT", "MALLMQ_ENDPOINT", "ORDER_ADDR", "TASK4B_VERIFY_GROUP"} {
		old := env[key]
		env[key] = "bad"
		if _, e := ConsumerGroupFromEnv(get); e == nil {
			t.Errorf("unguarded %s", key)
		}
		env[key] = old
	}
	delete(env, "TASK4B_VERIFY_GROUP")
	if got, e := ConsumerGroupFromEnv(get); e != nil || got != Group {
		t.Fatalf("default group=%s err=%v", got, e)
	}
}

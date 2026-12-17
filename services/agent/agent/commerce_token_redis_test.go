package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/frostloom/my-market/pkg/config"
)

func newRedisTokenUsageForTest(t *testing.T) (*goredis.Client, *RedisTokenUsage) {
	t.Helper()
	rdb := goredis.NewClient(&goredis.Options{
		Addr: config.Getenv("REDIS_ADDR", agentTestRedisAddr),
		DB:   agentTestRedisDB,
	})
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		rdb.Close()
		t.Skipf("redis not available: %v", err)
	}
	t.Cleanup(func() { rdb.Close() })
	return rdb, NewRedisTokenUsage(rdb)
}

func newTokenToolsForTest(t *testing.T, reader CommerceReader, secret string, usage TokenUsage, nonce string) *CommerceTools {
	t.Helper()
	tools, err := NewCommerceTools(CommerceConfig{
		Reader: reader,
		Now:    func() time.Time { return time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC) },
		Nonces: func() string { return nonce },
		Secret: []byte(secret),
		Usage:  usage,
	})
	if err != nil {
		t.Fatalf("NewCommerceTools: %v", err)
	}
	return tools
}

// A token previewed by one replica must confirm once on another replica, and
// its nonce must stay consumed across restarts because Redis holds the record.
func TestConfirmationTokenRedeemsOnceAcrossReplicas(t *testing.T) {
	rdb, usage := newRedisTokenUsageForTest(t)
	nonce := "replica-" + time.Now().Format("150405.000000000")
	_ = rdb.Del(context.Background(), confirmationUsedKeyPrefix+nonce).Err()

	reader := fakeCommerceReader{}
	previewTools := newTokenToolsForTest(t, reader, "shared-secret", usage, nonce)
	confirmTools := newTokenToolsForTest(t, reader, "shared-secret", NewRedisTokenUsage(rdb), nonce)
	ctx := context.Background()
	p := principal("subject-1")
	cmd := CartChangeCommand{ProductID: 9, Quantity: 1, CartVersion: 3}

	preview, err := previewTools.PreviewCartChange(ctx, p, cmd)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if _, err := confirmTools.ConfirmCartChange(ctx, p, preview.Token, cmd); err != nil {
		t.Fatalf("confirm on second replica: %v", err)
	}
	// Simulate a restarted process: new tools instance, same shared state.
	restarted := newTokenToolsForTest(t, reader, "shared-secret", NewRedisTokenUsage(rdb), nonce)
	if _, err := restarted.ConfirmCartChange(ctx, p, preview.Token, cmd); !errors.Is(err, ErrConfirmationTokenUsed) {
		t.Fatalf("replay after restart err = %v, want ErrConfirmationTokenUsed", err)
	}
}

func TestConfirmationTokenSecretMustMatchAcrossReplicas(t *testing.T) {
	_, usage := newRedisTokenUsageForTest(t)
	nonce := "secret-" + time.Now().Format("150405.000000000")
	reader := fakeCommerceReader{}
	issuer := newTokenToolsForTest(t, reader, "secret-a", usage, nonce)
	verifier := newTokenToolsForTest(t, reader, "secret-b", usage, nonce)
	ctx := context.Background()
	p := principal("subject-1")
	cmd := CartChangeCommand{ProductID: 9, Quantity: 1, CartVersion: 3}
	preview, err := issuer.PreviewCartChange(ctx, p, cmd)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if _, err := verifier.ConfirmCartChange(ctx, p, preview.Token, cmd); !errors.Is(err, ErrConfirmationTokenMismatch) {
		t.Fatalf("token signed with another secret err = %v, want ErrConfirmationTokenMismatch", err)
	}
}

func TestConfirmationTokenFailsClosedWhenStoreUnavailable(t *testing.T) {
	rdb := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	defer rdb.Close()
	reader := fakeCommerceReader{}
	issuer := newTokenToolsForTest(t, reader, "shared-secret", NewRedisTokenUsage(rdb), "unavailable-"+time.Now().Format("150405.000000000"))
	ctx := context.Background()
	p := principal("subject-1")
	cmd := CartChangeCommand{ProductID: 9, Quantity: 1, CartVersion: 3}
	// Issue using memory store so the failure is only in Redis consumption.
	memoryIssuer := newTokenToolsForTest(t, reader, "shared-secret", NewTokenUsage(), "unavailable-"+time.Now().Format("150405.000000000"))
	preview, err := memoryIssuer.PreviewCartChange(ctx, p, cmd)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	confirm := newTokenToolsForTest(t, reader, "shared-secret", issuer.usage, "unused")
	if _, err := confirm.ConfirmCartChange(ctx, p, preview.Token, cmd); !errors.Is(err, ErrConfirmationTokenStore) {
		t.Fatalf("confirm with unavailable redis err = %v, want ErrConfirmationTokenStore", err)
	}
}

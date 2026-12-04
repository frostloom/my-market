package store

import (
	"context"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/redis/go-redis/v9"
)

func TestLifecycleRedisOwnershipRejectsDelayedCommands(t *testing.T) {
	mr := miniredis.RunT(t)
	r := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer r.Close()
	ctx := context.Background()
	const id = 77
	if err := r.HSet(ctx, seckill.MetaKey(id), "status", "2", "incarnation", "first").Err(); err != nil {
		t.Fatal(err)
	}
	first, gated, err := closeActivityGate(ctx, r, id)
	if err != nil || !gated {
		t.Fatal(first, gated, err)
	}
	if err := reopenActivityGate(ctx, r, id, first); err != nil {
		t.Fatal(err)
	}
	second, gated, err := closeActivityGate(ctx, r, id)
	if err != nil || !gated {
		t.Fatal(second, gated, err)
	}
	if err := reopenActivityGate(ctx, r, id, first); err == nil {
		t.Fatal("stale open accepted")
	}
	if applied, err := dropActivityGate(ctx, r, id, first); err != nil || applied {
		t.Fatal("stale drop applied", applied, err)
	}
	code, err := ownClosing.Run(ctx, r, []string{seckill.MetaKey(id), seckill.ClosedKey(id)}, "", first, "first").Int()
	if err != nil || code != -2 {
		t.Fatal("delayed close overwrote newer owner", code, err)
	}
	if got := r.HGet(ctx, seckill.MetaKey(id), "close_owner").Val(); got != second {
		t.Fatal(got)
	}
	// Even if an activity's old Redis snapshot disappeared and was re-materialized
	// after an aborted operation, an old CAS must not gate the new incarnation.
	if err := r.HDel(ctx, seckill.MetaKey(id), "close_owner").Err(); err != nil {
		t.Fatal(err)
	}
	if err := r.HSet(ctx, seckill.MetaKey(id), "status", "2", "incarnation", "new").Err(); err != nil {
		t.Fatal(err)
	}
	code, err = ownClosing.Run(ctx, r, []string{seckill.MetaKey(id), seckill.ClosedKey(id)}, "", first, "first").Int()
	if err != nil || code != -2 {
		t.Fatal("old incarnation close accepted", code, err)
	}
	if got := r.HGet(ctx, seckill.MetaKey(id), "status").Val(); got != "2" {
		t.Fatal(got)
	}
}

package seckill

import (
	"context"
	_ "embed"

	"github.com/redis/go-redis/v9"
)

//go:embed lua/freeze_legacy.lua
var freezeLegacyLua string

var freezeLegacyScript = redis.NewScript(freezeLegacyLua)

// FreezeLegacyGate permanently closes one legacy activity's reservation gate.
// It is a single atomic Lua step: the gate status, close owner and the permanent
// `frozen` marker are written together, so a delayed old close/open can never
// reopen it and no caller can observe a half-frozen snapshot.
//
// Returns:
//   - closed=true  the gate was closed by this call;
//   - closed=false the snapshot was already frozen (idempotent retry);
//   - metaPresent=false no warmup snapshot exists, which is proof the activity was
//     never warmed. No keys are fabricated.
func FreezeLegacyGate(ctx context.Context, rdb redis.Cmdable, activityID uint64, owner string) (closed, metaPresent bool, err error) {
	if activityID == 0 {
		return false, false, ErrCorruptState
	}
	if len(owner) != 32 || !isLowerHex(owner) {
		return false, false, ErrCorruptState
	}
	code, err := freezeLegacyScript.Run(ctx, rdb, []string{MetaKey(activityID)}, owner).Int()
	if err != nil {
		return false, false, err
	}
	switch code {
	case 1:
		return true, true, nil
	case 0:
		return false, true, nil
	case 2:
		return false, false, nil
	default:
		return false, false, ErrCorruptState
	}
}

func isLowerHex(s string) bool {
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/redis/go-redis/v9"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const lifecycleTimeout = 5 * time.Second

// lockActivity is the cross-process lifecycle boundary. Persistence acquires it
// before inserting a ticket, so End cannot observe a pending-to-ticket handoff
// between its independent stores. Locks are owned by the caller's transaction.
func lockActivity(tx *gorm.DB, id uint64) (*ActivityRow, error) {
	var row ActivityRow
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func lifecycleContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, lifecycleTimeout)
}

// Redis ownership fences delayed commands that outlive a failed SQL connection.
// Reopening retains close_owner; a later operation replaces it only by CAS. Thus
// a delayed old close/open/drop cannot overwrite a newer operation's decision.
var ownClosing = redis.NewScript(`
 local t=redis.call('TYPE',KEYS[1]).ok
 if t=='none' then return 0 end
 if t~='hash' then return -1 end
 if redis.call('EXISTS',KEYS[2])==1 then return -2 end
 local previous=redis.call('HGET',KEYS[1],'close_owner') or ''
 if previous~=ARGV[1] or (redis.call('HGET',KEYS[1],'incarnation') or '')~=ARGV[3] then return -2 end
 redis.call('HSET',KEYS[1],'status',3,'close_owner',ARGV[2]);return 1
`)
var ownOpening = redis.NewScript(`
 if redis.call('TYPE',KEYS[1]).ok~='hash' then return 0 end
 if redis.call('EXISTS',KEYS[2])==1 then return 0 end
 if redis.call('HGET',KEYS[1],'frozen')=='1' then return -3 end
 if redis.call('HGET',KEYS[1],'close_owner')~=ARGV[1] then return 0 end
 if redis.call('HGET',KEYS[1],'status')~='3' then return 0 end
 redis.call('HSET',KEYS[1],'status',2);return 1
`)
var ownDrop = redis.NewScript(`
 local function typ(k) return redis.call('TYPE',k).ok end
 local expected={'string','hash','hash','hash','set','string'}
 for i=1,6 do local t=typ(KEYS[i]);if t~='none' and t~=expected[i] then return -1 end end
 if typ(KEYS[3])=='hash' then
  if redis.call('HGET',KEYS[3],'close_owner')~=ARGV[1] or redis.call('HGET',KEYS[3],'status')~='3' then return 0 end
 end
 if redis.call('HLEN',KEYS[4])>0 then return 0 end
 redis.call('DEL',KEYS[1],KEYS[2],KEYS[3],KEYS[4],KEYS[5])
 redis.call('SET',KEYS[6],1);return 1
`)

func closeActivityGate(ctx context.Context, rdb redis.Cmdable, id uint64) (string, bool, error) {
	previous, err := rdb.HGet(ctx, seckill.MetaKey(id), "close_owner").Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return "", false, err
	}
	incarnation, err := rdb.HGet(ctx, seckill.MetaKey(id), "incarnation").Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return "", false, err
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", false, err
	}
	owner := hex.EncodeToString(random[:])
	code, err := ownClosing.Run(ctx, rdb, []string{seckill.MetaKey(id), seckill.ClosedKey(id)}, previous, owner, incarnation).Int()
	if err != nil {
		return "", false, err
	}
	if code < 0 {
		return "", false, fmt.Errorf("%w: close ownership refused", ErrEndBlocked)
	}
	return owner, code == 1, nil
}
func reopenActivityGate(ctx context.Context, rdb redis.Cmdable, id uint64, owner string) error {
	code, err := ownOpening.Run(ctx, rdb, []string{seckill.MetaKey(id), seckill.ClosedKey(id)}, owner).Int()
	if err != nil {
		return err
	}
	if code == -3 {
		// A frozen legacy cutover snapshot is permanent: an aborted End may not
		// reopen it, so the evidence and the closed producer gate survive.
		return fmt.Errorf("%w: activity %d is frozen for legacy cutover", ErrEndBlocked, id)
	}
	if code != 1 {
		return fmt.Errorf("%w: reopen ownership refused", ErrEndBlocked)
	}
	return nil
}
func dropActivityGate(ctx context.Context, rdb redis.Cmdable, id uint64, owner string) (bool, error) {
	keys := []string{seckill.StockKey(id), seckill.BuyerKey(id), seckill.MetaKey(id), seckill.PendingKey(id), seckill.RestockKey(id), seckill.ClosedKey(id)}
	code, err := ownDrop.Run(ctx, rdb, keys, owner).Int()
	if err != nil {
		return false, err
	}
	if code < 0 {
		return false, seckill.ErrCorruptState
	}
	return code == 1, nil
}

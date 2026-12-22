// Package actionstate holds the shared subagent-owned action record, store and
// audit event contracts used by remote write skills.
package actionstate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

const (
	actionRecordTTL = 24 * time.Hour
	actionLockTTL   = 15 * time.Second
	actionLockWait  = 10 * time.Second
	releaseLockLua  = `if redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("del", KEYS[1]) else return 0 end`
)

// Step is one checkpointed step of a multi-step subagent action.
type Step struct {
	Index            int       `json:"index"`
	Tool             string    `json:"tool,omitempty"`
	ProductID        int64     `json:"product_id,omitempty"`
	SKUID            int64     `json:"sku_id,omitempty"`
	Quantity         int64     `json:"quantity,omitempty"`
	OriginalQuantity int64     `json:"original_quantity,omitempty"`
	OperationID      string    `json:"operation_id,omitempty"`
	Status           string    `json:"status"`
	Error            string    `json:"error,omitempty"`
	UpdatedAt        time.Time `json:"updated_at,omitempty"`
}

// Record is a subagent-owned pending write action: opaque id, bound caller,
// resolved arguments, status and any subagent-private execution anchor.
type Record struct {
	ActionID           string         `json:"action_id"`
	Skill              string         `json:"skill"`
	Tool               string         `json:"tool"`
	SubjectID          string         `json:"subject_id"`
	SessionID          string         `json:"session_id"`
	WorkspaceID        uint64         `json:"workspace_id"`
	TaskID             string         `json:"task_id,omitempty"`
	Preview            string         `json:"preview"`
	Args               map[string]any `json:"args"`
	Token              string         `json:"token,omitempty"`
	IdemKey            string         `json:"idem_key,omitempty"`
	Status             string         `json:"status"`
	CancelPolicy       string         `json:"cancel_policy"`
	ConfirmationLevel  int            `json:"confirmation_level"`
	Irreversible       bool           `json:"irreversible"`
	Retryable          bool           `json:"retryable,omitempty"`
	Attempts           int            `json:"attempts,omitempty"`
	ResultMessage      string         `json:"result_message,omitempty"`
	CompensationStatus string         `json:"compensation_status,omitempty"`
	Steps              []Step         `json:"steps,omitempty"`
	ExpiresAt          time.Time      `json:"expires_at"`
	CreatedAt          time.Time      `json:"created_at"`
	UpdatedAt          time.Time      `json:"updated_at"`
}

// Store persists subagent-owned actions and serializes decisions per action id
// across replicas.
type Store interface {
	Get(ctx context.Context, actionID string) (Record, bool, error)
	Save(ctx context.Context, rec Record, ttl time.Duration) error
	Lock(ctx context.Context, actionID string) (func(), error)
}

// Event is one subagent-side action lifecycle audit record.
type Event struct {
	EventType      string
	ActionID       string
	TaskID         string
	SessionID      string
	Skill          string
	ActorSubjectID string
	WorkspaceID    uint64
	State          string
	Detail         map[string]any
	CreatedAt      time.Time
}

// Recorder persists subagent action lifecycle events.
type Recorder interface {
	RecordActionEvent(ctx context.Context, event Event) error
}

// MemoryStore is an in-process Store for tests and local defaults.
type MemoryStore struct {
	mu         sync.RWMutex
	decisionMu sync.Mutex
	records    map[string]Record
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{records: map[string]Record{}}
}

func (s *MemoryStore) Get(_ context.Context, actionID string) (Record, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.records[actionID]
	return rec, ok, nil
}

func (s *MemoryStore) Save(_ context.Context, rec Record, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[rec.ActionID] = rec
	return nil
}

func (s *MemoryStore) Lock(_ context.Context, _ string) (func(), error) {
	s.decisionMu.Lock()
	return s.decisionMu.Unlock, nil
}

// RedisStore shares action records and per-action decision locks across
// subagent replicas and restarts.
type RedisStore struct {
	rdb    *goredis.Client
	prefix string
}

func NewRedisStore(rdb *goredis.Client, namespace string) *RedisStore {
	namespace = strings.TrimSpace(namespace)
	if namespace == "" {
		namespace = "subagent"
	}
	return &RedisStore{rdb: rdb, prefix: "agent:" + namespace + ":action:"}
}

func (s *RedisStore) Get(ctx context.Context, actionID string) (Record, bool, error) {
	if s == nil || s.rdb == nil {
		return Record{}, false, errors.New("action store unavailable")
	}
	raw, err := s.rdb.Get(ctx, s.prefix+actionID).Result()
	if errors.Is(err, goredis.Nil) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, err
	}
	var rec Record
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return Record{}, false, fmt.Errorf("decode action: %w", err)
	}
	return rec, true, nil
}

func (s *RedisStore) Save(ctx context.Context, rec Record, ttl time.Duration) error {
	if s == nil || s.rdb == nil {
		return errors.New("action store unavailable")
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encode action: %w", err)
	}
	return s.rdb.Set(ctx, s.prefix+rec.ActionID, raw, ttl).Err()
}

func (s *RedisStore) Lock(ctx context.Context, actionID string) (func(), error) {
	if s == nil || s.rdb == nil {
		return nil, errors.New("action store unavailable")
	}
	key := s.prefix + "lock:" + actionID
	token := RandomHex(16)
	waitUntil := time.Now().Add(actionLockWait)
	for {
		ok, err := s.rdb.SetNX(ctx, key, token, actionLockTTL).Result()
		if err != nil {
			return nil, err
		}
		if ok {
			return func() {
				releaseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				_ = s.rdb.Eval(releaseCtx, releaseLockLua, []string{key}, token).Err()
			}, nil
		}
		if !time.Now().Before(waitUntil) {
			return nil, errors.New("action busy")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// NewActionID returns an opaque action identifier.
func NewActionID() (string, error) {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "act_" + hex.EncodeToString(buf), nil
}

func RandomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return strings.ReplaceAll(time.Now().Format("150405.000000000"), ".", "")
	}
	return hex.EncodeToString(buf)
}

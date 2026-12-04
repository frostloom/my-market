package store

import (
	"errors"
	"sync"
	"time"

	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/redis/go-redis/v9"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Store is the seckill MySQL persistence boundary.
type Store struct {
	db                    *gorm.DB
	timeoutScan, syncScan ticketScan
	// managedTimeoutScan and managedSyncScan are independent keysets so the managed
	// authority loops never share a cursor with the legacy 15-minute paths.
	managedTimeoutScan, managedSyncScan ticketScan
	// managedTasks is the explicit deployment switch. It defaults false and every
	// managed worker path fails closed while it is off.
	managedTasks bool
	// promotionRedis is the explicit managed promotion dependency. It is nil
	// until injected and every managed prepare/stop/census path fails closed.
	promotionRedis redis.Cmdable
	// cutoverRedisClient is the explicit legacy-cutover evidence dependency
	// (gate/pending reads). It is separate from the managed promotion Redis so the
	// operator tool must inject the exact private Redis it verified ownership for.
	cutoverRedisClient redis.Cmdable
	// cutoverKafkaTopic/cutoverKafkaGroup are the configured original legacy
	// consumer identity installed once at startup. Freeze persists this identity
	// instead of a hard-coded default, so a legitimately non-default
	// KAFKA_CONSUMER_GROUP cannot make freeze and confirm-drain disagree.
	cutoverKafkaTopic, cutoverKafkaGroup string
	// managedClock is the store-side business clock for managed leases/backoff.
	// nil means time.Now; it is sampled AFTER SQL lock waits so an expired lease
	// is judged against real elapsed time. Tests inject a deterministic fake clock.
	managedClock func() time.Time
	// deadlineScanMu/deadlineCursors are the process-local keyset state of the
	// natural promotion-deadline recovery sub-scans. They are never cross-process
	// authority; SQL status/lease guards remain the concurrency boundary.
	deadlineScanMu  sync.Mutex
	deadlineCursors map[string]uint64
	// cutoverMu guards the one-time information_schema capability read of the
	// legacy cutover table. A missing table is legacy compatibility ("no cutover"),
	// never an error that breaks an old physical schema.
	cutoverMu    sync.Mutex
	cutoverKnown bool
	cutoverTable bool
}

// SetManagedClock injects the store-side managed clock (nil restores time.Now).
// It is a test/startup-only seam and performs no I/O.
func (s *Store) SetManagedClock(clock func() time.Time) { s.managedClock = clock }

// managedNow returns the fresh store-side business instant.
func (s *Store) managedNow() time.Time {
	if s.managedClock != nil {
		return s.managedClock()
	}
	return time.Now()
}

// managedNowValid returns the fresh business instant after range validation. A
// zero/negative/epoch-overflow clock (or one whose +lease would overflow) is
// rejected so a bad clock can neither grant a forever lease nor write an invalid
// epoch. managedLease is 30s; MaxEpochMS is the shared upper bound.
func (s *Store) managedNowValid() (time.Time, error) {
	now := s.managedNow()
	ms := now.UnixMilli()
	if now.IsZero() || ms <= 0 || ms > mallsale.MaxEpochMS || ms+managedLease.Milliseconds() > mallsale.MaxEpochMS {
		return time.Time{}, errors.New("seckill managed outbox: business clock out of range")
	}
	return now, nil
}

// SetManagedTasksEnabled enables the managed create-lease worker path. Callers
// must run the deployment startup validator (transport, quote+lease layout,
// Redis injection) before passing true; this setter performs no I/O itself.
func (s *Store) SetManagedTasksEnabled(enabled bool) { s.managedTasks = enabled }

// ManagedTasksEnabled reports the explicit managed worker switch.
func (s *Store) ManagedTasksEnabled() bool { return s.managedTasks }

// SetPromotionRedis injects the managed promotion Redis dependency. It is an
// explicit setter (no global client); callers that never enable managed
// promotions leave it unset and managed operations refuse to run.
func (s *Store) SetPromotionRedis(rdb redis.Cmdable) {
	s.promotionRedis = rdb
}

// Separate cursors serialize each local scan, not the independent authority loops.
// SQL old-state guards remain the cross-process concurrency boundary.
type ticketScan struct {
	mu    sync.Mutex
	after uint64
}

// OpenStore connects without altering the authoritative schema.
func OpenStore(dsn string) (*Store, error) {
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	db, err := s.db.DB()
	if err != nil {
		return err
	}
	return db.Close()
}

// DB is test-access only: production consumers must use Store methods.
func (s *Store) DB() *gorm.DB { return s.db }

var (
	ErrNotFound              = errors.New("seckill store: row not found")
	ErrOutboxPayloadConflict = errors.New("seckill outbox: payload conflicts with committed intent")
	ErrOutboxState           = errors.New("seckill outbox: row is no longer pending or retry snapshot is stale")
)

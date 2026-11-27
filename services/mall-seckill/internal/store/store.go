package store

import (
	"errors"
	"sync"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Store is the seckill MySQL persistence boundary.
type Store struct {
	db                    *gorm.DB
	timeoutScan, syncScan ticketScan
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

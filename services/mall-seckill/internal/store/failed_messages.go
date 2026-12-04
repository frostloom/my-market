package store

import (
	"bytes"
	"context"
	"errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"strings"
	"time"
)

var ErrFailedMessageConflict = errors.New("seckill: failed broker identity raw body conflict")

type failedMessageRow struct {
	ID                uint64
	Source, MessageID string
	Body              []byte
	Status            int8
	Generation        uint64
	LastError         string
	CreatedAt         int64 `gorm:"autoCreateTime:false"`
	UpdatedAt         int64 `gorm:"autoUpdateTime:false"`
}

func (failedMessageRow) TableName() string { return "mall_failed_messages" }
func failedIdentity(s string, max int) bool {
	if len(s) == 0 || len(s) > max || strings.TrimSpace(s) != s {
		return false
	}
	for _, b := range []byte(s) {
		if b < 33 || b > 126 {
			return false
		}
	}
	return true
}

// IsolateFailedMessage is seckill-owned durable binary isolation on Task2's table.
// Unique broker coordinates must replay the exact original body, never overwrite.
// No retry/requeue API is added here; those transitions belong to Task4.
func (s *Store) IsolateFailedMessage(ctx context.Context, source, id string, raw []byte, cause error) error {
	if !failedIdentity(source, 127) || !failedIdentity(id, 128) || cause == nil {
		return errors.New("seckill: failed message requires broker identity/cause")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	message := []rune(cause.Error())
	if len(message) > 512 {
		message = message[:512]
	}
	now := time.Now().UTC().UnixMilli()
	body := append([]byte{}, raw...)
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`INSERT INTO mall_failed_messages(source,message_id,body,status,generation,last_error,created_at,updated_at) VALUES(?,?,?,3,0,?,?,?) ON DUPLICATE KEY UPDATE id=id`, source, id, body, string(message), now, now).Error; err != nil {
			return err
		}
		var row failedMessageRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("source=? AND message_id=?", source, id).First(&row).Error; err != nil {
			return err
		}
		if !bytes.Equal(row.Body, raw) {
			return ErrFailedMessageConflict
		}
		return nil
	})
}

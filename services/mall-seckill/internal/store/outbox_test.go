package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"gorm.io/gorm"
)

func enqueue(t *testing.T, s *store.Store, voucher string, kind store.OutboxKind, payload []byte, now time.Time) {
	t.Helper()
	if err := s.DB().Transaction(func(tx *gorm.DB) error {
		return s.EnqueueOutboxTx(context.Background(), tx, voucher, kind, payload, now)
	}); err != nil {
		t.Fatal(err)
	}
}
func outbox(t *testing.T, s *store.Store, id uint64) store.OutboxRow {
	t.Helper()
	var row store.OutboxRow
	if err := s.DB().First(&row, id).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func TestOutboxIdempotencyPayloadConflictAndRollback(t *testing.T) {
	t.Parallel()
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)
	payload := []byte(`{"voucher":"S20261127000000000001","activity_id":12}`)
	enqueue(t, s, "S20261127000000000001", store.OutboxCreateOrder, payload, now)
	// JSON object order/whitespace is not a changed intent.
	enqueue(t, s, "S20261127000000000001", store.OutboxCreateOrder, []byte(`{ "activity_id":12, "voucher":"S20261127000000000001" }`), now.Add(time.Hour))
	rows, err := s.PullOutbox(ctx, store.OutboxCreateOrder, now, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("idempotency: %+v %v", rows, err)
	}
	if !rows[0].NextRunAt.Equal(now) {
		t.Fatal("duplicate changed schedule")
	}
	err = s.DB().Transaction(func(tx *gorm.DB) error {
		return s.EnqueueOutboxTx(ctx, tx, "S20261127000000000001", store.OutboxCreateOrder, []byte(`{"activity_id":13}`), now)
	})
	if err == nil {
		t.Fatal("conflicting committed intent masquerades as success")
	}
	var got map[string]any
	if err := json.Unmarshal(outbox(t, s, rows[0].ID).Payload, &got); err != nil {
		t.Fatal(err)
	}
	if got["activity_id"] != float64(12) {
		t.Fatalf("payload overwritten: %v", got)
	}
	enqueue(t, s, "S20261127000000000001", store.OutboxRestock, payload, now)
	sentinel := errors.New("rollback")
	err = s.DB().Transaction(func(tx *gorm.DB) error {
		if err := s.EnqueueOutboxTx(ctx, tx, "S20261127000000000002", store.OutboxCreateOrder, payload, now); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	rows, err = s.PullOutbox(ctx, store.OutboxCreateOrder, now, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rollback: %+v %v", rows, err)
	}
	if err := s.EnqueueOutboxTx(ctx, nil, "x", store.OutboxCreateOrder, payload, now); err == nil {
		t.Fatal("nil transaction accepted")
	}
	err = s.DB().Transaction(func(tx *gorm.DB) error {
		return s.EnqueueOutboxTx(ctx, tx, "bad", store.OutboxCreateOrder, []byte(`{`), now)
	})
	if err == nil {
		t.Fatal("invalid JSON accepted")
	}
}

func TestPullOutboxFiltersOrdersAndLimit(t *testing.T) {
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	now := time.Now().Truncate(time.Millisecond)
	for i := 1; i <= 4; i++ {
		enqueue(t, s, fmt.Sprintf("S20261127000000%06d", i), store.OutboxCreateOrder, []byte(`{}`), now)
	}
	enqueue(t, s, "S20261127000000000005", store.OutboxCreateOrder, []byte(`{}`), now.Add(time.Hour))
	enqueue(t, s, "S20261127000000000006", store.OutboxRestock, []byte(`{}`), now)
	rows, err := s.PullOutbox(context.Background(), store.OutboxCreateOrder, now, 2)
	if err != nil || len(rows) != 2 || rows[0].ID >= rows[1].ID {
		t.Fatalf("pull: %+v %v", rows, err)
	}
	if err := s.MarkOutboxDone(context.Background(), rows[0].ID); err != nil {
		t.Fatal(err)
	}
	rows, err = s.PullOutbox(context.Background(), store.OutboxCreateOrder, now, 10)
	if err != nil || len(rows) != 3 {
		t.Fatalf("pending filter: %+v %v", rows, err)
	}
	if _, err := s.PullOutbox(context.Background(), store.OutboxCreateOrder, now, 0); err == nil {
		t.Fatal("zero limit accepted")
	}
	if _, err := s.PullOutbox(context.Background(), store.OutboxCreateOrder, now, -1); err == nil {
		t.Fatal("negative limit accepted")
	}
}

func TestBackoffOutboxAndPendingStateGuard(t *testing.T) {
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)
	enqueue(t, s, "S20261127000000000001", store.OutboxCreateOrder, []byte(`{}`), now)
	rows, err := s.PullOutbox(ctx, store.OutboxCreateOrder, now, 1)
	if err != nil {
		t.Fatal(err)
	}
	row := rows[0]
	for retry := 1; retry <= 5; retry++ {
		before := time.Now()
		if err := s.BackoffOutbox(ctx, row, errors.New(strings.Repeat("错", 600))); err != nil {
			t.Fatal(err)
		}
		after := time.Now()
		updated := outbox(t, s, row.ID)
		if updated.RetryCount != retry {
			t.Fatalf("retry=%d want=%d", updated.RetryCount, retry)
		}
		delay := time.Duration(1<<retry) * time.Second
		if updated.NextRunAt.Before(before.Add(delay-time.Millisecond)) || updated.NextRunAt.After(after.Add(delay)) {
			t.Fatalf("backoff deadline=%v outside %v..%v", updated.NextRunAt, before.Add(delay), after.Add(delay))
		}
		wantStatus := int8(1)
		if retry == 5 {
			wantStatus = 3
		}
		if updated.Status != wantStatus {
			t.Fatalf("status=%d want=%d", updated.Status, wantStatus)
		}
		var last string
		if err := s.DB().Raw("SELECT last_error FROM seckill_outbox WHERE id=?", row.ID).Scan(&last).Error; err != nil {
			t.Fatal(err)
		}
		if len([]rune(last)) != 512 {
			t.Fatalf("last_error length=%d", len([]rune(last)))
		}
		if err := s.BackoffOutbox(ctx, row, errors.New("stale")); err == nil {
			t.Fatal("stale backoff succeeded")
		}
		row = updated
	}
	if err := s.MarkOutboxDone(ctx, row.ID); err == nil {
		t.Fatal("failed intent marked done")
	}
	enqueue(t, s, "S20261127000000000002", store.OutboxCreateOrder, []byte(`{}`), now)
	rows, err = s.PullOutbox(ctx, store.OutboxCreateOrder, now, 1)
	if err != nil {
		t.Fatal(err)
	}
	row = rows[0]
	if err := s.MarkOutboxDone(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkOutboxDone(ctx, row.ID); err != nil {
		t.Fatalf("done not idempotent: %v", err)
	}
	if err := s.BackoffOutbox(ctx, row, errors.New("stale failure")); err == nil {
		t.Fatal("done row reopened")
	}
	if updated := outbox(t, s, row.ID); updated.Status != 2 || updated.RetryCount != 0 {
		t.Fatalf("stale failure changed done: %+v", updated)
	}
	if err := s.MarkOutboxDone(ctx, 999999); err == nil {
		t.Fatal("missing row marked done")
	}
	if err := s.BackoffOutbox(ctx, row, nil); err == nil {
		t.Fatal("nil cause accepted")
	}
}

func TestOutboxSQLErrorsReturned(t *testing.T) {
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	if err := s.DB().Exec("DROP TABLE seckill_outbox").Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := s.PullOutbox(ctx, store.OutboxCreateOrder, time.Now(), 10); err == nil {
		t.Fatal("pull hid SQL error")
	}
	if err := s.MarkOutboxDone(ctx, 1); err == nil {
		t.Fatal("done hid SQL error")
	}
	if err := s.BackoffOutbox(ctx, store.OutboxRow{ID: 1}, errors.New("cause")); err == nil {
		t.Fatal("backoff hid SQL error")
	}
	err := s.DB().Transaction(func(tx *gorm.DB) error {
		return s.EnqueueOutboxTx(ctx, tx, "x", store.OutboxCreateOrder, []byte(`{}`), time.Now())
	})
	if err == nil {
		t.Fatal("enqueue hid SQL error")
	}
}

func TestOrderEventJSONRoundTrip(t *testing.T) {
	want := seckill.OrderEvent{Voucher: "S20261127000000000001", ActivityID: 12, TenantID: 920001, GoodsID: 9113, PriceCent: 123, FaceCent: 456, BonusCent: 78, ItemType: 2, CreatedAtMs: 1795747200123}
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got seckill.OrderEvent
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("event round trip: %+v want %+v", got, want)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"voucher", "activity_id", "tenant_id", "goods_id", "price_cent", "face_cent", "bonus_cent", "item_type", "created_ms"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("missing JSON field %s", key)
		}
	}
	if len(fields) != 9 {
		t.Fatalf("event fields=%d", len(fields))
	}
}

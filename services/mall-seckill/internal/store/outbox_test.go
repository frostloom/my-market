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
	gormmysql "gorm.io/driver/mysql"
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

func TestTask3Fix1DeferGuardBoundedPendingState(t *testing.T) {
	s, _, _ := storetest.New(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)
	enqueue(t, s, "M20261127000000000001", store.OutboxCreateOrder, []byte(`{}`), now)
	rows, err := s.PullOutbox(ctx, store.OutboxCreateOrder, now, 1)
	if err != nil || len(rows) != 1 {
		t.Fatal(err)
	}
	before := rows[0]
	deferRow := func(st *store.Store, row store.OutboxRow, at time.Time, cause error) error {
		deferrer, ok := any(st).(interface {
			DeferCreateIntentNotReady(context.Context, store.OutboxRow, time.Time, error) error
		})
		if !ok {
			t.Fatal("missing bounded state-guarded create deferral")
		}
		return deferrer.DeferCreateIntentNotReady(ctx, row, at, cause)
	}
	if err := s.WithPendingOutbox(ctx, before, now, func(_ context.Context, tx *store.Store, fresh store.OutboxRow) error {
		return deferRow(tx, fresh, now, seckill.ErrPolicyNotReady)
	}); err != nil {
		t.Fatal(err)
	}
	row := outbox(t, s, before.ID)
	if row.Status != 1 || row.RetryCount != 0 || string(row.Payload) != string(before.Payload) || !row.NextRunAt.Equal(now.Add(30*time.Second)) {
		t.Fatal(row)
	}
	// Same retry count is insufficient to prove ownership after a reschedule.
	if err := deferRow(s, before, now.Add(time.Minute), seckill.ErrPolicyNotReady); !errors.Is(err, store.ErrOutboxState) {
		t.Fatal("stale schedule overwrite", err)
	}
	for _, bad := range []store.OutboxRow{{ID: row.ID, Kind: store.OutboxRestock, Status: 1, NextRunAt: row.NextRunAt}, {ID: row.ID, VoucherNo: "wrong", Kind: store.OutboxCreateOrder, Status: 1, NextRunAt: row.NextRunAt}} {
		if err := deferRow(s, bad, now.Add(time.Minute), seckill.ErrPolicyNotReady); err == nil {
			t.Fatal("foreign identity deferral allowed")
		}
	}
	if err := deferRow(s, row, now, seckill.ErrPolicyNotReady); err == nil {
		t.Fatal("not due executed")
	}
	if err := deferRow(s, row, now.Add(time.Minute), nil); err == nil {
		t.Fatal("nil cause accepted")
	}
	// No five-attempt limit is spent, even when the old error budget is high.
	s.DB().Exec("UPDATE seckill_outbox SET retry_count=9 WHERE id=?", row.ID)
	row = outbox(t, s, row.ID)
	if err := s.WithPendingOutbox(ctx, row, now.Add(time.Minute), func(_ context.Context, tx *store.Store, fresh store.OutboxRow) error {
		return deferRow(tx, fresh, now.Add(time.Minute), seckill.ErrPolicyNotReady)
	}); err != nil {
		t.Fatal(err)
	}
	if outbox(t, s, row.ID).RetryCount != 9 {
		t.Fatal("deferral consumed retry budget")
	}
	s.DB().Exec("UPDATE seckill_outbox SET status=2 WHERE id=?", row.ID)
	if err := deferRow(s, outbox(t, s, row.ID), now.Add(2*time.Minute), seckill.ErrPolicyNotReady); err == nil {
		t.Fatal("done revived")
	}
}

func TestTask3Fix1CreatePullOldestDueBeforeLowerID(t *testing.T) {
	s, _, _ := storetest.New(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)
	enqueue(t, s, "M20261127000000000001", store.OutboxCreateOrder, []byte(`{}`), now)
	enqueue(t, s, "M20261127000000000002", store.OutboxCreateOrder, []byte(`{}`), now.Add(-time.Second))
	enqueue(t, s, "M20261127000000000003", store.OutboxCreateOrder, []byte(`{}`), now.Add(-time.Second))
	rows, err := s.PullOutbox(ctx, store.OutboxCreateOrder, now, 2)
	if err != nil || len(rows) != 2 || rows[0].VoucherNo != "M20261127000000000002" || rows[1].VoucherNo != "M20261127000000000003" {
		t.Fatal("create page ordered ID before oldest due", rows, err)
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

func TestPendingOutboxOwnershipUsesFreshRowAndCommitsBackoff(t *testing.T) {
	s, _, _ := storetest.New(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)
	enqueue(t, s, "M20261127000000000001", store.OutboxCreateOrder, []byte(`{"activity_id":1}`), now)
	rows, err := s.PullOutbox(ctx, store.OutboxCreateOrder, now, 1)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	candidate := rows[0]
	if err := s.DB().Exec("UPDATE seckill_outbox SET retry_count=3,payload=? WHERE id=?", `{"activity_id":2}`, candidate.ID).Error; err != nil {
		t.Fatal(err)
	}
	called := 0
	err = s.WithPendingOutbox(ctx, candidate, now, func(callCtx context.Context, tx *store.Store, fresh store.OutboxRow) error {
		called++
		if fresh.RetryCount != 3 || string(fresh.Payload) == string(candidate.Payload) {
			t.Error("stale pull snapshot used")
		}
		if d, ok := callCtx.Deadline(); !ok || time.Until(d) > 6*time.Second {
			t.Error("ownership lacks bound")
		}
		return tx.BackoffOutbox(callCtx, fresh, errors.New("retryable action failure"))
	})
	if err != nil || called != 1 {
		t.Fatal(err, called)
	}
	fresh := outbox(t, s, candidate.ID)
	if fresh.RetryCount != 4 || fresh.Status != 1 {
		t.Fatal("backoff rolled back", fresh)
	}
	if err := s.WithPendingOutbox(ctx, candidate, now, func(context.Context, *store.Store, store.OutboxRow) error {
		t.Error("rescheduled row executed")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A callback's local SQL error must roll back all updates, not partially
	// commit a backoff or done marker after a successful external operation.
	sentinel := errors.New("rollback callback")
	err = s.WithPendingOutbox(ctx, candidate, now.Add(time.Hour), func(callCtx context.Context, tx *store.Store, row store.OutboxRow) error {
		if err := tx.MarkOutboxDone(callCtx, row.ID); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) || outbox(t, s, candidate.ID).Status != 1 {
		t.Fatal("callback failure committed", err)
	}
	if err := s.WithPendingOutbox(ctx, candidate, now.Add(time.Hour), func(callCtx context.Context, tx *store.Store, row store.OutboxRow) error {
		return tx.MarkOutboxDone(callCtx, row.ID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WithPendingOutbox(ctx, candidate, now.Add(time.Hour), func(context.Context, *store.Store, store.OutboxRow) error {
		t.Error("terminal row executed")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPendingOutboxCancellationReleasesOwnership(t *testing.T) {
	s, _, _ := storetest.New(t)
	d := s.DB().Dialector.(*gormmysql.Dialector)
	other, err := store.OpenStore(d.Config.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := other.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)
	enqueue(t, s, "M20261127000000000001", store.OutboxCreateOrder, []byte(`{}`), now)
	rows, err := s.PullOutbox(ctx, store.OutboxCreateOrder, now, 1)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	candidate := rows[0]
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	entered, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- s.WithPendingOutbox(cancelCtx, candidate, now, func(callCtx context.Context, _ *store.Store, _ store.OutboxRow) error {
			close(entered)
			<-callCtx.Done()
			return callCtx.Err()
		})
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("owner not acquired")
	}
	short, stop := context.WithTimeout(ctx, 30*time.Millisecond)
	err = other.WithPendingOutbox(short, candidate, now, func(context.Context, *store.Store, store.OutboxRow) error {
		t.Error("second owner entered held row")
		return nil
	})
	stop()
	if err == nil {
		t.Fatal("row lock did not serialize")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("owner ignored cancellation")
	}
	retry, stopRetry := context.WithTimeout(ctx, 2*time.Second)
	defer stopRetry()
	if err := other.WithPendingOutbox(retry, candidate, now, func(callCtx context.Context, tx *store.Store, row store.OutboxRow) error {
		return tx.MarkOutboxDone(callCtx, row.ID)
	}); err != nil {
		t.Fatal("cancelled ownership not released", err)
	}
	if outbox(t, s, candidate.ID).Status != 2 {
		t.Fatal("recovered owner not done")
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

// TestPullOutboxReturnsManagedIntentForTypedDeferral proves the legacy pass sees
// a policy2 create intent so it can explicitly defer it and surface not-ready.
// Filtering it out would hide the block and let its due row starve later work.
func TestPullOutboxReturnsManagedIntentForTypedDeferral(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)
	f := storetest.SeedManagedIntent(t, s, rdb, 9421, 1, 1, 10, 5, 931001, "S20261204120000000001", now)
	legacy := fmt.Sprintf(`{"voucher":"M20261204120000000001","activity_id":9421,"tenant_id":931002,"goods_id":9421,"price_cent":90,"face_cent":0,"bonus_cent":0,"item_type":1,"created_ms":%d}`, now.UnixMilli())
	enqueue(t, s, "M20261204120000000001", store.OutboxCreateOrder, []byte(legacy), now)

	rows, err := s.PullOutbox(ctx, store.OutboxCreateOrder, now.Add(time.Second), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("legacy pull rows=%+v, want managed and legacy", rows)
	}
	seen := map[string]bool{}
	for _, row := range rows {
		seen[row.VoucherNo] = true
	}
	if !seen["S20261204120000000001"] || !seen["M20261204120000000001"] {
		t.Fatalf("legacy pull omitted a due intent: %+v", rows)
	}
	// Pulling is read-only: the policy2 row remains for ProcessOutbox's guarded
	// transaction to defer.
	before := outbox(t, s, f.OutboxID)
	if before.Status != 1 || before.RetryCount != 0 || !before.NextRunAt.Equal(now) {
		t.Fatalf("managed row mutated by legacy pull: %+v", before)
	}
	// The managed loop still sees the policy2 row.
	managed, err := s.PullManagedCreate(ctx, now, 10)
	if err != nil || len(managed) != 1 || managed[0].VoucherNo != "S20261204120000000001" {
		t.Fatalf("managed pull rows=%+v err=%v", managed, err)
	}
}

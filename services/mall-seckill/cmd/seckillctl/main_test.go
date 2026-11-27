package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

type fakeOps struct {
	err         error
	differences []store.Discrepancy
	called      string
	stale       time.Duration
	status      *store.ActivityStatus
}

func (f *fakeOps) Warmup(ctx context.Context, r redis.Cmdable, id uint64, now time.Time) (bool, error) {
	f.called = "warmup"
	return true, f.err
}
func (f *fakeOps) End(ctx context.Context, r redis.Cmdable, id uint64, now time.Time) error {
	f.called = "end"
	return f.err
}
func (f *fakeOps) Reconcile(ctx context.Context, r redis.Cmdable, now time.Time, stale time.Duration) ([]store.Discrepancy, error) {
	f.called = "reconcile"
	f.stale = stale
	return f.differences, f.err
}
func (f *fakeOps) Status(ctx context.Context, r redis.Cmdable, id uint64) (*store.ActivityStatus, error) {
	f.called = "status"
	return f.status, f.err
}
func testOpen(f *fakeOps, closed *bool) opener {
	return func(context.Context) (operations, redis.Cmdable, func() error, error) {
		return f, nil, func() error { *closed = true; return nil }, nil
	}
}
func TestCLIParsingBeforeResources(t *testing.T) {
	for _, args := range [][]string{nil, {"bogus"}, {"warmup"}, {"end", "-activity=0"}, {"status", "-activity=-1"}, {"end", "-activity=9007199254740992"}, {"status", "-activity=1", "extra"}, {"reconcile", "-activity=1"}} {
		opened := false
		open := func(context.Context) (operations, redis.Cmdable, func() error, error) {
			opened = true
			return nil, nil, nil, errors.New("must not open")
		}
		var out, errOut bytes.Buffer
		if code := runCLI(context.Background(), args, func(string) string { return "" }, open, &out, &errOut); code != 2 || opened {
			t.Fatalf("args=%v code=%d opened=%t", args, code, opened)
		}
	}
	for _, stale := range []string{"bad", "0s", "-1m"} {
		opened := false
		open := func(context.Context) (operations, redis.Cmdable, func() error, error) {
			opened = true
			return nil, nil, nil, nil
		}
		var out, errOut bytes.Buffer
		if code := runCLI(context.Background(), []string{"reconcile"}, func(string) string { return stale }, open, &out, &errOut); code != 2 || opened {
			t.Fatal(code, opened)
		}
	}
}
func TestCLIInjectedOperationsAndExitCodes(t *testing.T) {
	for _, command := range []string{"warmup", "end", "status", "reconcile"} {
		t.Run(command, func(t *testing.T) {
			closed := false
			f := &fakeOps{status: &store.ActivityStatus{ActivityID: 1}}
			args := []string{command}
			if command != "reconcile" {
				args = append(args, "-activity=1")
			}
			var out, errOut bytes.Buffer
			code := runCLI(context.Background(), args, func(string) string { return "" }, testOpen(f, &closed), &out, &errOut)
			if code != 0 || !closed || f.called != command || errOut.Len() != 0 {
				t.Fatal(code, closed, f.called, errOut.String())
			}
			if command == "reconcile" && f.stale != 5*time.Minute {
				t.Fatal(f.stale)
			}
		})
	}
	for _, jsonFlag := range []bool{false, true} {
		closed := false
		f := &fakeOps{differences: []store.Discrepancy{{ActivityID: 1, Kind: "stock_mismatch", Detail: "redis=8"}}}
		var out, errOut bytes.Buffer
		args := []string{"reconcile"}
		if jsonFlag {
			args = append(args, "-json")
		}
		code := runCLI(context.Background(), args, func(string) string { return "2m" }, testOpen(f, &closed), &out, &errOut)
		var d []store.Discrepancy
		if err := json.Unmarshal(out.Bytes(), &d); err != nil {
			t.Fatal(err)
		}
		if code != 1 || len(d) != 1 || f.stale != 2*time.Minute || !closed {
			t.Fatal(code, d, f.stale)
		}
	}
}
func TestCLIErrorsNeverPrintCredentialsOrSuccess(t *testing.T) {
	for _, command := range []string{"warmup", "end", "status", "reconcile"} {
		closed := false
		f := &fakeOps{err: errors.New("secret-password-DSN")}
		var out, errOut bytes.Buffer
		args := []string{command}
		if command != "reconcile" {
			args = append(args, "-activity=1")
		}
		code := runCLI(context.Background(), args, func(string) string { return "" }, testOpen(f, &closed), &out, &errOut)
		if code != 2 || out.Len() != 0 || !closed || strings.Contains(errOut.String(), "secret") {
			t.Fatal(code, out.String(), errOut.String())
		}
	}
	closed := false
	f := &fakeOps{err: store.ErrWarmupState}
	var out, errOut bytes.Buffer
	runCLI(context.Background(), []string{"warmup", "-activity=1"}, func(string) string { return "" }, testOpen(f, &closed), &out, &errOut)
	if !strings.Contains(errOut.String(), "not warmable") {
		t.Fatal(errOut.String())
	}
	open := func(context.Context) (operations, redis.Cmdable, func() error, error) {
		return nil, nil, nil, errors.New("secret-dsn")
	}
	out.Reset()
	errOut.Reset()
	if code := runCLI(context.Background(), []string{"reconcile"}, func(string) string { return "" }, open, &out, &errOut); code != 2 || out.Len() != 0 || strings.Contains(errOut.String(), "secret") {
		t.Fatal(code, out.String(), errOut.String())
	}
}
func TestCLICloseAndOutputFailures(t *testing.T) {
	f := &fakeOps{}
	open := func(context.Context) (operations, redis.Cmdable, func() error, error) {
		return f, nil, func() error { return errors.New("secret close") }, nil
	}
	var out, errOut bytes.Buffer
	if code := runCLI(context.Background(), []string{"reconcile"}, func(string) string { return "" }, open, &out, &errOut); code != 2 || out.Len() != 0 || strings.Contains(errOut.String(), "secret") {
		t.Fatal(code, out.String(), errOut.String())
	}
	closed := false
	if code := runCLI(context.Background(), []string{"reconcile"}, func(string) string { return "" }, testOpen(f, &closed), failWriter{}, &errOut); code != 2 || !closed {
		t.Fatal(code, closed)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("injected output failure") }

func TestCLIReconcileReviewedCorruptionExitsOneWithoutMutation(t *testing.T) {
	for _, tc := range []struct{ name, kind string }{{"empty_closed_marker", "closed_online"}, {"type2_combined_credit", "malformed_meta"}} {
		t.Run(tc.name, func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			ctx := context.Background()
			id := storetest.SeedWarmActivity(t, s, rdb, 10)
			stockKey := "seckill:stock:" + jsonNumber(id)
			metaKey := "seckill:meta:" + jsonNumber(id)
			closedKey := "seckill:closed:" + jsonNumber(id)
			if tc.name == "empty_closed_marker" {
				if err := rdb.Set(ctx, closedKey, "", 0).Err(); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := rdb.HSet(ctx, metaKey, "item_type", 2, "face_cent", int64(99999999999999), "bonus_cent", 1).Err(); err != nil {
					t.Fatal(err)
				}
			}
			snapshot := func() map[string]any {
				t.Helper()
				result := map[string]any{}
				meta, err := rdb.HGetAll(ctx, metaKey).Result()
				if err != nil {
					t.Fatal(err)
				}
				result["meta"] = meta
				stock, err := rdb.Get(ctx, stockKey).Result()
				if err != nil {
					t.Fatal(err)
				}
				result["stock"] = stock
				marker, err := rdb.Get(ctx, closedKey).Result()
				if err != nil && !errors.Is(err, redis.Nil) {
					t.Fatal(err)
				}
				result["marker"] = []any{marker, errors.Is(err, redis.Nil)}
				for _, table := range []string{"seckill_activities", "seckill_orders", "seckill_outbox"} {
					var rows []map[string]any
					if err := s.DB().Table(table).Order("id").Find(&rows).Error; err != nil {
						t.Fatal(err)
					}
					result[table] = rows
				}
				return result
			}
			before := snapshot()
			var out, errOut bytes.Buffer
			open := func(context.Context) (operations, redis.Cmdable, func() error, error) {
				return s, rdb, func() error { return nil }, nil
			}
			code := runCLI(ctx, []string{"reconcile", "-json"}, func(string) string { return "" }, open, &out, &errOut)
			if !reflect.DeepEqual(before, snapshot()) {
				t.Fatal("CLI reconcile mutated quiescent state")
			}
			var differences []store.Discrepancy
			if err := json.Unmarshal(out.Bytes(), &differences); err != nil {
				t.Fatal(err)
			}
			if code != 1 || errOut.Len() != 0 || len(differences) != 1 || differences[0].Kind != tc.kind || differences[0].ActivityID != id {
				t.Fatalf("code=%d output=%s stderr=%s", code, out.String(), errOut.String())
			}
		})
	}
}

func TestCLIStatusPrivateResourcesExactJSON(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	id := storetest.SeedActivity(t, s, 10, 0)
	open := func(context.Context) (operations, redis.Cmdable, func() error, error) {
		return s, rdb, func() error { return nil }, nil
	}
	var out, errOut bytes.Buffer
	args := []string{"status", "-activity=" + jsonNumber(id)}
	if code := runCLI(context.Background(), args, func(string) string { return "" }, open, &out, &errOut); code != 0 {
		t.Fatal(code, errOut.String())
	}
	var result map[string]any
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	fields := map[string]bool{"activity_id": true, "total_stock": true, "sold_stock": true, "remain": true, "pending": true, "ticket_counts": true, "outbox_counts": true}
	got := map[string]bool{}
	for k := range result {
		got[k] = true
	}
	if !reflect.DeepEqual(got, fields) || result["remain"] != nil || result["pending"] != nil {
		t.Fatal(result)
	}
	if _, err := s.Warmup(context.Background(), rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(context.Background(), "seckill:pending:"+jsonNumber(id), "voucher", "{}").Err(); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := runCLI(context.Background(), args, func(string) string { return "" }, open, &out, &errOut); code != 0 {
		t.Fatal(code, errOut.String())
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["remain"] != float64(10) || result["pending"] != float64(1) {
		t.Fatal(result)
	}
	// Inject a query error after the activity read; no partial JSON/counts permitted.
	if err := s.DB().Callback().Query().Before("gorm:query").Register("task8-status-read", func(tx *gorm.DB) {
		if tx.Statement.Table == "seckill_outbox" {
			tx.AddError(errors.New("injected SQL read"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.DB().Callback().Query().Remove("task8-status-read"); err != nil {
			t.Error(err)
		}
	})
	out.Reset()
	if code := runCLI(context.Background(), args, func(string) string { return "" }, open, &out, &errOut); code != 2 || out.Len() != 0 {
		t.Fatal(code, out.String())
	}
}
func jsonNumber(id uint64) string { b, _ := json.Marshal(id); return string(b) }

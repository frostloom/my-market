package consumer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/consumer"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/segmentio/kafka-go"
	"google.golang.org/grpc"
	"gorm.io/gorm"
)

func event(activity uint64, seq byte) seckill.OrderEvent {
	return seckill.OrderEvent{Voucher: "M2026112712000000000" + string(seq), ActivityID: activity, TenantID: 920600 + uint64(seq), GoodsID: 9113, PriceCent: 123, FaceCent: 456, BonusCent: 78, ItemType: 2, CreatedAtMs: 1795771200123}
}
func message(e seckill.OrderEvent, offset int64) kafka.Message {
	b, _ := json.Marshal(e)
	return kafka.Message{Topic: "seckill.orders", Partition: 0, Offset: offset, Value: b}
}
func logger(b io.Writer) *slog.Logger { return slog.New(slog.NewJSONHandler(b, nil)) }

type fix1AuditFetcher struct {
	scriptedFetcher
	log     *bytes.Buffer
	st      *store.Store
	foreign kafka.Message
}

func (f *fix1AuditFetcher) CommitMessages(ctx context.Context, msgs ...kafka.Message) error {
	if len(msgs) == 1 && msgs[0].Offset == f.foreign.Offset {
		var audit map[string]any
		if err := json.NewDecoder(strings.NewReader(f.log.String())).Decode(&audit); err != nil {
			f.t.Fatal("commit before quarantine audit", err)
		}
		if audit["category"] != "transport_mismatch" || audit["topic"] != f.foreign.Topic || audit["partition"] != float64(f.foreign.Partition) || audit["offset"] != float64(f.foreign.Offset) || audit["payload"] != string(f.foreign.Value) {
			f.t.Fatal("incomplete foreign transport audit", audit)
		}
		ev, err := store.DecodeOrderEvent(f.foreign.Value)
		if err != nil {
			f.t.Fatal(err)
		}
		ticket, err := f.st.GetTicket(ctx, ev.Voucher)
		if err != nil || ticket != nil {
			f.t.Fatal("foreign record persisted before commit", err)
		}
	}
	return f.scriptedFetcher.CommitMessages(ctx, msgs...)
}
func TestTask3Fix1KafkaForeignTransportAuditsCommitsAndProgresses(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	id := storetest.SeedActivity(t, s, 3, 0)
	foreign := event(id, '1')
	foreign.EventID = "seckill.reservation:" + foreign.Voucher
	foreign.TransportVersion = 2
	foreign.PolicyVersion = 1
	msg := message(foreign, 2)
	msg.Partition = 7
	rdb.HSet(ctx, seckill.PendingKey(id), foreign.Voucher, msg.Value)
	rdb.Set(ctx, seckill.StockKey(id), 2, 0)
	var logs bytes.Buffer
	h := consumer.NewHandler(s, rdb, logger(&logs))
	legacy := event(id, '2')
	attempts := 0
	if err := s.DB().Callback().Create().Before("gorm:create").Register("fix1:dependency", func(tx *gorm.DB) {
		if tx.Statement.Table == "seckill_orders" {
			attempts++
			if attempts == 1 {
				tx.AddError(errors.New("temporary SQL dependency"))
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer s.DB().Callback().Create().Remove("fix1:dependency")
	f := &fix1AuditFetcher{scriptedFetcher: scriptedFetcher{t: t, failCommit: true, cancel: cancel, msgs: []kafka.Message{msg, message(legacy, 3)}}, log: &logs, st: s, foreign: msg}
	if err := h.Run(ctx, f); !errors.Is(err, context.Canceled) {
		t.Fatalf("run=%v fetches=%d commits=%v", err, f.fetches, f.commits)
	}
	if !reflect.DeepEqual(f.commits, []int64{2, 3}) || !reflect.DeepEqual(f.commitAttempts, []int64{2, 2, 3}) || attempts != 2 {
		t.Fatalf("foreign pinned/commit skipped/dependency not retried: commits=%v attempts=%v SQL=%d", f.commits, f.commitAttempts, attempts)
	}
	if ticket, err := s.GetTicket(context.Background(), legacy.Voucher); err != nil || ticket == nil {
		t.Fatal("following legacy not persisted", err)
	}
	if rdb.HGet(context.Background(), seckill.PendingKey(id), foreign.Voucher).Val() != string(msg.Value) || rdb.Get(context.Background(), seckill.StockKey(id)).Val() != "2" {
		t.Fatal("foreign audit touched pending/stock")
	}
	if h.Stats().Quarantined != 1 || h.Stats().Persisted != 1 {
		t.Fatal(h.Stats())
	}
}

func TestHandleClearsPendingOnlyAfterCommit(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ev := event(storetest.SeedActivity(t, s, 3, 0), '1')
	msg := message(ev, 1)
	ctx := context.Background()
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	if err := rdb.HSet(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher, msg.Value).Err(); err != nil {
		t.Fatal(err)
	}
	if err := h.Handle(ctx, msg); err != nil {
		t.Fatal(err)
	}
	if rdb.HExists(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher).Val() {
		t.Fatal("pending not deleted")
	}
	if err := rdb.HSet(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher, msg.Value).Err(); err != nil {
		t.Fatal(err)
	}
	if err := h.Handle(ctx, msg); err != nil {
		t.Fatal(err)
	}
	if rdb.HExists(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher).Val() {
		t.Fatal("replay pending not deleted")
	}
	if h.Stats().Persisted != 1 || h.Stats().AlreadyPersisted != 1 {
		t.Fatalf("stats=%+v", h.Stats())
	}
}
func TestHandlePendingFailureObservableButCommittable(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ev := event(storetest.SeedActivity(t, s, 1, 0), '1')
	var log bytes.Buffer
	h := consumer.NewHandler(s, rdb, logger(&log))
	ctx := context.Background()
	if err := rdb.Set(ctx, seckill.PendingKey(ev.ActivityID), "wrong type", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := h.Handle(ctx, message(ev, 1)); err != nil {
		t.Fatal(err)
	}
	if h.Stats().PendingCleanupErrors != 1 || !strings.Contains(log.String(), "pending_cleanup") {
		t.Fatalf("stats=%+v log=%s", h.Stats(), log.String())
	}
	if ticket, err := s.GetTicket(ctx, ev.Voucher); err != nil || ticket == nil {
		t.Fatalf("commit lost: %+v %v", ticket, err)
	}
}
func TestHandleConflictsAndStockAnomaliesKeepPending(t *testing.T) {
	for _, kind := range []string{"buyer_conflict", "stock_ceiling", "voucher_conflict"} {
		t.Run(kind, func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			ctx := context.Background()
			ev := event(storetest.SeedActivity(t, s, 2, 0), '1')
			msg := message(ev, 1)
			var log bytes.Buffer
			h := consumer.NewHandler(s, rdb, logger(&log))
			switch kind {
			case "buyer_conflict":
				row := store.SeckillOrderRow{VoucherNo: event(ev.ActivityID, '2').Voucher, ActivityID: ev.ActivityID, TenantID: ev.TenantID, Status: store.SeckillTimeout}
				if err := s.DB().Create(&row).Error; err != nil {
					t.Fatal(err)
				}
			case "stock_ceiling":
				if err := s.DB().Exec("UPDATE seckill_activities SET sold_stock=total_stock WHERE id=?", ev.ActivityID).Error; err != nil {
					t.Fatal(err)
				}
			case "voucher_conflict":
				if _, err := s.PersistOrder(ctx, ev); err != nil {
					t.Fatal(err)
				}
				ev.BonusCent++
				msg = message(ev, 1)
			}
			if err := rdb.HSet(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher, msg.Value).Err(); err != nil {
				t.Fatal(err)
			}
			if err := h.Handle(ctx, msg); err != nil {
				t.Fatal(err)
			}
			if !rdb.HExists(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher).Val() {
				t.Fatal("uncertain pending deleted")
			}
			if !strings.Contains(log.String(), kind) || !strings.Contains(log.String(), "payload") || h.Stats().Quarantined != 1 {
				t.Fatalf("log=%s stats=%+v", log.String(), h.Stats())
			}
			var intents int64
			if err := s.DB().Table("seckill_outbox").Where("kind=2").Count(&intents).Error; err != nil {
				t.Fatal(err)
			}
			if intents != 0 {
				t.Fatal("unsafe restock enqueued")
			}
		})
	}
}

type scriptedFetcher struct {
	t              *testing.T
	msgs           []kafka.Message
	fetches        int
	commits        []int64
	commitAttempts []int64
	failCommit     bool
	cancel         context.CancelFunc
}

func (f *scriptedFetcher) FetchMessage(ctx context.Context) (kafka.Message, error) {
	if f.fetches == len(f.msgs) {
		f.cancel()
		return kafka.Message{}, ctx.Err()
	}
	// kafka-go advances on fetch. A higher offset must not be fetched before commit.
	if f.fetches > len(f.commits) {
		f.t.Fatal("fetched beyond uncommitted message")
	}
	msg := f.msgs[f.fetches]
	f.fetches++
	return msg, nil
}
func (f *scriptedFetcher) CommitMessages(ctx context.Context, msgs ...kafka.Message) error {
	if len(msgs) != 1 {
		f.t.Fatal("not single commit")
	}
	m := msgs[0]
	f.commitAttempts = append(f.commitAttempts, m.Offset)
	if m.Offset == 2 && f.failCommit {
		f.failCommit = false
		return errors.New("transient commit")
	}
	f.commits = append(f.commits, m.Offset)
	return nil
}
func TestRunCommitsOnlyAfterSameMessageSuccess(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	activity := storetest.SeedActivity(t, s, 5, 0)
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	attempts := []string{}
	failed := false
	if err := s.DB().Callback().Create().Before("gorm:create").Register("test:transient", func(tx *gorm.DB) {
		if tx.Statement.Table != "seckill_orders" {
			return
		}
		row, ok := tx.Statement.Dest.(*store.SeckillOrderRow)
		if !ok {
			return
		}
		attempts = append(attempts, row.VoucherNo)
		if row.VoucherNo == event(activity, '2').Voucher && !failed {
			failed = true
			tx.AddError(errors.New("transient SQL"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer s.DB().Callback().Create().Remove("test:transient")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f := &scriptedFetcher{t: t, failCommit: true, cancel: cancel, msgs: []kafka.Message{message(event(activity, '1'), 1), message(event(activity, '2'), 2), message(event(activity, '3'), 3)}}
	err := h.Run(ctx, f)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("run=%v", err)
	}
	want := []string{event(activity, '1').Voucher, event(activity, '2').Voucher, event(activity, '2').Voucher, event(activity, '3').Voucher}
	if !reflect.DeepEqual(attempts, want) || !reflect.DeepEqual(f.commits, []int64{1, 2, 3}) || !reflect.DeepEqual(f.commitAttempts, []int64{1, 2, 2, 3}) {
		t.Fatalf("attempts=%v commits=%v commitAttempts=%v", attempts, f.commits, f.commitAttempts)
	}
}
func TestRunSkipsPoisonMessageWithCommit(t *testing.T) {
	var log bytes.Buffer
	h := consumer.NewHandler(nil, nil, logger(&log))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	f := &scriptedFetcher{t: t, cancel: cancel, msgs: []kafka.Message{{Topic: "seckill.orders", Offset: 1, Value: []byte("not JSON")}, {Topic: "seckill.orders", Offset: 2, Value: []byte(`{"voucher":"bad"}`)}}}
	if err := h.Run(ctx, f); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if h.Stats().Poison != 2 || h.Stats().Quarantined != 2 || !reflect.DeepEqual(f.commits, []int64{1, 2}) || !strings.Contains(log.String(), "not JSON") {
		t.Fatalf("stats=%+v commits=%v log=%s", h.Stats(), f.commits, log.String())
	}
}

type cancelFetcher struct {
	fetched int
	cancel  context.CancelFunc
}

func (f *cancelFetcher) FetchMessage(context.Context) (kafka.Message, error) {
	f.fetched++
	return kafka.Message{Value: []byte("invalid")}, nil
}
func (f *cancelFetcher) CommitMessages(context.Context, ...kafka.Message) error {
	f.cancel()
	return errors.New("commit failed")
}
func TestRunCancellationInterruptsCommitRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &cancelFetcher{cancel: cancel}
	start := time.Now()
	if err := consumer.NewHandler(nil, nil, logger(io.Discard)).Run(ctx, f); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if f.fetched != 1 || time.Since(start) > 500*time.Millisecond {
		t.Fatal("shutdown blocked or fetched ahead")
	}
}
func TestHandleSQLErrorDoesNotClearPending(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	ev := event(storetest.SeedActivity(t, s, 1, 0), '1')
	msg := message(ev, 1)
	if err := rdb.HSet(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher, msg.Value).Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("DROP TABLE seckill_outbox").Error; err != nil {
		t.Fatal(err)
	}
	if err := consumer.NewHandler(s, rdb, logger(io.Discard)).Handle(ctx, msg); err == nil {
		t.Fatal("SQL error swallowed")
	}
	if !rdb.HExists(ctx, seckill.PendingKey(ev.ActivityID), ev.Voucher).Val() {
		t.Fatal("pending removed before commit")
	}
}

type fakeOrders struct {
	reqs     []*mallv1.CreateSeckillOrderReq
	err      error
	reply    *mallv1.OrderReply
	onCreate func()
}

func (f *fakeOrders) CreateSeckillOrder(ctx context.Context, r *mallv1.CreateSeckillOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("missing timeout")
	}
	f.reqs = append(f.reqs, r)
	if f.onCreate != nil {
		f.onCreate()
	}
	return f.reply, f.err
}
func (f *fakeOrders) GetSeckillOrderState(context.Context, *mallv1.GetSeckillOrderStateReq, ...grpc.CallOption) (*mallv1.SeckillOrderStateReply, error) {
	panic("Task7 not in scope")
}
func (f *fakeOrders) ExpireSeckillOrder(context.Context, *mallv1.ExpireSeckillOrderReq, ...grpc.CallOption) (*mallv1.ExpireSeckillOrderReply, error) {
	panic("Task7 not in scope")
}
func outbox(t *testing.T, s *store.Store) store.OutboxRow {
	t.Helper()
	var row store.OutboxRow
	if err := s.DB().First(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}
func TestOutboxWorkerCreatesOrderWithSnapshot(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	ev := event(storetest.SeedActivity(t, s, 2, 0), '1')
	ev.CreatedAtMs = time.Now().Add(-time.Hour).UnixMilli()
	if _, err := s.PersistOrder(ctx, ev); err != nil {
		t.Fatal(err)
	}
	// Activity/goods edits must not enrich the immutable build snapshot; old reservation remains valid.
	if err := s.DB().Exec("UPDATE goods SET price_cent=99999 WHERE id=9113").Error; err != nil {
		t.Fatal(err)
	}
	client := &fakeOrders{reply: &mallv1.OrderReply{OrderNo: ev.Voucher}}
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	if err := h.ProcessOutbox(ctx, client, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	want := &mallv1.CreateSeckillOrderReq{TenantId: ev.TenantID, Voucher: ev.Voucher, GoodsId: ev.GoodsID, PriceCent: ev.PriceCent, FaceValueCent: ev.FaceCent, BonusCent: ev.BonusCent, ItemType: int32(ev.ItemType)}
	if len(client.reqs) != 1 || !reflect.DeepEqual(client.reqs[0], want) || outbox(t, s).Status != 2 {
		t.Fatalf("reqs=%+v row=%+v", client.reqs, outbox(t, s))
	}
}
func TestOutboxWorkerBackoffAndFifthFailure(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ev := event(storetest.SeedActivity(t, s, 2, 0), '1')
	ctx := context.Background()
	if _, err := s.PersistOrder(ctx, ev); err != nil {
		t.Fatal(err)
	}
	client := &fakeOrders{err: errors.New("RPC failed")}
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	for i := 1; i <= 5; i++ {
		before := time.Now()
		if err := h.ProcessOutbox(ctx, client, time.Now().Add(time.Hour)); err == nil {
			t.Fatal("RPC error swallowed")
		}
		row := outbox(t, s)
		want := int8(1)
		if i == 5 {
			want = 3
		}
		if row.RetryCount != i || row.Status != want || !row.NextRunAt.After(before) {
			t.Fatalf("row=%+v retry=%d", row, i)
		}
	}
	if h.Stats().OutboxErrors != 5 {
		t.Fatalf("stats=%+v", h.Stats())
	}
}
func TestOutboxPayloadQuarantineAndGuardedDone(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	ev := event(storetest.SeedActivity(t, s, 2, 0), '1')
	if _, err := s.PersistOrder(ctx, ev); err != nil {
		t.Fatal(err)
	}
	row := outbox(t, s)
	if err := s.DB().Exec("UPDATE seckill_outbox SET payload='{}' WHERE id=?", row.ID).Error; err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	client := &fakeOrders{}
	h := consumer.NewHandler(s, rdb, logger(&log))
	if err := h.ProcessOutbox(ctx, client, time.Now().Add(time.Minute)); err == nil {
		t.Fatal("payload error swallowed")
	}
	if len(client.reqs) != 0 || outbox(t, s).Status != 3 || !strings.Contains(log.String(), "outbox_payload") {
		t.Fatalf("row=%+v log=%s", outbox(t, s), log.String())
	}
	// A candidate may complete after Pull but before the worker acquires execution
	// ownership. Re-read under the row lock and skip it without invoking the RPC.
	s2, r2, _ := storetest.New(t)
	ev = event(storetest.SeedActivity(t, s2, 2, 0), '2')
	if _, err := s2.PersistOrder(ctx, ev); err != nil {
		t.Fatal(err)
	}
	row = outbox(t, s2)
	marked := false
	if err := s2.DB().Callback().Query().After("gorm:query").Register("test:completed-after-pull", func(tx *gorm.DB) {
		if tx.Statement.Table == "seckill_outbox" && !marked && !strings.Contains(tx.Statement.SQL.String(), "FOR UPDATE") {
			marked = true
			if err := s2.MarkOutboxDone(ctx, row.ID); err != nil {
				t.Error(err)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer s2.DB().Callback().Query().Remove("test:completed-after-pull")
	client = &fakeOrders{err: errors.New("must not execute")}
	if err := consumer.NewHandler(s2, r2, logger(io.Discard)).ProcessOutbox(ctx, client, time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("completed candidate: %v", err)
	}
	if len(client.reqs) != 0 {
		t.Fatal("completed candidate invoked authority")
	}
	if got := outbox(t, s2); got.Status != 2 || got.RetryCount != 0 {
		t.Fatalf("done reopened: %+v", got)
	}
}
func TestOutboxSQLAndEmptyReplyErrorsObservable(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	ev := event(storetest.SeedActivity(t, s, 2, 0), '1')
	if _, err := s.PersistOrder(ctx, ev); err != nil {
		t.Fatal(err)
	}
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	if err := h.ProcessOutbox(ctx, &fakeOrders{}, time.Now().Add(time.Minute)); err == nil {
		t.Fatal("nil RPC reply marked done")
	}
	if outbox(t, s).Status != 1 || outbox(t, s).RetryCount != 1 {
		t.Fatal("empty reply no retry")
	}
	if err := s.DB().Exec("DROP TABLE seckill_outbox").Error; err != nil {
		t.Fatal(err)
	}
	if err := h.ProcessOutbox(ctx, &fakeOrders{}, time.Now()); err == nil {
		t.Fatal("SQL pull swallowed")
	}
}

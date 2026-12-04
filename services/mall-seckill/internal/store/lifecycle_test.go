package store_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
)

func peerLifecycleStore(t *testing.T, s *store.Store) *store.Store {
	t.Helper()
	// A fresh database/sql pool proves coordination is cross-process, not a Go mutex.
	dial, ok := s.DB().Dialector.(*gormmysql.Dialector)
	if !ok {
		t.Fatal("expected MySQL dialector")
	}
	peer, err := store.OpenStore(dial.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	return peer
}

func TestLifecycleActivityLockSerializesEndWarmupAndPersist(t *testing.T) {
	for _, op := range []string{"end", "warmup", "persist"} {
		t.Run(op, func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			id := storetest.SeedWarmActivity(t, s, rdb, 3)
			peer := peerLifecycleStore(t, s)
			tx := s.DB().Begin()
			if tx.Error != nil {
				t.Fatal(tx.Error)
			}
			defer tx.Rollback()
			if err := tx.Exec("SELECT id FROM seckill_activities WHERE id=? FOR UPDATE", id).Error; err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
			defer cancel()
			var err error
			switch op {
			case "end":
				err = peer.End(ctx, rdb, id, time.Now())
			case "warmup":
				_, err = peer.Warmup(ctx, rdb, id, time.Now())
			default:
				_, err = peer.PersistOrder(ctx, seckill.OrderEvent{Voucher: "M20261129120000000001", ActivityID: id, TenantID: 920901, GoodsID: 9113, PriceCent: 100, ItemType: 1, CreatedAtMs: time.Now().UnixMilli()})
			}
			if err == nil {
				t.Fatalf("%s ignored another connection's lifecycle lock", op)
			}
			if got := rdb.HGet(context.Background(), seckill.MetaKey(id), "status").Val(); got != "2" {
				t.Fatal("waiter changed Redis gate", got)
			}
			if err := tx.Rollback().Error; err != nil {
				t.Fatal(err)
			}
			if _, err := peer.Warmup(context.Background(), rdb, id, time.Now()); err != nil {
				t.Fatal("cancelled lock leaked", err)
			}
		})
	}
}

func TestEndPendingHandoffCannotDropPersistingTicket(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	id := storetest.SeedWarmActivity(t, s, rdb, 2)
	peer := peerLifecycleStore(t, s)
	res, code, err := seckill.Reserve(context.Background(), rdb, id, 920901, "M20261129120000", time.Now())
	if err != nil || code != seckill.ReserveOK {
		t.Fatal(code, err)
	}
	locked := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	// Pause consumer before creating its ticket: the activity lock must already be held.
	s.DB().Callback().Create().Before("gorm:create").Register("lifecycle-persist-gate", func(tx *gorm.DB) {
		if tx.Statement.Table == "seckill_orders" {
			once.Do(func() { close(locked); <-release })
		}
	})
	defer s.DB().Callback().Create().Remove("lifecycle-persist-gate")
	done := make(chan error, 1)
	go func() {
		_, e := s.PersistOrder(context.Background(), res.Event)
		if e == nil {
			e = rdb.HDel(context.Background(), seckill.PendingKey(id), res.Voucher).Err()
		}
		done <- e
	}()
	select {
	case <-locked:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("persist did not reach gate")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	err = peer.End(ctx, rdb, id, time.Now())
	cancel()
	close(release)
	if err == nil {
		t.Fatal("End bypassed persisting activity lock")
	}
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	if err = peer.End(context.Background(), rdb, id, time.Now()); !errors.Is(err, store.ErrEndBlocked) {
		t.Fatal("live ticket not protected after pending delete", err)
	}
	row, _ := s.GetActivity(context.Background(), id)
	if row.Status != 2 || rdb.Exists(context.Background(), seckill.StockKey(id)).Val() != 1 {
		t.Fatal("live ticket recovery keys deleted", row)
	}
}

func TestConcurrentEndBlockerCannotReopenNewerEnd(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	id := storetest.SeedWarmActivity(t, s, rdb, 2)
	peer := peerLifecycleStore(t, s)
	ticket := store.SeckillOrderRow{VoucherNo: "M20261129120000000002", ActivityID: id, TenantID: 920902, Status: store.SeckillPendingPayment}
	if err := s.DB().Create(&ticket).Error; err != nil {
		t.Fatal(err)
	}
	counted := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	s.DB().Callback().Query().After("gorm:query").Register("lifecycle-end-blocker", func(tx *gorm.DB) {
		if tx.Statement.Table == "seckill_orders" && strings.Contains(tx.Statement.SQL.String(), "count(") {
			once.Do(func() { close(counted); <-release })
		}
	})
	defer s.DB().Callback().Query().Remove("lifecycle-end-blocker")
	first := make(chan error, 1)
	go func() { first <- s.End(context.Background(), rdb, id, time.Now()) }()
	select {
	case <-counted:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("End did not reach live count")
	}
	if err := peer.DB().Model(&store.SeckillOrderRow{}).Where("id=?", ticket.ID).Update("status", store.SeckillCancelled).Error; err != nil {
		close(release)
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	err := peer.End(ctx, rdb, id, time.Now())
	cancel()
	close(release)
	if err == nil {
		t.Fatal("new End overtook old blocker's lifecycle lock")
	}
	if err := <-first; !errors.Is(err, store.ErrEndBlocked) {
		t.Fatal(err)
	}
	if err := peer.End(context.Background(), rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	assertNotLive(t, s, rdb, id)
	if _, err := s.Warmup(context.Background(), rdb, id, time.Now()); !errors.Is(err, store.ErrWarmupState) {
		t.Fatal("ended activity re-warmed", err)
	}
}

func TestPersistEndedActivityRejectsNewEventButReplaysExisting(t *testing.T) {
	s, _, _ := storetest.New(t)
	id := storetest.SeedActivity(t, s, 2, 0)
	ev := seckill.OrderEvent{Voucher: "M20261129120000000003", ActivityID: id, TenantID: 920903, GoodsID: 9113, PriceCent: 100, ItemType: 1, CreatedAtMs: time.Now().UnixMilli()}
	if _, err := s.PersistOrder(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	if err := s.SetActivityStatus(context.Background(), id, 3); err != nil {
		t.Fatal(err)
	}
	if result, err := s.PersistOrder(context.Background(), ev); err != nil || result != store.AlreadyPersisted {
		t.Fatal("immutable replay rejected", result, err)
	}
	ev.Voucher = fmt.Sprintf("M20261129120000%06d", 4)
	ev.TenantID++
	if _, err := s.PersistOrder(context.Background(), ev); !errors.Is(err, store.ErrStockCeiling) {
		t.Fatal("new ended activity event persisted", err)
	}
	row, _ := s.GetActivity(context.Background(), id)
	if row.SoldStock != 1 {
		t.Fatal(row)
	}
}

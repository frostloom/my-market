package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

// namedBoundary is a LegacyBoundarySource with an explicit topic/group so tests
// can model a legitimately non-default configured original consumer group.
type namedBoundary struct {
	topic, group string
	boundary     seckill.LegacyKafkaBoundary
	err          error
}

func (n *namedBoundary) Snapshot(context.Context) (seckill.LegacyKafkaBoundary, error) {
	if n.err != nil {
		return seckill.LegacyKafkaBoundary{}, n.err
	}
	b := n.boundary
	b.Topic, b.Group = n.topic, n.group
	return b, nil
}
func (n *namedBoundary) Topic() string { return n.topic }
func (n *namedBoundary) Group() string { return n.group }

// TestTask9b2aFix1FreezePersistsConfiguredKafkaGroup proves a legitimately
// non-default configured group is stored and survives freeze -> report -> confirm.
func TestTask9b2aFix1FreezePersistsConfiguredKafkaGroup(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	const group = "seckill-persist-r4"
	if err := s.SetCutoverKafkaIdentity(seckill.LegacyKafkaTopic, group); err != nil {
		t.Fatalf("install identity: %v", err)
	}
	id, _ := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	row, err := s.FreezeLegacy(ctx, id, "op", "freeze", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if row.KafkaTopic != seckill.LegacyKafkaTopic || row.KafkaGroup != group {
		t.Fatalf("freeze stored %q/%q, want configured group %q", row.KafkaTopic, row.KafkaGroup, group)
	}
	src := &namedBoundary{topic: seckill.LegacyKafkaTopic, group: group, boundary: seckill.LegacyKafkaBoundary{
		Partitions: []seckill.LegacyPartitionBoundary{{Partition: 0, HighWatermark: 3, CommittedOffset: 3}},
	}}
	report, err := s.CutoverReport(ctx, id, src)
	if err != nil {
		t.Fatal(err)
	}
	if report.KafkaError != "" || len(report.Problems) != 0 || !report.DrainedReady {
		t.Fatalf("configured-group report blocked: kafka=%q problems=%v ready=%v", report.KafkaError, report.Problems, report.DrainedReady)
	}
	confirmed, err := s.ConfirmLegacyDrain(ctx, row.ID, src)
	if err != nil {
		t.Fatalf("confirm with configured group: %v", err)
	}
	if confirmed.KafkaGroup != group {
		t.Fatalf("stored group changed to %q", confirmed.KafkaGroup)
	}
}

// TestTask9b2aFix1ReportRejectsWrongGroupOrTopic proves a report built from a
// different group/topic than the stored row is visibly blocked, never ready.
func TestTask9b2aFix1ReportRejectsWrongGroupOrTopic(t *testing.T) {
	for name, tc := range map[string]*namedBoundary{
		"wrong_group": {topic: seckill.LegacyKafkaTopic, group: "some-other-group"},
		"wrong_topic": {topic: "seckill.orders.v2", group: seckill.LegacyKafkaGroupDefault},
	} {
		t.Run(name, func(t *testing.T) {
			s, rdb, cleanup := storetest.New(t)
			defer cleanup()
			s.SetCutoverRedis(rdb)
			ctx := context.Background()
			id, _ := seedLegacyActivity(t, s, 4)
			if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, err := s.FreezeLegacy(ctx, id, "op", "freeze", time.Now()); err != nil {
				t.Fatal(err)
			}
			tc.boundary = seckill.LegacyKafkaBoundary{Partitions: []seckill.LegacyPartitionBoundary{{Partition: 0, HighWatermark: 1, CommittedOffset: 1}}}
			report, err := s.CutoverReport(ctx, id, tc)
			if err != nil {
				t.Fatal(err)
			}
			if report.DrainedReady {
				t.Fatalf("%s report claimed drain-ready", name)
			}
			if report.KafkaError == "" && len(report.Problems) == 0 {
				t.Fatalf("%s identity mismatch not visible", name)
			}
		})
	}
}

// TestTask9b2aFix1ReportSnapshotErrorIsNotReady proves a snapshot error can never
// leave the report drain-ready.
func TestTask9b2aFix1ReportSnapshotErrorIsNotReady(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, _ := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FreezeLegacy(ctx, id, "op", "freeze", time.Now()); err != nil {
		t.Fatal(err)
	}
	report, err := s.CutoverReport(ctx, id, &namedBoundary{topic: seckill.LegacyKafkaTopic, group: seckill.LegacyKafkaGroupDefault, err: errors.New("broker refused")})
	if err != nil {
		t.Fatal(err)
	}
	if report.KafkaError == "" || report.DrainedReady {
		t.Fatalf("snapshot error left ready=%v kafkaErr=%q", report.DrainedReady, report.KafkaError)
	}
}

// TestTask9b2aFix1FreezeRefusesIdentityConflict proves a repeat freeze under a
// different configured identity is an explicit refusal, not a silent rewrite.
func TestTask9b2aFix1FreezeRefusesIdentityConflict(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, _ := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	first, err := s.FreezeLegacy(ctx, id, "op", "freeze", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// A second Store with a different configured group must refuse, not rewrite.
	peer := peerLifecycleStore(t, s)
	peer.SetCutoverRedis(rdb)
	if err := peer.SetCutoverKafkaIdentity(seckill.LegacyKafkaTopic, "seckill-persist-r4"); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.FreezeLegacy(ctx, id, "op", "freeze again", time.Now()); err == nil {
		t.Fatal("conflicting identity silently accepted")
	}
	stored, err := s.GetLegacyCutoverByID(ctx, first.ID)
	if err != nil || stored.KafkaGroup != first.KafkaGroup {
		t.Fatalf("stored identity rewritten: %+v %v", stored, err)
	}
}

// TestTask9b2aFix1IdentitySetterValidation proves the setter is pure and bounded.
func TestTask9b2aFix1IdentitySetterValidation(t *testing.T) {
	s := &store.Store{}
	for _, tc := range []struct{ topic, group string }{
		{"", seckill.LegacyKafkaGroupDefault},
		{"seckill.orders.v2", seckill.LegacyKafkaGroupDefault},
		{seckill.LegacyKafkaTopic, ""},
		{seckill.LegacyKafkaTopic, "has space"},
	} {
		if err := s.SetCutoverKafkaIdentity(tc.topic, tc.group); err == nil {
			t.Fatalf("invalid identity accepted: %+v", tc)
		}
	}
	if err := s.SetCutoverKafkaIdentity(seckill.LegacyKafkaTopic, "g1"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetCutoverKafkaIdentity(seckill.LegacyKafkaTopic, "g2"); err == nil {
		t.Fatal("identity mutation after install accepted")
	}
	if err := s.SetCutoverKafkaIdentity(seckill.LegacyKafkaTopic, "g1"); err != nil {
		t.Fatalf("idempotent install refused: %v", err)
	}
}

// TestTask9b2aFix1UnpaidCompletenessBlocksReady proves a missing/malformed order
// line is a visible problem and can never be drain-ready.
func TestTask9b2aFix1UnpaidCompletenessBlocksReady(t *testing.T) {
	type seed func(t *testing.T, s *store.Store, id, goodsID uint64, voucher string)
	for name, seedOrder := range map[string]seed{
		"missing_order": func(*testing.T, *store.Store, uint64, uint64, string) {},
		"missing_item": func(t *testing.T, s *store.Store, id, goodsID uint64, voucher string) {
			insertOrder(t, s, voucher, 920100, 3)
		},
		"wrong_tenant": func(t *testing.T, s *store.Store, id, goodsID uint64, voucher string) {
			insertOrderWithItem(t, s, voucher, 920101, 3, goodsID, 1)
		},
		"wrong_kind": func(t *testing.T, s *store.Store, id, goodsID uint64, voucher string) {
			insertOrderWithItem(t, s, voucher, 920100, 1, goodsID, 1)
		},
		"wrong_goods": func(t *testing.T, s *store.Store, id, goodsID uint64, voucher string) {
			insertOrderWithItem(t, s, voucher, 920100, 3, goodsID+1, 1)
		},
		"two_items": func(t *testing.T, s *store.Store, id, goodsID uint64, voucher string) {
			insertOrderWithItem(t, s, voucher, 920100, 3, goodsID, 1)
			addItemLine(t, s, voucher, 2, goodsID, 1)
		},
		"good_plus_bad_line": func(t *testing.T, s *store.Store, id, goodsID uint64, voucher string) {
			insertOrderWithItem(t, s, voucher, 920100, 3, goodsID, 1)
			addItemLine(t, s, voucher, 2, goodsID+7, 1)
		},
		"qty_two": func(t *testing.T, s *store.Store, id, goodsID uint64, voucher string) {
			insertOrderWithItem(t, s, voucher, 920100, 3, goodsID, 2)
		},
		// The single item points at order A's order_id but carries a different
		// order_no. The identity must be bound to the ticket voucher, not merely
		// reachable through the join, or fulfillment (which looks up order_no+line)
		// would find no line while this report claims completeness.
		"wrong_item_order_no": func(t *testing.T, s *store.Store, id, goodsID uint64, voucher string) {
			insertOrderWithItem(t, s, voucher, 920100, 3, goodsID, 1)
			if err := s.DB().Exec("UPDATE mall_order_items SET order_no=? WHERE order_no=?", "M20261128123456009999", voucher).Error; err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, rdb, cleanup := storetest.New(t)
			defer cleanup()
			s.SetCutoverRedis(rdb)
			ctx := context.Background()
			id, goodsID := seedLegacyActivity(t, s, 4)
			if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
				t.Fatal(err)
			}
			voucher := "M20261128123456000100"
			if err := s.DB().Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status) VALUES (?,?,?,?)", voucher, id, 920100, store.SeckillPendingPayment).Error; err != nil {
				t.Fatal(err)
			}
			seedOrder(t, s, id, goodsID, voucher)
			if _, err := s.FreezeLegacy(ctx, id, "op", "freeze", time.Now()); err != nil {
				t.Fatal(err)
			}
			src := drained(0)
			report, err := s.CutoverReport(ctx, id, src)
			if err != nil {
				t.Fatal(err)
			}
			if report.MissingOrderItems == 0 {
				t.Fatalf("%s not counted as incomplete: %+v", name, report)
			}
			if report.DrainedReady {
				t.Fatalf("%s claimed drain-ready", name)
			}
			if len(report.Problems) == 0 {
				t.Fatalf("%s produced no visible problem", name)
			}
		})
	}
}

// TestTask9b2aFix1ValidUnpaidOrderIsReady proves the exact one-line case still
// reports ready (the fix must not over-block).
func TestTask9b2aFix1ValidUnpaidOrderIsReady(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, goodsID := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	voucher := "M20261128123456000101"
	if err := s.DB().Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status) VALUES (?,?,?,?)", voucher, id, 920100, store.SeckillPendingPayment).Error; err != nil {
		t.Fatal(err)
	}
	insertOrderWithItem(t, s, voucher, 920100, 3, goodsID, 1)
	if _, err := s.FreezeLegacy(ctx, id, "op", "freeze", time.Now()); err != nil {
		t.Fatal(err)
	}
	report, err := s.CutoverReport(ctx, id, drained(0))
	if err != nil {
		t.Fatal(err)
	}
	if report.MissingOrderItems != 0 || !report.DrainedReady || len(report.Problems) != 0 {
		t.Fatalf("valid unpaid order blocked: missing=%d ready=%v problems=%v", report.MissingOrderItems, report.DrainedReady, report.Problems)
	}
}

func insertOrder(t *testing.T, s *store.Store, voucher string, tenant uint64, kind int) {
	t.Helper()
	if err := s.DB().Exec("INSERT INTO mall_orders (order_no,tenant_id,status,amount_cent,idem_key,kind) VALUES (?,?,?,?,?,?)", voucher, tenant, 1, 6900, "idem-"+voucher, kind).Error; err != nil {
		t.Fatal(err)
	}
}

func insertOrderWithItem(t *testing.T, s *store.Store, voucher string, tenant uint64, kind int, goodsID uint64, qty int) {
	t.Helper()
	insertOrder(t, s, voucher, tenant, kind)
	addItemLine(t, s, voucher, 1, goodsID, qty)
}

func addItemLine(t *testing.T, s *store.Store, voucher string, line int, goodsID uint64, qty int) {
	t.Helper()
	if err := s.DB().Exec("INSERT INTO mall_order_items (order_id,order_no,line_no,type,goods_id,qty,price_snapshot_cent) SELECT id,order_no,?,1,?,?,6900 FROM mall_orders WHERE order_no=?", line, goodsID, qty, voucher).Error; err != nil {
		t.Fatal(err)
	}
}

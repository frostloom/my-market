package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

func TestTask3IntentGuardIdentityAndCursorProgress(t *testing.T) {
	for _, kind := range []string{"policy2", "corrupt", "voucher", "activity", "tenant", "created", "missing_nonlegacy"} {
		t.Run(kind, func(t *testing.T) {
			s, _, _ := storetest.New(t)
			ctx := context.Background()
			id := storetest.SeedActivity(t, s, 5, 0)
			blocked := persistEvent(id)
			blocked.CreatedAtMs = time.Now().Add(-time.Hour).UnixMilli()
			later := blocked
			later.Voucher = "M20261127120000000002"
			later.TenantID++
			for _, ev := range []seckill.OrderEvent{blocked, later} {
				if _, err := s.PersistOrder(ctx, ev); err != nil {
					t.Fatal(err)
				}
			}
			ev := blocked
			switch kind {
			case "policy2":
				ev.EventID = "seckill.reservation:" + ev.Voucher
				ev.TransportVersion = 2
				ev.PolicyVersion = 2
				ev.OrdinaryPriceCent = 200
				ev.DiscountDeadlineMs = ev.CreatedAtMs + 60000
				ev.AllocationID = 1
				ev.PromotionVersion = 1
			case "voucher":
				ev.Voucher = later.Voucher
			case "activity":
				ev.ActivityID++
			case "tenant":
				ev.TenantID++
			case "created":
				ev.CreatedAtMs++
			}
			b, _ := json.Marshal(ev)
			if kind == "corrupt" {
				b = []byte(`{}`)
			}
			if kind == "missing_nonlegacy" {
				if err := s.DB().Exec("DELETE FROM seckill_outbox WHERE voucher_no=?", blocked.Voucher).Error; err != nil {
					t.Fatal(err)
				}
				if err := s.DB().Exec("UPDATE seckill_orders SET voucher_no=? WHERE voucher_no=?", "S20261127120000000001", blocked.Voucher).Error; err != nil {
					t.Fatal(err)
				}
				blocked.Voucher = "S20261127120000000001"
			} else if err := s.DB().Exec("UPDATE seckill_outbox SET payload=? WHERE voucher_no=?", string(b), blocked.Voucher).Error; err != nil {
				t.Fatal(err)
			}
			calls := 0
			orders := &storetest.FakeOrderState{StateFn: func(_ context.Context, r *mallv1.GetSeckillOrderStateReq) (*mallv1.SeckillOrderStateReply, error) {
				calls++
				if r.OrderNo != later.Voucher {
					t.Error("blocked intent called authority", r.OrderNo)
				}
				return &mallv1.SeckillOrderStateReply{Exists: true, Kind: 3, Status: "created"}, nil
			}, ExpireFn: func(context.Context, *mallv1.ExpireSeckillOrderReq) (*mallv1.ExpireSeckillOrderReply, error) {
				return &mallv1.ExpireSeckillOrderReply{Expired: true, Status: "closed", ClosedReason: "timeout"}, nil
			}}
			if _, err := s.CloseTimedOutSeckill(ctx, orders, time.Now(), 1); err == nil {
				t.Error("blocked intent not visible", kind)
			}
			if _, err := s.CloseTimedOutSeckill(ctx, orders, time.Now(), 1); err != nil {
				t.Fatal("blocked policy starved later legacy", err)
			}
			if calls != 1 {
				t.Fatal("bad cursor progress", calls)
			}
			ticket, err := s.GetTicket(ctx, blocked.Voucher)
			if err != nil || ticket.Status != store.SeckillPendingPayment {
				t.Fatal("blocked ticket mutated", err)
			}
			var sold int64
			s.DB().Raw("SELECT sold_stock FROM seckill_activities WHERE id=?", id).Scan(&sold)
			if sold != 1 {
				t.Fatal("blocked inventory mutated", sold)
			}
		})
	}
}

func TestTask3Policy2NeverUsesLegacyTimeout(t *testing.T) {
	s, _, _ := storetest.New(t)
	ctx := context.Background()
	ev := persistEvent(storetest.SeedActivity(t, s, 3, 0))
	ev.CreatedAtMs = time.Now().Add(-time.Hour).UnixMilli()
	if _, err := s.PersistOrder(ctx, ev); err != nil {
		t.Fatal(err)
	}
	ev.EventID = "seckill.reservation:" + ev.Voucher
	ev.TransportVersion = 2
	ev.PolicyVersion = 2
	ev.OrdinaryPriceCent = 200
	ev.DiscountDeadlineMs = ev.CreatedAtMs + 60000
	ev.AllocationID = 1
	ev.PromotionVersion = 1
	b, _ := json.Marshal(ev)
	if err := s.DB().Exec("UPDATE seckill_outbox SET payload=? WHERE voucher_no=? AND kind=1", string(b), ev.Voucher).Error; err != nil {
		t.Fatal(err)
	}
	calls := 0
	orders := &storetest.FakeOrderState{StateFn: func(context.Context, *mallv1.GetSeckillOrderStateReq) (*mallv1.SeckillOrderStateReply, error) {
		calls++
		return &mallv1.SeckillOrderStateReply{Exists: true, Kind: 3, Status: "closed", ClosedReason: "timeout"}, nil
	}, ExpireFn: func(context.Context, *mallv1.ExpireSeckillOrderReq) (*mallv1.ExpireSeckillOrderReply, error) {
		calls++
		return &mallv1.ExpireSeckillOrderReply{Expired: true, Status: "closed", ClosedReason: "timeout"}, nil
	}}
	if _, err := s.CloseTimedOutSeckill(ctx, orders, time.Now(), 10); !errors.Is(err, seckill.ErrPolicyNotReady) {
		t.Fatal("policy2 timeout not explicitly notready", err)
	}
	if _, err := s.SyncTicketStates(ctx, orders, time.Now(), 10); !errors.Is(err, seckill.ErrPolicyNotReady) {
		t.Fatal("policy2 sync not explicitly notready", err)
	}
	if calls != 0 {
		t.Fatal("policy2 called old15min RPC", calls)
	}
	ticket, err := s.GetTicket(ctx, ev.Voucher)
	if err != nil || ticket.Status != store.SeckillPendingPayment {
		t.Fatal("policy2 mutated", err)
	}
	counts(t, s, ev.ActivityID, 1, 1, 1)
}

func TestTask3VersionMetadataRoundTrip(t *testing.T) {
	s, _, _ := storetest.New(t)
	ev := persistEvent(storetest.SeedActivity(t, s, 3, 0))
	raw, _ := json.Marshal(ev)
	var fields map[string]any
	json.Unmarshal(raw, &fields)
	fields["event_id"] = "seckill.reservation:" + ev.Voucher
	fields["transport_version"] = 2
	fields["policy_version"] = 1
	raw, _ = json.Marshal(fields)
	decoded, err := store.DecodeOrderEvent(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.PersistOrder(context.Background(), decoded); err != nil {
		t.Fatal(err)
	}
	rows, err := s.PullOutbox(context.Background(), store.OutboxCreateOrder, time.Now().Add(time.Hour), 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	var persisted map[string]any
	json.Unmarshal(rows[0].Payload, &persisted)
	if persisted["event_id"] != "seckill.reservation:"+ev.Voucher || persisted["transport_version"] != float64(2) || persisted["policy_version"] != float64(1) {
		t.Fatal("immutable transport/policy metadata lost", persisted)
	}
	fields["event_id"] = "changed-identity"
	changed, _ := json.Marshal(fields)
	mutated, err := store.DecodeOrderEvent(changed)
	if !errors.Is(err, store.ErrInvalidEvent) {
		t.Fatalf("event_id mapping mismatch accepted: %v", err)
	}
	mutated = decoded
	mutated.CreatedAtMs++
	if _, err = s.PersistOrder(context.Background(), mutated); !errors.Is(err, store.ErrVoucherConflict) {
		t.Fatalf("identity collision not rejected: %v", err)
	}
	counts(t, s, ev.ActivityID, 1, 1, 1)
}

func TestTask3RejectPartialUnknownAndPolicy2NotReady(t *testing.T) {
	raw, _ := json.Marshal(persistEvent(1))
	var base map[string]any
	json.Unmarshal(raw, &base)
	cases := []map[string]any{
		{"event_id": "x"}, {"transport_version": 2}, {"policy_version": 1},
		{"event_id": "x", "transport_version": 3, "policy_version": 1},
		{"event_id": "x", "transport_version": 2, "policy_version": 3},
		{"event_id": "x", "transport_version": 2, "policy_version": 2},
		{"ordinary_price_cent": 200},
		{"event_id": nil, "transport_version": 2, "policy_version": 1},
	}
	for i, extra := range cases {
		fields := map[string]any{}
		for k, v := range base {
			fields[k] = v
		}
		for k, v := range extra {
			fields[k] = v
		}
		b, _ := json.Marshal(fields)
		if _, err := store.DecodeOrderEvent(b); err == nil {
			t.Errorf("case %d accepted partial/unknown metadata", i)
		}
	}
	if _, err := store.DecodeOrderEvent(raw); err != nil {
		t.Fatal("literal legacy rejected", err)
	}
}

package consumer_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/services/mall-seckill/internal/app"
	"github.com/frostloom/my-market/services/mall-seckill/internal/consumer"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"io"
	"net"
	"os"
	"strconv"
	"testing"
	"time"
)

// Owned broker protocol proof only: policy1 manually constructed diagnostic event,
// disposable 14-table SQL + miniredis + explicit fake authority. Not real ingress,
// not a claim of policy2 migration, actual mall-order/payment or business readiness.
func TestTask3RealRocketMQDiagnosticBridge(t *testing.T) {
	if os.Getenv("TASK3_REAL_PROBE") != "1" {
		t.Skip("explicit owned real-probe launcher only")
	}
	endpoint := os.Getenv("MALLMQ_VERIFY_ENDPOINT")
	host, port, err := net.SplitHostPort(endpoint)
	n, _ := strconv.Atoi(port)
	if err != nil || !net.ParseIP(host).IsLoopback() || n < 20000 || n > 65535 || os.Getenv("R4_VERIFICATION_OWNER") != "task9-020a775-r4-seckill" || os.Getenv("R4_VERIFICATION_PROJECT") != "my-market-r4-verify" {
		t.Fatal("refuse unowned broker endpoint")
	}
	c := mallmq.Config{Endpoint: endpoint, Plaintext: true, DialTimeout: 5 * time.Second, RequestTimeout: 5 * time.Second, AwaitDuration: 5 * time.Second, MaxDelay: 24 * time.Hour, Topics: map[string]mallmq.TopicType{seckill.RocketMQTopic: mallmq.Normal}, ConsumerGroup: seckill.RocketMQGroup, AccessKey: os.Getenv("MALLMQ_ACCESS_KEY"), SecretKey: os.Getenv("MALLMQ_SECRET_KEY")}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	if err := mallmq.QueryRoute(ctx, c, seckill.RocketMQTopic); err != nil {
		t.Fatal("real public signed route not ready", err)
	}
	t.Log("REAL_ROUTE_NORMAL_READY read-only QueryRoute; no healthcheck Send")
	publisher, err := mallmq.NewPublisher(c)
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()
	prod := seckill.NewRocketMQProducer(publisher, nil)
	s, rdb, _ := storetest.New(t)
	id := storetest.SeedActivity(t, s, 3, 0)
	ev := event(id, '1')
	ev.Voucher = "M" + time.Now().UTC().Format("20060102150405") + fmt.Sprintf("%06d", time.Now().UnixNano()%999999+1)
	ev.CreatedAtMs = time.Now().UnixMilli()
	ev.EventID = "seckill.reservation:" + ev.Voucher
	ev.TransportVersion = 2
	ev.PolicyVersion = 1
	b, _ := json.Marshal(ev)
	if err := rdb.HSet(ctx, seckill.PendingKey(id), ev.Voucher, b).Err(); err != nil {
		t.Fatal(err)
	}
	if err := prod.Publish(ctx, strconv.FormatUint(id, 10), b); err != nil {
		t.Fatal(err)
	}
	svc := app.NewService(s, s, s, rdb, prod, nil, time.Now)
	reply, err := svc.GetVoucher(ctx, ev.Voucher, ev.TenantID)
	if err != nil || reply.GetStatus() != "queued" {
		t.Fatal("consumer paused must remain queued", reply, err)
	}
	ticket, err := s.GetTicket(ctx, ev.Voucher)
	if err != nil || ticket != nil {
		t.Fatal("paused consumer persisted")
	}
	t.Log("REAL_PAUSED_CONSUMER queued=true ticket=false policy_version=1 manual_owned_fixture=true")
	rx, err := mallmq.NewReceiver(c)
	if err != nil {
		t.Fatal(err)
	}
	defer rx.Close()
	receive := func() mallmq.Delivery {
		for ctx.Err() == nil {
			ds, err := rx.Receive(ctx, 16, 10*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range ds {
				if d.Event.EventID == ev.EventID {
					return d
				}
				t.Fatal("unexpected broker event retained without ACK", d.MessageID)
			}
		}
		t.Fatal(ctx.Err())
		return mallmq.Delivery{}
	}
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	first := receive()
	if first.MessageID == "" || first.Topic != seckill.RocketMQTopic {
		t.Fatal("real broker identity missing")
	}
	if err := h.HandleRocketMQ(ctx, first); err != nil {
		t.Fatal(err)
	}
	// Intentionally do not ACK first receipt: broker invisibility expires naturally.
	// Same message, fresh receipt must replay the shared SQL core without duplication.
	replay := receive()
	if replay.MessageID != first.MessageID {
		t.Fatal("not same broker message")
	}
	if err := h.HandleRocketMQ(ctx, replay); err != nil {
		t.Fatal(err)
	}
	if err := rx.Ack(ctx, replay); err != nil {
		t.Fatal("real protocol ACK", err)
	}
	if h.Stats().Persisted != 1 || h.Stats().AlreadyPersisted != 1 {
		t.Fatal("real redelivery not idempotent", h.Stats())
	}
	rows, err := s.PullOutbox(ctx, store.OutboxCreateOrder, time.Now().Add(time.Hour), 10)
	if err != nil || len(rows) != 1 {
		t.Fatal(err, len(rows))
	}
	original, err := store.DecodeOrderEvent(rows[0].Payload)
	if err != nil || original != ev {
		t.Fatal("versions lost in real durable intent", err)
	}
	reply, err = svc.GetVoucher(ctx, ev.Voucher, ev.TenantID)
	if err != nil || reply.GetStatus() != "queued" {
		t.Fatal("ticket alone must remain queued", reply, err)
	}
	t.Log("REAL_RESUMED_CONSUMER ticket=1 createintent=1 metadata_preserved=true replay_idempotent=true ACK=confirmed")
	orders := &storetest.FakeOrderState{}
	if err := h.ProcessOutbox(ctx, orders, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	reply, err = svc.GetVoucher(ctx, ev.Voucher, ev.TenantID)
	if err != nil || reply.GetStatus() != "pending_payment" {
		t.Fatal("authority stub completed intent", reply, err)
	}
	if !errors.Is(ctx.Err(), nil) {
		t.Fatal(ctx.Err())
	}
	t.Log("REAL_BRIDGE_DONE authority=fakeOrderState status=pending_payment policy1_diagnostic_only=true actual_mall_order=false policy2_enabled=false real_ingress=false")
}

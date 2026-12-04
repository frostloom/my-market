package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/frostloom/my-market/pkg/mallmq"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

const owner = "task9-020a775-r4-seckill"

func emit(kind string, values map[string]any) {
	values["check"] = kind
	b, _ := json.Marshal(values)
	fmt.Println(string(b))
}
func run() error {
	endpoint := os.Getenv("MALLMQ_VERIFY_ENDPOINT")
	host, port, err := net.SplitHostPort(endpoint)
	p, _ := strconv.Atoi(port)
	if err != nil || !net.ParseIP(host).IsLoopback() || p < 20000 || p > 65535 || os.Getenv("R4_VERIFICATION_OWNER") != owner || os.Getenv("R4_VERIFICATION_PROJECT") != "my-market-r4-verify" {
		return errors.New("refuse endpoint: require loopback high port and private project/owner flags")
	}
	cfg := mallmq.Config{Endpoint: endpoint, Plaintext: true, DialTimeout: 5 * time.Second, RequestTimeout: 10 * time.Second, AwaitDuration: 5 * time.Second, MaxDelay: 24 * time.Hour, AccessKey: os.Getenv("MALLMQ_ACCESS_KEY"), SecretKey: os.Getenv("MALLMQ_SECRET_KEY")}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	cfg.ConsumerGroup = "mall_verify_task1_normal"
	cfg.Topics = map[string]mallmq.TopicType{"mall_verify_task1_normal": mallmq.Normal}
	normal, err := mallmq.NewPublisher(cfg)
	if err != nil {
		return err
	}
	defer normal.Close()
	nr, err := mallmq.NewReceiver(cfg)
	if err != nil {
		return err
	}
	defer nr.Close()
	cfg.ConsumerGroup = "mall_verify_task1_delay"
	cfg.Topics = map[string]mallmq.TopicType{"mall_verify_task1_delay": mallmq.Delay}
	delayed, err := mallmq.NewPublisher(cfg)
	if err != nil {
		return err
	}
	defer delayed.Close()
	dr, err := mallmq.NewReceiver(cfg)
	if err != nil {
		return err
	}
	defer dr.Close()
	idleStart := time.Now()
	idle, err := nr.Receive(ctx, 1, 10*time.Second)
	if err != nil {
		return fmt.Errorf("idle poll failed: %w", err)
	}
	if len(idle) != 0 {
		return errors.New("expected empty owned topic before this probe; stop without ACK")
	}
	emit("idle_poll", map[string]any{"empty": true, "elapsed_ms": time.Since(idleStart).Milliseconds()})
	runID := strconv.FormatInt(time.Now().UnixNano(), 10)
	event := func(suffix string) mallmq.Envelope {
		return mallmq.Envelope{EventID: "task1-" + runID + "-" + suffix, EventType: "verify", SchemaVersion: 1, AggregateID: runID, AggregateVersion: 1, OccurredAtMs: time.Now().UnixMilli(), Payload: json.RawMessage(`{"private_probe":true}`)}
	}
	receive := func(rx mallmq.Receiver, id string) (mallmq.Delivery, error) {
		for {
			if err := ctx.Err(); err != nil {
				return mallmq.Delivery{}, err
			}
			ds, err := rx.Receive(ctx, 1, 10*time.Second)
			if err != nil {
				return mallmq.Delivery{}, err
			}
			for _, d := range ds {
				if d.ValidationError != nil {
					return mallmq.Delivery{}, fmt.Errorf("invalid probe delivery needs caller durable isolation; no ACK: %w", d.ValidationError)
				}
				if d.Event.EventID == id {
					return d, nil
				}
				// Prior failed task1 attempts are owned diagnostic messages only.
				// Raw is written to stdout before ACK; this is not a durable store.
				if d.Event.EventType == "verify" && d.Event.SchemaVersion == 1 && strings.HasPrefix(d.Event.EventID, "task1-") && string(d.Event.Payload) == `{"private_probe":true}` {
					emit("prior_owned_probe_isolated", map[string]any{"raw": json.RawMessage(d.Raw)})
					if err := rx.Ack(ctx, d); err != nil {
						return mallmq.Delivery{}, err
					}
					continue
				}
				return mallmq.Delivery{}, errors.New("unexpected unowned probe message: stop without ACK")
			}
		}
	}
	n := event("normal")
	if err := normal.Publish(ctx, "mall_verify_task1_normal", n, time.Time{}); err != nil {
		return err
	}
	emit("normal_send", map[string]any{"broker_accepted": true, "event_id": n.EventID})
	first, err := receive(nr, n.EventID)
	if err != nil {
		return err
	}
	emit("normal_receive_without_ack", map[string]any{"event_id": first.Event.EventID})
	// Deliberately leave receipt unacknowledged. Broker invisible timeout must
	// expire; the same business identity must reappear with a fresh opaque receipt.
	redeliveryStart := time.Now()
	duplicate, err := receive(nr, n.EventID)
	if err != nil {
		return err
	}
	if duplicate.Receipt == first.Receipt {
		return errors.New("redelivery reused opaque receipt")
	}
	if err := nr.Ack(ctx, duplicate); err != nil {
		return err
	}
	emit("nonack_redelivery_ack", map[string]any{"event_id": duplicate.Event.EventID, "elapsed_ms": time.Since(redeliveryStart).Milliseconds(), "protocol_ack_validated": true})
	d := event("delay")
	sentAt := time.Now()
	deliverAt := sentAt.Add(2 * time.Second)
	if err := delayed.Publish(ctx, "mall_verify_task1_delay", d, deliverAt); err != nil {
		return err
	}
	delivery, err := receive(dr, d.EventID)
	if err != nil {
		return err
	}
	receivedAt := time.Now()
	if receivedAt.Before(deliverAt) {
		return errors.New("DELAY consumed before specified timestamp")
	}
	if err := dr.Ack(ctx, delivery); err != nil {
		return err
	}
	emit("delay_receive_ack", map[string]any{"event_id": delivery.Event.EventID, "requested_delay_ms": 2000, "actual_delay_ms": receivedAt.Sub(sentAt).Milliseconds(), "early": false, "protocol_ack_validated": true})
	emit("done", map[string]any{"normal": true, "delay": true, "nonack_redelivery": true, "single_broker_not_ha": true})
	return nil
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "mallmq-check:", err)
		os.Exit(1)
	}
}

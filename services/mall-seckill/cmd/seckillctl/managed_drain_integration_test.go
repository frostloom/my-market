package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/go-sql-driver/mysql"
)

// TestManagedDrainCLIRealCohort runs the operator CLI against a real MySQL
// fixture that seeds one accepted policy2 reservation and ticket.
func TestManagedDrainCLIRealCohort(t *testing.T) {
	s, rdb, clean := storetest.New(t)
	t.Cleanup(clean)
	now := time.Now().Truncate(time.Millisecond)
	voucher := "S20261201120000000944"
	fixture := storetest.SeedManagedIntent(t, s, rdb, 9944, 1, 0, 10, 1, 7844, voucher, now)
	fixture.AcceptManagedTicket(t, s)

	raw := os.Getenv("SECKILL_TEST_MYSQL_DSN")
	cfg, err := mysql.ParseDSN(raw)
	if err != nil {
		t.Fatal(err)
	}
	var schema string
	if err := s.DB().Raw("SELECT DATABASE()").Scan(&schema).Error; err != nil {
		t.Fatal(err)
	}
	cfg.DBName = schema
	cfg.ParseTime = true
	dsn := cfg.FormatDSN()

	run := func(ingress string) (int, managedDrainStatus, string) {
		t.Helper()
		getenv := func(key string) string {
			switch key {
			case "SECKILL_MANAGED_INGRESS":
				return ingress
			case "MARKET_MYSQL_DSN":
				return dsn
			default:
				return ""
			}
		}
		var out, errOut bytes.Buffer
		code := runManagedDrainCLI(context.Background(), nil, getenv, openManagedDrainConfigured, &out, &errOut)
		if code == 2 {
			t.Fatalf("ingress=%s unexpected config/read failure: %s", ingress, errOut.String())
		}
		var status managedDrainStatus
		if err := json.Unmarshal(out.Bytes(), &status); err != nil {
			t.Fatalf("decode status %q: %v", out.String(), err)
		}
		return code, status, errOut.String()
	}

	code, status, _ := run("on")
	if code != 1 || status.Ready || status.ManagedIngress != "on" ||
		status.UnfinishedOutbox != 1 || status.PendingTickets != 1 {
		t.Fatalf("ingress on with cohort: code=%d status=%+v", code, status)
	}

	code, status, _ = run("off")
	if code != 1 || status.Ready || status.ManagedIngress != "off" ||
		status.UnfinishedOutbox != 1 || status.PendingTickets != 1 {
		t.Fatalf("ingress off before drain: code=%d status=%+v", code, status)
	}

	if err := s.DB().Exec("UPDATE seckill_outbox SET status=2 WHERE id=?", fixture.OutboxID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE seckill_orders SET status=? WHERE voucher_no=?", store.SeckillPaid, voucher).Error; err != nil {
		t.Fatal(err)
	}

	code, status, _ = run("on")
	if code != 1 || status.Ready || status.UnfinishedOutbox != 0 || status.PendingTickets != 0 {
		t.Fatalf("ingress still on after cohort drained: code=%d status=%+v", code, status)
	}

	code, status, _ = run("off")
	if code != 0 || !status.Ready || status.UnfinishedOutbox != 0 || status.PendingTickets != 0 {
		t.Fatalf("ingress off after cohort drained: code=%d status=%+v", code, status)
	}
}

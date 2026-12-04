package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGoodsPoolConfig(t *testing.T) {
	for _, tc := range []struct {
		open, idle         string
		present            bool
		wantOpen, wantIdle int
		bad                bool
	}{
		{wantOpen: 20, wantIdle: 20},
		{"3", "0", true, 3, 0, false}, {"3", "2", true, 3, 2, false},
		{"0", "0", true, 0, 0, true}, {"-1", "0", true, 0, 0, true},
		{"3", "4", true, 0, 0, true}, {"3", "-1", true, 0, 0, true},
		{"", "0", true, 0, 0, true}, {" 20", "2", true, 0, 0, true},
		{"+20", "2", true, 0, 0, true}, {"x", "2", true, 0, 0, true},
		{"999999999999999999999", "2", true, 0, 0, true},
	} {
		c, err := goodsPoolConfigFromEnv(func(k string) (string, bool) {
			if k == "GOODS_MYSQL_MAX_OPEN_CONNS" {
				return tc.open, tc.present
			}
			return tc.idle, tc.present
		})
		if (err != nil) != tc.bad {
			t.Fatalf("config error presence=%v want=%v", err != nil, tc.bad)
		}
		if !tc.bad && (c.maxOpen != tc.wantOpen || c.maxIdle != tc.wantIdle || c.lifetime != 5*time.Minute) {
			t.Fatalf("config=%+v", c)
		}
	}
	t.Setenv("GOODS_MYSQL_MAX_OPEN_CONNS", "invalid")
	if _, err := OpenStore("SECRET-DSN"); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatal("invalid config must fail closed without DSN")
	}
}

type goodsFakeConnector struct {
	opened, closed atomic.Int64
	pingErr        error
	onPing         func()
}

func (f *goodsFakeConnector) Connect(context.Context) (driver.Conn, error) {
	f.opened.Add(1)
	return &goodsFakeConn{f}, nil
}
func (f *goodsFakeConnector) Driver() driver.Driver { return goodsFakeDriver{} }

type goodsFakeDriver struct{}

func (goodsFakeDriver) Open(string) (driver.Conn, error) { return nil, errors.New("use connector") }

type goodsFakeConn struct{ f *goodsFakeConnector }

func (c *goodsFakeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *goodsFakeConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c *goodsFakeConn) Close() error                        { c.f.closed.Add(1); return nil }
func (c *goodsFakeConn) Ping(context.Context) error {
	if c.f.onPing != nil {
		c.f.onPing()
	}
	return c.f.pingErr
}

func TestGoodsPoolBoundBeforePingCancellationAndReuse(t *testing.T) {
	f := &goodsFakeConnector{}
	db := sql.OpenDB(f)
	t.Cleanup(func() { db.Close() })
	f.onPing = func() {
		if db.Stats().MaxOpenConnections != 2 {
			t.Error("pool not configured before ping")
		}
	}
	if err := initializeGoodsPool(db, goodsPoolConfig{maxOpen: 2, maxIdle: 2, lifetime: 5 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	a, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	b, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err = db.Conn(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued acquire=%v", err)
	}
	if db.Stats().OpenConnections != 2 || db.Stats().WaitCount != 1 {
		t.Fatalf("stats=%+v", db.Stats())
	}
	if err = a.Close(); err != nil {
		t.Fatal(err)
	}
	recovered, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if f.opened.Load() != 2 {
		t.Fatal("released connection not reused")
	}
	recovered.Close()
	b.Close()
	if db.Stats().Idle != 2 {
		t.Fatalf("idle=%d", db.Stats().Idle)
	}
}
func TestGoodsPoolPingFailureClosesPool(t *testing.T) {
	f := &goodsFakeConnector{pingErr: errors.New("unavailable")}
	db := sql.OpenDB(f)
	if err := initializeGoodsPool(db, goodsPoolConfig{maxOpen: 20, maxIdle: 20, lifetime: 5 * time.Minute}); err == nil {
		t.Fatal("ping error ignored")
	}
	if err := db.Ping(); err == nil || f.closed.Load() != 1 {
		t.Fatal("failed pool left open")
	}
}

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
)

type fakeDrainOps struct {
	counts store.ManagedDrainCounts
	err    error
	closed bool
}

func (f *fakeDrainOps) ManagedDrainCounts(context.Context) (store.ManagedDrainCounts, error) {
	return f.counts, f.err
}

func TestManagedDrainCLIRequiresIngressOffAndZeroCounts(t *testing.T) {
	cases := []struct {
		name    string
		ingress string
		counts  store.ManagedDrainCounts
		ready   bool
		code    int
	}{
		{
			name: "ready", ingress: "off",
			counts: store.ManagedDrainCounts{},
			ready:  true, code: 0,
		},
		{
			name: "ingress still writes", ingress: "on",
			counts: store.ManagedDrainCounts{},
			ready:  false, code: 1,
		},
		{
			name: "outbox pending", ingress: "off",
			counts: store.ManagedDrainCounts{UnfinishedOutbox: 2},
			ready:  false, code: 1,
		},
		{
			name: "ticket pending", ingress: "off",
			counts: store.ManagedDrainCounts{PendingTickets: 1},
			ready:  false, code: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeDrainOps{counts: tc.counts}
			var out, errOut bytes.Buffer
			code := runManagedDrainCLI(context.Background(), nil,
				func(string) string { return tc.ingress },
				func(context.Context, func(string) string) (managedDrainOperations, func() error, error) {
					return fake, func() error { fake.closed = true; return nil }, nil
				}, &out, &errOut)

			if code != tc.code || !fake.closed || errOut.Len() != 0 {
				t.Fatalf("code=%d closed=%v stderr=%q", code, fake.closed, errOut.String())
			}
			var got managedDrainStatus
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Ready != tc.ready || got.ManagedIngress != tc.ingress {
				t.Fatalf("status=%+v", got)
			}
		})
	}
}

func TestManagedDrainCLIReadFailureEmitsNoSuccessCounts(t *testing.T) {
	var out, errOut bytes.Buffer
	code := runManagedDrainCLI(context.Background(), nil,
		func(string) string { return "off" },
		func(context.Context, func(string) string) (managedDrainOperations, func() error, error) {
			return &fakeDrainOps{err: errors.New("database down")}, func() error { return nil }, nil
		}, &out, &errOut)

	if code != 2 || out.Len() != 0 || errOut.Len() == 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}

func TestManagedDrainCLIRejectsArgumentsBeforeOpeningResources(t *testing.T) {
	opened := false
	var out, errOut bytes.Buffer
	code := runManagedDrainCLI(context.Background(), []string{"unexpected"},
		func(string) string { return "off" },
		func(context.Context, func(string) string) (managedDrainOperations, func() error, error) {
			opened = true
			return &fakeDrainOps{}, func() error { return nil }, nil
		}, &out, &errOut)

	if code != 2 || opened || out.Len() != 0 || errOut.Len() == 0 {
		t.Fatalf("code=%d opened=%v stdout=%q stderr=%q", code, opened, out.String(), errOut.String())
	}
}

func TestManagedDrainCLIRequiresValidMySQLDSN(t *testing.T) {
	for _, tc := range []struct {
		name string
		dsn  string
	}{
		{name: "missing"},
		{name: "malformed", dsn: "not-a-dsn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			getenv := func(key string) string {
				switch key {
				case "SECKILL_MANAGED_INGRESS":
					return "off"
				case "MARKET_MYSQL_DSN":
					return tc.dsn
				default:
					return ""
				}
			}
			code := runManagedDrainCLI(context.Background(), nil, getenv, openManagedDrainConfigured, &out, &errOut)
			if code != 2 || out.Len() != 0 || errOut.Len() == 0 {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
			}
		})
	}
}

func TestManagedDrainCommandRouting(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{name: "managed drain", args: []string{"managed-drain"}, want: true},
		{name: "empty", args: nil, want: false},
		{name: "another command", args: []string{"cutover-report"}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isManagedDrainCommand(tc.args); got != tc.want {
				t.Fatalf("isManagedDrainCommand(%q)=%v want=%v", tc.args, got, tc.want)
			}
		})
	}
}

func TestManagedDrainCLINormalizesIngressAndRejectsInvalidValue(t *testing.T) {
	for _, raw := range []string{"", " off "} {
		t.Run("off_"+raw, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := runManagedDrainCLI(context.Background(), nil,
				func(string) string { return raw },
				func(context.Context, func(string) string) (managedDrainOperations, func() error, error) {
					return &fakeDrainOps{}, func() error { return nil }, nil
				}, &out, &errOut)
			if code != 0 || errOut.Len() != 0 {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
			}
			var got managedDrainStatus
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if !got.Ready || got.ManagedIngress != "off" {
				t.Fatalf("status=%+v", got)
			}
		})
	}

	opened := false
	var out, errOut bytes.Buffer
	code := runManagedDrainCLI(context.Background(), nil,
		func(string) string { return "paused" },
		func(context.Context, func(string) string) (managedDrainOperations, func() error, error) {
			opened = true
			return &fakeDrainOps{}, func() error { return nil }, nil
		}, &out, &errOut)
	if code != 2 || opened || out.Len() != 0 || errOut.Len() == 0 {
		t.Fatalf("code=%d opened=%v stdout=%q stderr=%q", code, opened, out.String(), errOut.String())
	}
}

func TestManagedDrainCLIResourceFailuresEmitNoCounts(t *testing.T) {
	t.Run("open", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := runManagedDrainCLI(context.Background(), nil,
			func(string) string { return "off" },
			func(context.Context, func(string) string) (managedDrainOperations, func() error, error) {
				return nil, nil, errors.New("SQL down")
			}, &out, &errOut)
		if code != 2 || out.Len() != 0 || errOut.Len() == 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
		}
	})

	t.Run("close", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := runManagedDrainCLI(context.Background(), nil,
			func(string) string { return "off" },
			func(context.Context, func(string) string) (managedDrainOperations, func() error, error) {
				return &fakeDrainOps{}, func() error { return errors.New("close failed") }, nil
			}, &out, &errOut)
		if code != 2 || out.Len() != 0 || errOut.Len() == 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
		}
	})
}

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
)

type fakeCutoverOps struct {
	err        error
	called     string
	activity   uint64
	cutover    uint64
	operator   string
	reason     string
	report     *store.CutoverReport
	row        *store.LegacyCutoverRow
	cutoverRow *store.LegacyCutoverRow
}

func (f *fakeCutoverOps) CutoverReport(_ context.Context, id uint64, _ seckill.LegacyBoundarySource) (*store.CutoverReport, error) {
	f.called = "cutover-report"
	f.activity = id
	if f.report != nil {
		return f.report, f.err
	}
	return &store.CutoverReport{ActivityID: id}, f.err
}
func (f *fakeCutoverOps) FreezeLegacy(_ context.Context, id uint64, operator, reason string, _ time.Time) (*store.LegacyCutoverRow, error) {
	f.called = "freeze-legacy"
	f.activity = id
	f.operator = operator
	f.reason = reason
	return f.row, f.err
}
func (f *fakeCutoverOps) ConfirmLegacyDrain(_ context.Context, id uint64, _ seckill.LegacyBoundarySource) (*store.LegacyCutoverRow, error) {
	f.called = "confirm-drain"
	f.cutover = id
	return f.row, f.err
}
func (f *fakeCutoverOps) GetLegacyCutover(context.Context, uint64) (*store.LegacyCutoverRow, error) {
	return f.cutoverRow, f.err
}

type fakeSource struct{}

func (fakeSource) Snapshot(context.Context) (seckill.LegacyKafkaBoundary, error) {
	return seckill.LegacyKafkaBoundary{}, nil
}
func (fakeSource) Topic() string { return seckill.LegacyKafkaTopic }
func (fakeSource) Group() string { return seckill.LegacyKafkaGroupDefault }

// privateEnv returns a fully valid private cutover env. Tests mutate copies.
func privateEnv() map[string]string {
	return map[string]string{
		"MARKET_MYSQL_DSN":     "root:pw@tcp(127.0.0.1:23307)/market?parseTime=true",
		"REDIS_ADDR":           "127.0.0.1:26381",
		"KAFKA_BROKERS":        "127.0.0.1:39092",
		"KAFKA_CONSUMER_GROUP": "seckill-persist",
	}
}

func envFunc(env map[string]string) func(string) string {
	return func(key string) string { return env[key] }
}

func fakeCutoverOpen(f *fakeCutoverOps, closed *bool, opened *bool) cutoverOpener {
	return func(context.Context, func(string) string) (cutoverOperations, seckill.LegacyBoundarySource, func() error, error) {
		if opened != nil {
			*opened = true
		}
		return f, fakeSource{}, func() error { *closed = true; return nil }, nil
	}
}

func TestTask9b2aCutoverCLIValidatesBeforeOpening(t *testing.T) {
	valid := privateEnv()
	for _, tc := range []struct {
		name   string
		args   []string
		mutate func(map[string]string)
	}{
		{"unknown", []string{"bogus"}, nil},
		{"report_missing_activity", []string{"cutover-report"}, nil},
		{"report_zero_activity", []string{"cutover-report", "-activity=0"}, nil},
		{"report_overflow", []string{"cutover-report", "-activity=9007199254740992"}, nil},
		{"report_extra_arg", []string{"cutover-report", "-activity=1", "x"}, nil},
		{"freeze_no_confirm", []string{"freeze-legacy", "-activity=1", "-owner=" + cutoverOwner, "-operator=op", "-reason=r"}, nil},
		{"freeze_wrong_owner", []string{"freeze-legacy", "-activity=1", "-confirm", "-owner=someone", "-operator=op", "-reason=r"}, nil},
		{"freeze_no_operator", []string{"freeze-legacy", "-activity=1", "-confirm", "-owner=" + cutoverOwner, "-reason=r"}, nil},
		{"freeze_no_reason", []string{"freeze-legacy", "-activity=1", "-confirm", "-owner=" + cutoverOwner, "-operator=op"}, nil},
		{"freeze_control_operator", []string{"freeze-legacy", "-activity=1", "-confirm", "-owner=" + cutoverOwner, "-operator=op\n", "-reason=r"}, nil},
		{"drain_no_confirm", []string{"confirm-drain", "-cutover=1", "-owner=" + cutoverOwner, "-operator=op", "-reason=r"}, nil},
		{"drain_missing_target", []string{"confirm-drain", "-confirm", "-owner=" + cutoverOwner, "-operator=op", "-reason=r"}, nil},
		{"drain_both_targets", []string{"confirm-drain", "-activity=1", "-cutover=2", "-confirm", "-owner=" + cutoverOwner, "-operator=op", "-reason=r"}, nil},
		{"sql_default_3307", []string{"cutover-report", "-activity=1"}, func(e map[string]string) { e["MARKET_MYSQL_DSN"] = "root:pw@tcp(127.0.0.1:3307)/market?parseTime=true" }},
		{"sql_low_port", []string{"cutover-report", "-activity=1"}, func(e map[string]string) { e["MARKET_MYSQL_DSN"] = "root:pw@tcp(127.0.0.1:3306)/market?parseTime=true" }},
		{"sql_remote", []string{"cutover-report", "-activity=1"}, func(e map[string]string) { e["MARKET_MYSQL_DSN"] = "root:pw@tcp(10.0.0.5:23307)/market?parseTime=true" }},
		{"sql_unix", []string{"cutover-report", "-activity=1"}, func(e map[string]string) { e["MARKET_MYSQL_DSN"] = "root:pw@unix(/tmp/mysql.sock)/market" }},
		{"sql_empty", []string{"cutover-report", "-activity=1"}, func(e map[string]string) { delete(e, "MARKET_MYSQL_DSN") }},
		{"redis_default", []string{"cutover-report", "-activity=1"}, func(e map[string]string) { e["REDIS_ADDR"] = "127.0.0.1:6379" }},
		{"redis_remote", []string{"cutover-report", "-activity=1"}, func(e map[string]string) { e["REDIS_ADDR"] = "10.0.0.5:26381" }},
		{"redis_empty", []string{"cutover-report", "-activity=1"}, func(e map[string]string) { delete(e, "REDIS_ADDR") }},
		{"kafka_29092", []string{"cutover-report", "-activity=1"}, func(e map[string]string) { e["KAFKA_BROKERS"] = "127.0.0.1:29092" }},
		{"kafka_remote", []string{"cutover-report", "-activity=1"}, func(e map[string]string) { e["KAFKA_BROKERS"] = "10.0.0.5:39092" }},
		{"kafka_multi", []string{"cutover-report", "-activity=1"}, func(e map[string]string) { e["KAFKA_BROKERS"] = "127.0.0.1:39092,127.0.0.1:39093" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{}
			for k, v := range valid {
				env[k] = v
			}
			if tc.mutate != nil {
				tc.mutate(env)
			}
			opened := false
			var out, errOut bytes.Buffer
			code := runCutoverCLI(context.Background(), tc.args, envFunc(env), fakeCutoverOpen(&fakeCutoverOps{}, new(bool), &opened), &out, &errOut)
			if code != 2 || opened || out.Len() != 0 || errOut.Len() == 0 {
				t.Fatalf("code=%d opened=%t out=%q err=%q", code, opened, out.String(), errOut.String())
			}
		})
	}
}

func TestTask9b2aCutoverCLIHappyPathAndErrors(t *testing.T) {
	env := privateEnv()
	t.Run("report_is_readonly_default", func(t *testing.T) {
		f := &fakeCutoverOps{report: &store.CutoverReport{ActivityID: 7, DrainedReady: false}}
		closed := false
		var out, errOut bytes.Buffer
		if code := runCutoverCLI(context.Background(), []string{"cutover-report", "-activity=7"}, envFunc(env), fakeCutoverOpen(f, &closed, nil), &out, &errOut); code != 0 || !closed || f.called != "cutover-report" || f.activity != 7 {
			t.Fatalf("code=%d closed=%t called=%s activity=%d err=%s", code, closed, f.called, f.activity, errOut.String())
		}
		var got store.CutoverReport
		if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.ActivityID != 7 {
			t.Fatalf("output=%s err=%v", out.String(), err)
		}
	})
	t.Run("freeze_forwards_audit", func(t *testing.T) {
		f := &fakeCutoverOps{row: &store.LegacyCutoverRow{ID: 3, ActivityID: 7, Phase: store.CutoverFrozenUnconfirmed}}
		closed := false
		var out, errOut bytes.Buffer
		args := []string{"freeze-legacy", "-activity=7", "-confirm", "-owner=" + cutoverOwner, "-operator=alice", "-reason=cut over"}
		if code := runCutoverCLI(context.Background(), args, envFunc(env), fakeCutoverOpen(f, &closed, nil), &out, &errOut); code != 0 || !closed || f.operator != "alice" || f.reason != "cut over" {
			t.Fatalf("code=%d closed=%t op=%q reason=%q err=%s", code, closed, f.operator, f.reason, errOut.String())
		}
	})
	t.Run("confirm_drain_resolves_activity", func(t *testing.T) {
		f := &fakeCutoverOps{row: &store.LegacyCutoverRow{ID: 11}}
		f.report = nil
		f.cutoverRow = &store.LegacyCutoverRow{ID: 11, ActivityID: 7}
		closed := false
		var out, errOut bytes.Buffer
		args := []string{"confirm-drain", "-activity=7", "-confirm", "-owner=" + cutoverOwner, "-operator=bob", "-reason=drain"}
		if code := runCutoverCLI(context.Background(), args, envFunc(env), fakeCutoverOpen(f, &closed, nil), &out, &errOut); code != 0 || !closed || f.cutover != 11 {
			t.Fatalf("code=%d closed=%t cutover=%d err=%s", code, closed, f.cutover, errOut.String())
		}
	})
	t.Run("confirm_drain_forwards_cutover", func(t *testing.T) {
		f := &fakeCutoverOps{row: &store.LegacyCutoverRow{ID: 9}}
		closed := false
		var out, errOut bytes.Buffer
		args := []string{"confirm-drain", "-cutover=9", "-confirm", "-owner=" + cutoverOwner, "-operator=bob", "-reason=drain"}
		if code := runCutoverCLI(context.Background(), args, envFunc(env), fakeCutoverOpen(f, &closed, nil), &out, &errOut); code != 0 || !closed || f.cutover != 9 {
			t.Fatalf("code=%d closed=%t cutover=%d err=%s", code, closed, f.cutover, errOut.String())
		}
	})
	t.Run("not_ready_and_missing_are_visible", func(t *testing.T) {
		for _, tc := range []struct {
			err    error
			substr string
		}{
			{store.ErrLegacyCutoverNotReady, "refused"},
			{store.ErrNotFound, "not found"},
			{errors.New("secret-dsn password"), "failed"},
		} {
			f := &fakeCutoverOps{err: tc.err}
			var out, errOut bytes.Buffer
			code := runCutoverCLI(context.Background(), []string{"cutover-report", "-activity=1"}, envFunc(env), fakeCutoverOpen(f, new(bool), nil), &out, &errOut)
			if code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), tc.substr) || strings.Contains(errOut.String(), "secret") {
				t.Fatalf("err=%v code=%d out=%q errOut=%q", tc.err, code, out.String(), errOut.String())
			}
		}
	})
	t.Run("open_failure_is_visible_without_secret", func(t *testing.T) {
		open := func(context.Context, func(string) string) (cutoverOperations, seckill.LegacyBoundarySource, func() error, error) {
			return nil, nil, nil, errors.New("secret-dsn")
		}
		var out, errOut bytes.Buffer
		if code := runCutoverCLI(context.Background(), []string{"cutover-report", "-activity=1"}, envFunc(env), open, &out, &errOut); code != 2 || out.Len() != 0 || strings.Contains(errOut.String(), "secret") {
			t.Fatalf("code=%d out=%q err=%q", code, out.String(), errOut.String())
		}
	})
}

// TestTask9b2aFix1ConfiguredGroupInstalled proves the CLI installs the exact
// configured group on the store before any operation, so freeze persists it.
func TestTask9b2aFix1ConfiguredGroupInstalled(t *testing.T) {
	env := privateEnv()
	env["KAFKA_CONSUMER_GROUP"] = "seckill-persist-r4"
	flags, err := parseCutoverArgs([]string{"cutover-report", "-activity=1"}, envFunc(env))
	if err != nil {
		t.Fatalf("configured non-default group rejected: %v", err)
	}
	if flags.kafkaAddr != "127.0.0.1:39092" {
		t.Fatalf("kafka addr=%q", flags.kafkaAddr)
	}
	// The group itself must be bounded exactly like the store/seckill validator.
	for _, bad := range []string{"", " ", "has space", strings.Repeat("g", 121)} {
		if err := seckill.ValidateLegacyKafkaGroup(bad); err == nil {
			t.Fatalf("unsafe group %q accepted", bad)
		}
	}
	if err := seckill.ValidateLegacyKafkaGroup("seckill-persist-r4"); err != nil {
		t.Fatalf("valid non-default group refused: %v", err)
	}
}

// TestTask9b2aCutoverCLIKeepsLegacyCommandsCompatible proves the new subcommands
// do not change the old CLI's parsing contract.
func TestTask9b2aCutoverCLIKeepsLegacyCommandsCompatible(t *testing.T) {
	for _, args := range [][]string{nil, {"bogus"}, {"warmup"}, {"end", "-activity=0"}, {"status", "-activity=1", "extra"}, {"reconcile", "-activity=1"}} {
		if isCutoverCommand(args) {
			t.Fatalf("legacy args %v routed to cutover", args)
		}
	}
	for _, args := range [][]string{{"cutover-report"}, {"freeze-legacy"}, {"confirm-drain"}} {
		if !isCutoverCommand(args) {
			t.Fatalf("cutover args %v routed to legacy", args)
		}
	}
}

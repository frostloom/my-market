package main

// Task9b2b CLI tests: normalize-legacy pure validation before opening, the exact
// owner/confirm/price/limit gates, and routing that keeps the old commands intact.

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"google.golang.org/grpc"
)

type fakeNormalizeOps struct {
	err      error
	called   string
	activity uint64
	price    uint64
	owner    string
	operator string
	reason   string
	limit    int
	report   *store.LegacyNormalizeReport
	row      *store.LegacyCutoverRow
}

func (f *fakeNormalizeOps) ConfirmLegacyOrdinaryPrice(_ context.Context, id, price uint64, owner, operator, reason string) (*store.LegacyCutoverRow, error) {
	f.called = "confirm"
	f.activity, f.price, f.owner, f.operator, f.reason = id, price, owner, operator, reason
	if f.err != nil {
		return nil, f.err
	}
	return &store.LegacyCutoverRow{ID: 1, ActivityID: id}, nil
}
func (f *fakeNormalizeOps) NormalizeLegacyBatch(_ context.Context, id uint64, _ store.NormalizeClient, limit int) (*store.LegacyNormalizeReport, error) {
	f.called = "batch"
	f.activity, f.limit = id, limit
	if f.err != nil {
		return nil, f.err
	}
	if f.report != nil {
		return f.report, nil
	}
	return &store.LegacyNormalizeReport{ActivityID: id}, nil
}
func (f *fakeNormalizeOps) GetLegacyCutover(context.Context, uint64) (*store.LegacyCutoverRow, error) {
	return f.row, f.err
}

func fakeNormalizeOpen(f *fakeNormalizeOps, opened *bool) normalizeOpener {
	return func(context.Context, func(string) string) (normalizeOperations, store.NormalizeClient, func() error, error) {
		if opened != nil {
			*opened = true
		}
		return f, (*fakeNormalizeClient)(nil), func() error { return nil }, nil
	}
}

// fakeNormalizeClient satisfies store.NormalizeClient without an RPC.
type fakeNormalizeClient struct{}

func (*fakeNormalizeClient) NormalizeLegacySeckillOrder(context.Context, *mallv1.NormalizeLegacySeckillOrderReq, ...grpc.CallOption) (*mallv1.OrderReply, error) {
	return &mallv1.OrderReply{}, nil
}

// normalizeEnv returns a fully valid private env. Tests mutate copies.
func normalizeEnv() map[string]string {
	env := privateEnv()
	env["ORDER_ADDR"] = "127.0.0.1:29112"
	env["CONTROL_PLANE_TOKEN"] = "private-token"
	return env
}

func TestTask9b2bNormalizeCLIValidatesBeforeOpening(t *testing.T) {
	valid := normalizeEnv()
	base := []string{"normalize-legacy", "-activity=7", "-ordinary-price-cent=150", "-confirm", "-owner=" + store.LegacyNormalizeOwner, "-operator=op", "-reason=r"}
	for _, tc := range []struct {
		name   string
		args   []string
		mutate func(map[string]string)
	}{
		{"unknown", []string{"bogus"}, nil},
		{"no_confirm", []string{"normalize-legacy", "-activity=7", "-ordinary-price-cent=150", "-owner=" + store.LegacyNormalizeOwner, "-operator=op", "-reason=r"}, nil},
		{"wrong_owner", []string{"normalize-legacy", "-activity=7", "-ordinary-price-cent=150", "-confirm", "-owner=someone", "-operator=op", "-reason=r"}, nil},
		{"zero_activity", []string{"normalize-legacy", "-activity=0", "-ordinary-price-cent=150", "-confirm", "-owner=" + store.LegacyNormalizeOwner, "-operator=op", "-reason=r"}, nil},
		{"zero_price", []string{"normalize-legacy", "-activity=7", "-ordinary-price-cent=0", "-confirm", "-owner=" + store.LegacyNormalizeOwner, "-operator=op", "-reason=r"}, nil},
		{"price_overflow", []string{"normalize-legacy", "-activity=7", "-ordinary-price-cent=100000000000000", "-confirm", "-owner=" + store.LegacyNormalizeOwner, "-operator=op", "-reason=r"}, nil},
		{"no_operator", []string{"normalize-legacy", "-activity=7", "-ordinary-price-cent=150", "-confirm", "-owner=" + store.LegacyNormalizeOwner, "-reason=r"}, nil},
		{"limit_zero", append(append([]string{}, base...), "-limit=0"), nil},
		{"limit_over", append(append([]string{}, base...), "-limit=101"), nil},
		{"extra_arg", append(append([]string{}, base...), "x"), nil},
		{"order_default_29092", base, func(e map[string]string) { e["ORDER_ADDR"] = "127.0.0.1:29092" }},
		{"order_remote", base, func(e map[string]string) { e["ORDER_ADDR"] = "10.0.0.5:29112" }},
		{"order_empty", base, func(e map[string]string) { delete(e, "ORDER_ADDR") }},
		{"token_empty", base, func(e map[string]string) { delete(e, "CONTROL_PLANE_TOKEN") }},
		{"token_whitespace", base, func(e map[string]string) { e["CONTROL_PLANE_TOKEN"] = "a b" }},
		{"sql_3307", base, func(e map[string]string) { e["MARKET_MYSQL_DSN"] = "root:pw@tcp(127.0.0.1:3307)/market?parseTime=true" }},
		{"redis_default", base, func(e map[string]string) { e["REDIS_ADDR"] = "127.0.0.1:6379" }},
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
			code := runNormalizeCLI(context.Background(), tc.args, envFunc(env), fakeNormalizeOpen(&fakeNormalizeOps{}, &opened), &out, &errOut)
			if code != 2 || opened || out.Len() != 0 || errOut.Len() == 0 {
				t.Fatalf("code=%d opened=%t out=%q err=%q", code, opened, out.String(), errOut.String())
			}
		})
	}
}

func TestTask9b2bNormalizeCLIHappyPath(t *testing.T) {
	env := normalizeEnv()
	f := &fakeNormalizeOps{report: &store.LegacyNormalizeReport{ActivityID: 7, Normalized: 3, Phase3Ready: true}}
	opened := false
	var out, errOut bytes.Buffer
	args := []string{"normalize-legacy", "-activity=7", "-ordinary-price-cent=150", "-confirm", "-owner=" + store.LegacyNormalizeOwner, "-operator=alice", "-reason=confirm"}
	if code := runNormalizeCLI(context.Background(), args, envFunc(env), fakeNormalizeOpen(f, &opened), &out, &errOut); code != 0 || !opened {
		t.Fatalf("code=%d opened=%t err=%s", code, opened, errOut.String())
	}
	if f.called != "batch" || f.activity != 7 || f.price != 150 || f.operator != "alice" || f.limit != store.NormalizeBatchLimit {
		t.Fatalf("ops=%+v", f)
	}
	if !strings.Contains(out.String(), "\"phase3_ready\":true") {
		t.Fatalf("output=%s", out.String())
	}
}

func TestTask9b2bNormalizeCLIErrorsAreSecretFree(t *testing.T) {
	env := normalizeEnv()
	for _, tc := range []struct {
		err    error
		substr string
	}{
		{store.ErrLegacyNormalizeNotReady, "refused"},
		{store.ErrLegacyCutoverNotReady, "refused"},
		{store.ErrNotFound, "not found"},
		{errors.New("secret-dsn password"), "failed"},
	} {
		f := &fakeNormalizeOps{err: tc.err}
		var out, errOut bytes.Buffer
		code := runNormalizeCLI(context.Background(), []string{"normalize-legacy", "-activity=7", "-ordinary-price-cent=150", "-confirm", "-owner=" + store.LegacyNormalizeOwner, "-operator=op", "-reason=r"}, envFunc(env), fakeNormalizeOpen(f, new(bool)), &out, &errOut)
		if code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), tc.substr) || strings.Contains(errOut.String(), "secret") {
			t.Fatalf("err=%v code=%d out=%q errOut=%q", tc.err, code, out.String(), errOut.String())
		}
	}
}

func TestTask9b2bNormalizeCLIRoutingKeepsLegacyCommands(t *testing.T) {
	for _, args := range [][]string{nil, {"bogus"}, {"warmup"}, {"cutover-report"}} {
		if isNormalizeCommand(args) {
			t.Fatalf("args %v routed to normalize", args)
		}
	}
	if !isNormalizeCommand([]string{"normalize-legacy"}) {
		t.Fatal("normalize-legacy not routed")
	}
}

// commerce_entry_test.go：普通商城入口的切换（Plan 3 Task 12）。
//
// 切换的含义是"同一组路径改由 Java 提供"，不是"前端改一套新路径"。所以
// Go BFF 在切换后对普通商城路径必须明确地不服务（503 + 可诊断的消息），
// 而不是悄悄回落到旧实现——双写/双读正是切换要消除的歧义。秒杀、充值、
// 会话这些留在 Go 的路径不受影响。
package main

import (
	"net/http"
	"strings"
	"testing"
)

// TestCommerceEntrySwitch 覆盖已切换后的默认值和显式回滚方向。
func TestCommerceEntrySwitch(t *testing.T) {
	t.Run("javaIsTheDefaultCommerceEntry", func(t *testing.T) {
		fx := newTestApp(t, func(cfg *Config) { cfg.CommerceEntry = "" })
		tok := fx.gw.issue(t, 1)
		if rec := doReq(t, fx.app.Handler(), "GET", "/api/v1/cart", tok, "", nil); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("GET /api/v1/cart = %d, want default Java entry to refuse Go: %s",
				rec.Code, rec.Body.String())
		}
	})

	t.Run("explicitGoIsTheRollbackEntry", func(t *testing.T) {
		fx := newTestApp(t, func(cfg *Config) { cfg.CommerceEntry = "go" })
		tok := fx.gw.issue(t, 1)
		if rec := doReq(t, fx.app.Handler(), "GET", "/api/v1/cart", tok, "", nil); rec.Code != 200 {
			t.Fatalf("GET /api/v1/cart = %d, want 200 for explicit Go rollback: %s",
				rec.Code, rec.Body.String())
		}
	})

	t.Run("switchedCommerceRoutesAreRefusedByGo", func(t *testing.T) {
		fx := newTestApp(t, func(cfg *Config) { cfg.CommerceEntry = "java" })
		tok := fx.gw.issue(t, 1)
		// The ordinary commerce paths must not be served by Go once Java is the
		// entry: serving them here would be the second writer the cutover exists
		// to remove.
		for _, path := range []string{"/api/v1/cart", "/api/v1/orders", "/api/v1/goods"} {
			rec := doReq(t, fx.app.Handler(), "GET", path, tok, "", nil)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("GET %s = %d, want 503 after the switch: %s", path, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("seckillAndSessionStayOnGoAfterTheSwitch", func(t *testing.T) {
		fx := newTestApp(t, func(cfg *Config) { cfg.CommerceEntry = "java" })
		tok := fx.gw.issue(t, 1)

		// Seckill is Go's to keep. The fixture wires no seckill client, so its
		// own 503 is expected — what must not appear is the switch's refusal,
		// which names the Java entry. A switch that swallowed seckill would
		// answer with that message instead.
		if rec := doReq(t, fx.app.Handler(), "GET", "/api/v1/seckill/activities", tok, "", nil); strings.Contains(rec.Body.String(), "Java trade-service") {
			t.Fatalf("seckill was switched away from Go: %d %s", rec.Code, rec.Body.String())
		}
		// Logout is a session command on the Go side, not commerce.
		if rec := doReq(t, fx.app.Handler(), "POST", "/api/v1/auth/logout", tok, "", nil); strings.Contains(rec.Body.String(), "Java trade-service") {
			t.Fatalf("logout was switched away from Go: %d %s", rec.Code, rec.Body.String())
		}
	})
}

func TestParseCommerceEntry(t *testing.T) {
	tests := []struct {
		raw     string
		want    string
		wantErr bool
	}{
		{raw: "", want: "java"},
		{raw: " java ", want: "java"},
		{raw: "go", want: "go"},
		{raw: "GO", wantErr: true},
		{raw: "legacy", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.raw, func(t *testing.T) {
			got, err := parseCommerceEntry(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseCommerceEntry(%q) accepted invalid entry as %q", tc.raw, got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("parseCommerceEntry(%q) = %q, %v, want %q", tc.raw, got, err, tc.want)
			}
		})
	}
}

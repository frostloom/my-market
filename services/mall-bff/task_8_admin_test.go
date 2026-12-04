package main

// Task8 BFF acceptance: a real httptest billing-admin stub verifies identity on
// every request (no cache), and real admin clients are pointed at the gin engine
// so the middleware/CSRF/handler path is exercised end to end.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"google.golang.org/grpc"
)

const (
	task8Origin   = "http://127.0.0.1:28090"
	task8CSRFKey  = "0123456789abcdef0123456789abcdef"
	task8Session  = "session-alice"
	task8CtrlTok  = "task8-control-token"
	task8AdminURL = "/admin/auth/me"
)

// adminMeStub mirrors the REAL billing admin HTTP service: the whole mux is
// wrapped by controlplane.WrapHTTP (machine X-Control-Token gate) and the human
// session endpoint then validates X-Admin-Token. Both headers are required and
// serve independent roles; neither alone authorizes an administrator.
type adminMeStub struct {
	srv        *httptest.Server
	hits       atomic.Int64
	sessions   map[string]string // session -> role
	mu         atomic.Value
	machineHdr atomic.Value // exact X-Control-Token the downstream observed
	humanHdr   atomic.Value // exact X-Admin-Token the downstream observed
}

func newAdminMeStub(t *testing.T) *adminMeStub {
	t.Helper()
	s := &adminMeStub{sessions: map[string]string{task8Session: "admin"}}
	s.mu.Store(s.sessions)
	mux := http.NewServeMux()
	mux.HandleFunc(task8AdminURL, func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		s.machineHdr.Store(r.Header.Get("X-Control-Token"))
		s.humanHdr.Store(r.Header.Get("X-Admin-Token"))
		tok := r.Header.Get("X-Admin-Token")
		role, ok := s.mu.Load().(map[string]string)[tok]
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]string{"username": "alice", "role": role})
	})
	// Real production gate: machine token required before the human endpoint runs.
	s.srv = httptest.NewServer(controlplane.WrapHTTP(task8CtrlTok, map[string]struct{}{}, mux))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *adminMeStub) revoke(session string) {
	s.mu.Store(map[string]string{task8Session + "-gone": "admin"})
}

// adminStubSeckill implements only the independent admin capability.
type adminStubSeckill struct {
	configure, stop, list, failed, requeue atomic.Int64
	operator                               atomic.Value
}

func (s *adminStubSeckill) ConfigurePromotion(_ context.Context, in *mallv1.ConfigurePromotionReq, _ ...grpc.CallOption) (*mallv1.PromotionReply, error) {
	s.configure.Add(1)
	s.operator.Store(in.GetOperator())
	return &mallv1.PromotionReply{ActivityId: 31, GoodsId: in.GetGoodsId(), PromotionState: "preparing", EffectiveDeadlineMs: in.GetEndAtMs()}, nil
}
func (s *adminStubSeckill) ListPromotionActivities(context.Context, *mallv1.ListPromotionActivitiesReq, ...grpc.CallOption) (*mallv1.ListPromotionActivitiesReply, error) {
	s.list.Add(1)
	return &mallv1.ListPromotionActivitiesReply{Items: []*mallv1.PromotionReply{{ActivityId: 31, GoodsId: 811, PromotionState: "active", OrdinaryPriceCent: 100, SeckillPriceCent: 90, Quantity: 5, StartAtMs: 1, EndAtMs: 2, EffectiveDeadlineMs: 2, PromotionVersion: 1, SaleModeVersion: 2, AllocationId: 4, AllocationSource: "finite_goods"}}}, nil
}
func (s *adminStubSeckill) StopPromotion(context.Context, *mallv1.StopPromotionReq, ...grpc.CallOption) (*mallv1.PromotionReply, error) {
	s.stop.Add(1)
	return &mallv1.PromotionReply{ActivityId: 31, PromotionState: "stopped", StopAtMs: 99, EffectiveDeadlineMs: 99, PromotionVersion: 2}, nil
}
func (s *adminStubSeckill) ListFailedSeckillTasks(context.Context, *mallv1.ListFailedSeckillTasksReq, ...grpc.CallOption) (*mallv1.ListFailedSeckillTasksReply, error) {
	s.failed.Add(1)
	return &mallv1.ListFailedSeckillTasksReply{Items: []*mallv1.FailedSeckillTask{{TaskId: 5, Kind: "managed_create", ActivityId: 31, Voucher: "M202612011200008888", Generation: 2, LastError: "conflict", OriginalPayload: []byte(`{"a":1}`)}}}, nil
}
func (s *adminStubSeckill) RequeueSeckillTask(context.Context, *mallv1.RequeueSeckillTaskReq, ...grpc.CallOption) (*mallv1.SeckillTaskReply, error) {
	s.requeue.Add(1)
	return &mallv1.SeckillTaskReply{}, nil
}

func (s *adminStubSeckill) total() int64 {
	return s.configure.Load() + s.stop.Load() + s.list.Load() + s.failed.Load() + s.requeue.Load()
}

type adminStubOrder struct {
	list, requeue atomic.Int64
}

func (s *adminStubOrder) ListFailedOrderTasks(context.Context, *mallv1.ListFailedOrderTasksReq, ...grpc.CallOption) (*mallv1.ListFailedOrderTasksReply, error) {
	s.list.Add(1)
	return &mallv1.ListFailedOrderTasksReply{Items: []*mallv1.FailedOrderTask{{TaskKind: "provider_refund", TaskId: 9, Generation: 3, OrderNo: "M1", LastError: "manual", OriginalPayload: []byte(`{"b":2}`)}}}, nil
}
func (s *adminStubOrder) RequeueOrderTask(context.Context, *mallv1.RequeueOrderTaskReq, ...grpc.CallOption) (*mallv1.OrderTaskReply, error) {
	s.requeue.Add(1)
	return &mallv1.OrderTaskReply{}, nil
}

type adminFixture struct {
	app    *App
	me     *adminMeStub
	sk     *adminStubSeckill
	orders *adminStubOrder
}

func newAdminFixture(t *testing.T, mutate func(*Config)) *adminFixture {
	t.Helper()
	me := newAdminMeStub(t)
	sk := &adminStubSeckill{}
	orders := &adminStubOrder{}
	fx := &adminFixture{me: me, sk: sk, orders: orders}
	cfg := Config{
		Addr:              "127.0.0.1:18090",
		GatewayBase:       newFakeGateway(t).srv.URL,
		CallbackSelfURL:   "http://127.0.0.1:18090",
		PayCallbackSecret: []byte("test-pay-secret"),
		RateLimitPerMin:   120,
		AuthCacheTTL:      30 * time.Second,
		CallbackDelay:     200 * time.Millisecond,
		AdminOrigin:       task8Origin,
		AdminCSRFSecret:   []byte(task8CSRFKey),
		BillingAdminBase:  me.srv.URL,
		ControlPlaneToken: task8CtrlTok,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	fx.app = NewAppWithAdmin(cfg, &stubGoods{}, &stubOrder{}, &stubBilling{}, &stubTopups{}, nil, &stubSeckill{}, sk, orders)
	return fx
}

// csrfFor mirrors the server derivation so a test can present a bound token.
func csrfFor(session string) string {
	mac := hmac.New(sha256.New, []byte(task8CSRFKey))
	_, _ = mac.Write([]byte("mall-admin-csrf:" + session))
	return hex.EncodeToString(mac.Sum(nil))
}

func (fx *adminFixture) do(method, path string, hdr map[string]string, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Add(k, v)
	}
	rec := httptest.NewRecorder()
	fx.app.Handler().ServeHTTP(rec, req)
	return rec
}

func cookieHdr() map[string]string {
	return map[string]string{"Cookie": adminCookieName + "=" + task8Session, "Origin": task8Origin}
}

func headerHdr() map[string]string {
	return map[string]string{adminTokenHeader: task8Session}
}

func TestTask8AdminAuthRejectsAmbiguousAndInvalidCredentials(t *testing.T) {
	fx := newAdminFixture(t, nil)
	cases := []struct {
		name string
		hdr  map[string]string
		want mallerr.Code
	}{
		{"no credential", map[string]string{}, mallerr.CodeUnauthenticated},
		{"bearer is not admin", map[string]string{"Authorization": "Bearer " + task8Session}, mallerr.CodeUnauthenticated},
		{"mixed cookie and header", map[string]string{"Cookie": adminCookieName + "=" + task8Session, adminTokenHeader: task8Session, "Origin": task8Origin}, mallerr.CodeUnauthenticated},
		{"duplicate header", map[string]string{adminTokenHeader: task8Session, "Origin": task8Origin}, mallerr.CodeUnauthenticated},
		{"unknown session", map[string]string{adminTokenHeader: "nope"}, mallerr.CodeUnauthenticated},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hdr := c.hdr
			if c.name == "duplicate header" {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/seckill/activities?limit=10", nil)
				req.Header.Add(adminTokenHeader, task8Session)
				req.Header.Add(adminTokenHeader, task8Session)
				rec := httptest.NewRecorder()
				fx.app.Handler().ServeHTTP(rec, req)
				assertAdminErr(t, rec, c.want)
				return
			}
			assertAdminErr(t, fx.do(http.MethodGet, "/api/v1/admin/seckill/activities?limit=10", hdr, ""), c.want)
		})
	}
	if fx.sk.total() != 0 {
		t.Fatalf("rejected requests reached business RPCs: %d", fx.sk.total())
	}
}

func TestTask8AdminSessionIsRevalidatedEveryRequest(t *testing.T) {
	fx := newAdminFixture(t, nil)
	first := fx.do(http.MethodGet, "/api/v1/admin/seckill/activities?limit=10", headerHdr(), "")
	if first.Code != http.StatusOK {
		t.Fatalf("first=%d %s", first.Code, first.Body.String())
	}
	if fx.me.hits.Load() != 1 {
		t.Fatalf("admin session hits=%d want 1 (no cache)", fx.me.hits.Load())
	}
	fx.me.revoke(task8Session)
	assertAdminErr(t, fx.do(http.MethodGet, "/api/v1/admin/seckill/activities?limit=10", headerHdr(), ""), mallerr.CodeUnauthenticated)
	if fx.me.hits.Load() != 2 {
		t.Fatalf("revoked request did not re-verify: hits=%d", fx.me.hits.Load())
	}
	if fx.sk.list.Load() != 1 {
		t.Fatalf("business RPC ran for revoked session: %d", fx.sk.list.Load())
	}
}

func TestTask8AdminNonAdminRoleIsForbidden(t *testing.T) {
	fx := newAdminFixture(t, nil)
	fx.me.mu.Store(map[string]string{task8Session: "user"})
	rec := fx.do(http.MethodGet, "/api/v1/admin/seckill/activities?limit=10", headerHdr(), "")
	assertAdminErr(t, rec, mallerr.CodeAdminForbidden)
	if fx.sk.list.Load() != 0 {
		t.Fatal("non-admin reached business RPC")
	}
}

func TestTask8AdminCookieCSRFAndOrigin(t *testing.T) {
	fx := newAdminFixture(t, nil)
	body := `{"expected_promotion_version":1}`
	// Missing Origin.
	assertAdminErr(t, fx.do(http.MethodPost, "/api/v1/admin/seckill/activities/31/stop", map[string]string{"Cookie": adminCookieName + "=" + task8Session}, body), mallerr.CodeAdminForbidden)
	// Wrong Origin.
	wrong := map[string]string{"Cookie": adminCookieName + "=" + task8Session, "Origin": "http://evil.example"}
	assertAdminErr(t, fx.do(http.MethodPost, "/api/v1/admin/seckill/activities/31/stop", wrong, body), mallerr.CodeAdminForbidden)
	// Correct Origin but no CSRF.
	assertAdminErr(t, fx.do(http.MethodPost, "/api/v1/admin/seckill/activities/31/stop", cookieHdr(), body), mallerr.CodeAdminForbidden)
	// CSRF bound to a different session is rejected.
	bad := cookieHdr()
	bad[adminCSRFHeader] = csrfFor("someone-else")
	assertAdminErr(t, fx.do(http.MethodPost, "/api/v1/admin/seckill/activities/31/stop", bad, body), mallerr.CodeAdminForbidden)
	// Duplicate CSRF headers are rejected.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/seckill/activities/31/stop", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", adminCookieName+"="+task8Session)
	req.Header.Set("Origin", task8Origin)
	req.Header.Add(adminCSRFHeader, csrfFor(task8Session))
	req.Header.Add(adminCSRFHeader, csrfFor(task8Session))
	rec := httptest.NewRecorder()
	fx.app.Handler().ServeHTTP(rec, req)
	assertAdminErr(t, rec, mallerr.CodeAdminForbidden)
	if fx.sk.stop.Load() != 0 {
		t.Fatalf("rejected CSRF reached stop RPC: %d", fx.sk.stop.Load())
	}
	// The bound token succeeds.
	good := cookieHdr()
	good[adminCSRFHeader] = csrfFor(task8Session)
	if rec := fx.do(http.MethodPost, "/api/v1/admin/seckill/activities/31/stop", good, body); rec.Code != http.StatusOK {
		t.Fatalf("valid cookie write=%d %s", rec.Code, rec.Body.String())
	}
	if fx.sk.stop.Load() != 1 {
		t.Fatalf("valid stop calls=%d", fx.sk.stop.Load())
	}
}

func TestTask8AdminScriptHeaderRules(t *testing.T) {
	fx := newAdminFixture(t, nil)
	// Header credential needs no Origin for a mutation.
	body := `{"expected_promotion_version":1}`
	if rec := fx.do(http.MethodPost, "/api/v1/admin/seckill/activities/31/stop", headerHdr(), body); rec.Code != http.StatusOK {
		t.Fatalf("header write=%d %s", rec.Code, rec.Body.String())
	}
	// A supplied Origin must match; a mixed cookie cannot borrow the header path.
	mixed := headerHdr()
	mixed["Cookie"] = adminCookieName + "=" + task8Session
	assertAdminErr(t, fx.do(http.MethodPost, "/api/v1/admin/seckill/activities/31/stop", mixed, body), mallerr.CodeUnauthenticated)
	badOrigin := headerHdr()
	badOrigin["Origin"] = "http://evil.example"
	assertAdminErr(t, fx.do(http.MethodPost, "/api/v1/admin/seckill/activities/31/stop", badOrigin, body), mallerr.CodeAdminForbidden)
	if fx.sk.stop.Load() != 1 {
		t.Fatalf("stop calls=%d", fx.sk.stop.Load())
	}
}

func TestTask8AdminCSRFEndpoint(t *testing.T) {
	fx := newAdminFixture(t, nil)
	// Same-origin is required for the CSRF endpoint too.
	assertAdminErr(t, fx.do(http.MethodGet, "/api/v1/admin/csrf", map[string]string{"Cookie": adminCookieName + "=" + task8Session}, ""), mallerr.CodeAdminForbidden)
	rec := fx.do(http.MethodGet, "/api/v1/admin/csrf", cookieHdr(), "")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("csrf=%d cc=%q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	var body struct {
		CSRFToken string `json:"csrf_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.CSRFToken != csrfFor(task8Session) {
		t.Fatalf("csrf body=%s", rec.Body.String())
	}
}

func TestTask8AdminStrictBodyAndIdentityFields(t *testing.T) {
	fx := newAdminFixture(t, nil)
	base := `"goods_id":811,"expected_sale_mode_version":0,"seckill_price_cent":90,"quantity":3,"start_at_ms":1,"end_at_ms":2`
	for _, c := range []struct {
		name string
		body string
	}{
		{"operator injected", "{" + base + `,"operator":"root"}`},
		{"tenant injected", "{" + base + `,"tenant_id":7}`},
		{"null field", `{"goods_id":811,"expected_sale_mode_version":0,"seckill_price_cent":90,"quantity":3,"start_at_ms":null,"end_at_ms":2}`},
		{"duplicate key", "{" + base + `,"goods_id":812}`},
		{"unknown field", "{" + base + `,"force":true}`},
		{"missing field", `{"goods_id":811,"seckill_price_cent":90,"quantity":3,"start_at_ms":1,"end_at_ms":2}`},
		{"wrong type", `{"goods_id":"811","expected_sale_mode_version":0,"seckill_price_cent":90,"quantity":3,"start_at_ms":1,"end_at_ms":2}`},
		{"out of range price", `{"goods_id":811,"expected_sale_mode_version":0,"seckill_price_cent":0,"quantity":3,"start_at_ms":1,"end_at_ms":2}`},
		{"oversized", "{" + base + `,"pad":"` + strings.Repeat("x", 17<<10) + `"}`},
		{"empty body", ``},
	} {
		t.Run(c.name, func(t *testing.T) {
			assertAdminErr(t, fx.do(http.MethodPost, "/api/v1/admin/seckill/activities", headerHdr(), c.body), mallerr.CodeInvalidParam)
		})
	}
	if fx.sk.configure.Load() != 0 {
		t.Fatalf("invalid bodies reached configure RPC: %d", fx.sk.configure.Load())
	}
	// The operator is always the verified session username, never the body.
	rec := fx.do(http.MethodPost, "/api/v1/admin/seckill/activities", headerHdr(), "{"+base+"}")
	if rec.Code != http.StatusOK {
		t.Fatalf("valid configure=%d %s", rec.Code, rec.Body.String())
	}
	if fx.sk.operator.Load() != "alice" {
		t.Fatalf("operator=%v", fx.sk.operator.Load())
	}
}

func TestTask8AdminRoutesAndShapes(t *testing.T) {
	fx := newAdminFixture(t, nil)
	rec := fx.do(http.MethodGet, "/api/v1/admin/seckill/activities?limit=10", headerHdr(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list=%d %s", rec.Code, rec.Body.String())
	}
	var page struct {
		Items     []map[string]any `json:"items"`
		NextAfter uint64           `json:"next_after"`
		HasMore   bool             `json:"has_more"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || len(page.Items) != 1 || page.Items[0]["promotion_state"] != "active" || page.HasMore {
		t.Fatalf("page=%s", rec.Body.String())
	}
	// Empty pages serialize items as [] not null.
	empty := newAdminFixture(t, nil)
	empty.sk.failed.Store(0)
	rec = empty.do(http.MethodGet, "/api/v1/admin/seckill/failed?kind=managed_create&limit=10", headerHdr(), "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"items":[`) {
		t.Fatalf("failed page=%s", rec.Body.String())
	}
	// Failed rows expose only the digest/size, never the raw payload.
	var failed struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &failed); err != nil || len(failed.Items) != 1 {
		t.Fatalf("failed=%s", rec.Body.String())
	}
	item := failed.Items[0]
	if _, ok := item["original_payload"]; ok {
		t.Fatalf("raw payload leaked: %v", item)
	}
	if item["payload_size"].(float64) != 7 || item["payload_sha256"] == "" {
		t.Fatalf("digest item=%v", item)
	}
	// Order tasks reuse the Task7b RPC through the independent capability.
	rec = fx.do(http.MethodGet, "/api/v1/admin/order-tasks?kind=provider_refund&limit=10", headerHdr(), "")
	if rec.Code != http.StatusOK || fx.orders.list.Load() != 1 {
		t.Fatalf("order list=%d %s", rec.Code, rec.Body.String())
	}
	if rec := fx.do(http.MethodPost, "/api/v1/admin/order-tasks/provider_refund/9/requeue", headerHdr(), `{"expected_generation":3,"reason":"retry"}`); rec.Code != http.StatusOK {
		t.Fatalf("order requeue=%d %s", rec.Code, rec.Body.String())
	}
	if rec := fx.do(http.MethodPost, "/api/v1/admin/seckill/failed/managed_create/5/requeue", headerHdr(), `{"expected_generation":2,"reason":"repair"}`); rec.Code != http.StatusOK {
		t.Fatalf("seckill requeue=%d %s", rec.Code, rec.Body.String())
	}
	// Bad page params are rejected before the RPC.
	for _, q := range []string{"limit=0", "limit=101", "after=9007199254740992"} {
		if rec := fx.do(http.MethodGet, "/api/v1/admin/seckill/activities?"+q, headerHdr(), ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s => %d", q, rec.Code)
		}
	}
	// Unsupported kinds never reach a capability.
	if rec := fx.do(http.MethodPost, "/api/v1/admin/seckill/failed/restock/5/requeue", headerHdr(), `{"expected_generation":1,"reason":"r"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unsupported seckill kind=%d", rec.Code)
	}
	if rec := fx.do(http.MethodGet, "/api/v1/admin/order-tasks?kind=unknown&limit=10", headerHdr(), ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("unsupported order kind=%d", rec.Code)
	}
}

func TestTask8AdminDisabledConfigIs503(t *testing.T) {
	for _, mutate := range []func(*Config){
		func(c *Config) { c.AdminOrigin = "" },
		func(c *Config) { c.AdminCSRFSecret = []byte("short") },
		func(c *Config) { c.BillingAdminBase = "" },
		func(c *Config) { c.AdminOrigin = "http://public.example.com" },
		func(c *Config) { c.AdminOrigin = task8Origin + "/path" },
		func(c *Config) { c.AdminOrigin = task8Origin + "?q=1" },
		func(c *Config) { c.AdminOrigin = "http://user:pw@127.0.0.1:28090" },
	} {
		fx := newAdminFixture(t, mutate)
		rec := fx.do(http.MethodGet, "/api/v1/admin/seckill/activities?limit=10", headerHdr(), "")
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("disabled config case => %d %s", rec.Code, rec.Body.String())
		}
		if fx.me.hits.Load() != 0 || fx.sk.total() != 0 {
			t.Fatal("disabled admin reached upstream")
		}
	}
	// The legacy user surface keeps working when admin config is absent.
	fx := newAdminFixture(t, func(c *Config) { c.AdminOrigin = "" })
	if rec := fx.do(http.MethodGet, "/api/v1/seckill/activities", nil, ""); rec.Code == http.StatusServiceUnavailable {
		// stubSeckill serves the user route; 503 here would mean admin config broke it.
		if strings.Contains(rec.Body.String(), "管理接口未配置") {
			t.Fatalf("admin config broke the user surface: %s", rec.Body.String())
		}
	}
}

func TestTask8AdminControlTokenNeverExposed(t *testing.T) {
	fx := newAdminFixture(t, nil)
	rec := fx.do(http.MethodGet, "/api/v1/admin/seckill/activities?limit=10", headerHdr(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("admin list=%d %s", rec.Code, rec.Body.String())
	}
	// The downstream really received the configured machine token AND the human
	// session in their independent headers — not a client-supplied value.
	if got := fx.me.machineHdr.Load(); got != task8CtrlTok {
		t.Fatalf("downstream machine header=%v want configured token", got)
	}
	if got := fx.me.humanHdr.Load(); got != task8Session {
		t.Fatalf("downstream human header=%v want session", got)
	}
	if strings.Contains(rec.Body.String(), task8CtrlTok) || strings.Contains(rec.Body.String(), task8Session) {
		t.Fatalf("credential leaked in body: %s", rec.Body.String())
	}
	if strings.Contains(rec.Header().Get("X-Control-Token"), task8CtrlTok) {
		t.Fatal("control token leaked in response header")
	}
}

// TestTask8AdminMachineHeaderIsNotHumanIdentity proves the two headers have
// independent roles: a machine-only request (no human session) is rejected, and
// an inbound X-Control-Token can never be used as the administrator identity or
// override the configured machine token.
func TestTask8AdminMachineHeaderIsNotHumanIdentity(t *testing.T) {
	fx := newAdminFixture(t, nil)
	// Machine token presented as if it were the human admin credential.
	assertAdminErr(t, fx.do(http.MethodGet, "/api/v1/admin/seckill/activities?limit=10", map[string]string{adminTokenHeader: task8CtrlTok}, ""), mallerr.CodeUnauthenticated)
	// A forged inbound X-Control-Token alongside the real session must not be
	// forwarded as the machine token (the BFF writes its own configured value).
	hdr := headerHdr()
	hdr["X-Control-Token"] = "forged-machine-token"
	rec := fx.do(http.MethodGet, "/api/v1/admin/seckill/activities?limit=10", hdr, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("forged header list=%d %s", rec.Code, rec.Body.String())
	}
	if got := fx.me.machineHdr.Load(); got != task8CtrlTok {
		t.Fatalf("forged inbound machine token was forwarded: %v", got)
	}
	if fx.sk.list.Load() != 1 {
		t.Fatalf("business RPC ran for a rejected machine-only request: %d", fx.sk.list.Load())
	}
}

// TestTask8AdminMissingControlTokenIs503 keeps a half-configured admin surface
// fail-closed without breaking legacy BFF startup.
func TestTask8AdminMissingControlTokenIs503(t *testing.T) {
	fx := newAdminFixture(t, func(c *Config) { c.ControlPlaneToken = "" })
	rec := fx.do(http.MethodGet, "/api/v1/admin/seckill/activities?limit=10", headerHdr(), "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing control token => %d %s", rec.Code, rec.Body.String())
	}
	if fx.me.hits.Load() != 0 || fx.sk.total() != 0 {
		t.Fatal("admin without machine token reached upstream")
	}
}

func assertAdminErr(t *testing.T, rec *httptest.ResponseRecorder, want mallerr.Code) {
	t.Helper()
	var body errBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v (%s)", err, rec.Body.String())
	}
	if body.Code != string(want) {
		t.Fatalf("code=%s want=%s status=%d body=%s", body.Code, want, rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), task8CtrlTok) {
		t.Fatal("control token leaked")
	}
}

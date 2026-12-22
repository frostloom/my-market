package commerce

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/a2a"
)

const (
	testControlToken = "test-commerce-control-token"
	testBuyerToken   = "buyer-token-xyz"
)

func testSecret() []byte { return a2a.DeriveSecret(testControlToken) }

type tradeRequest struct {
	method string
	path   string
	query  map[string]string
	auth   string
}

type fakeTrade struct {
	mu              sync.Mutex
	requests        []tradeRequest
	cartBodies      []map[string]any
	afterSaleBodies []map[string]any
}

func (f *fakeTrade) handler(t *testing.T) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	record := func(w http.ResponseWriter, r *http.Request) {
		query := map[string]string{}
		for key := range r.URL.Query() {
			query[key] = r.URL.Query().Get(key)
		}
		f.mu.Lock()
		f.requests = append(f.requests, tradeRequest{
			method: r.Method,
			path:   r.URL.Path,
			query:  query,
			auth:   r.Header.Get("Authorization"),
		})
		f.mu.Unlock()
		allowedWrite := r.Method == http.MethodPost &&
			(r.URL.Path == "/api/cart/lines" || strings.HasPrefix(r.URL.Path, "/api/orders/lines/"))
		if r.Method != http.MethodGet && !allowedWrite {
			t.Errorf("commerce subagent issued unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
	}
	products := []map[string]any{
		{"productId": 101, "skuId": 1011, "shopId": 7, "shopName": "店铺甲", "name": "模型A", "spec": "500ml",
			"category": "AI 权益", "aiProduct": true, "entitlementKind": "CREDIT", "entitlementPlanRef": "plan-credit-1000",
			"priceCents": 1990, "priceVersion": 2, "availableStock": 5, "productVersion": 3},
		{"productId": 102, "skuId": 1022, "shopId": 8, "shopName": "店铺乙", "name": "模型B", "spec": "",
			"category": "家居", "aiProduct": false, "entitlementKind": "NONE", "entitlementPlanRef": "",
			"priceCents": 2990, "priceVersion": 1, "availableStock": 9, "productVersion": 1},
	}
	mux.HandleFunc("/api/catalog/products", func(w http.ResponseWriter, r *http.Request) {
		record(w, r)
		needle := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
		out := make([]map[string]any, 0, len(products))
		for _, product := range products {
			if needle == "" || strings.Contains(strings.ToLower(product["name"].(string)), needle) {
				out = append(out, product)
			}
		}
		w.Header().Set("X-Total-Count", "1")
		if needle == "" {
			w.Header().Set("X-Total-Count", "2")
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("/api/orders/42", func(w http.ResponseWriter, r *http.Request) {
		record(w, r)
		_, _ = io.WriteString(w, `{"orderId":42,"status":"PAID","lines":[{"lineId":55}]}`)
	})
	mux.HandleFunc("/api/me/after-sales", func(w http.ResponseWriter, r *http.Request) {
		record(w, r)
		_, _ = io.WriteString(w, `[{"requestId":9,"lineId":99,"status":"REJECTED"},{"requestId":8,"lineId":55,"status":"REFUNDING"}]`)
	})
	mux.HandleFunc("/api/catalog/products/", func(w http.ResponseWriter, r *http.Request) {
		record(w, r)
		id := strings.TrimPrefix(r.URL.Path, "/api/catalog/products/")
		for _, product := range products {
			if strconv.Itoa(int(product["productId"].(int))) == id {
				_ = json.NewEncoder(w).Encode(product)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":{"code":"NOT_FOUND","message":"product is not available"}}`)
	})
	mux.HandleFunc("/api/cart", func(w http.ResponseWriter, r *http.Request) {
		record(w, r)
		_, _ = io.WriteString(w, `{"cartVersion":4,"lines":[]}`)
	})
	mux.HandleFunc("/api/cart/lines", func(w http.ResponseWriter, r *http.Request) {
		record(w, r)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.cartBodies = append(f.cartBodies, body)
		f.mu.Unlock()
		_, _ = io.WriteString(w, `{"cartVersion":5,"lines":[]}`)
	})
	mux.HandleFunc("/api/orders/lines/77/after-sales", func(w http.ResponseWriter, r *http.Request) {
		record(w, r)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.afterSaleBodies = append(f.afterSaleBodies, body)
		f.mu.Unlock()
		_, _ = io.WriteString(w, `{"requestId":501}`)
	})
	mux.HandleFunc("/api/me/coupons", func(w http.ResponseWriter, r *http.Request) {
		record(w, r)
		_, _ = io.WriteString(w, `{"coupons":[{"couponId":11,"status":"AVAILABLE","title":"满100减10"}],"offers":[]}`)
	})
	return mux
}

func (f *fakeTrade) snapshot() []tradeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]tradeRequest, len(f.requests))
	copy(out, f.requests)
	return out
}

func newTestCommerceServer(t *testing.T, tradeURL string) *httptest.Server {
	t.Helper()
	return newTestCommerceServerWithOptions(t, tradeURL)
}

func newTestCommerceServerWithOptions(t *testing.T, tradeURL string, opts ...Option) *httptest.Server {
	t.Helper()
	svc, err := NewServiceWithOptions(tradeURL, opts...)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	server, err := a2a.NewServer(
		AgentID,
		svc.Card("http://subagent.test/a2a/commerce"),
		a2a.NewMemoryTaskStore(),
		testControlToken,
		testSecret(),
		skillHandlers(svc),
	)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	server.SetActionHandler(svc.HandleActionDecision)
	mux := http.NewServeMux()
	mux.Handle("/a2a/commerce", server.Handler())
	mux.Handle("/a2a/commerce/", server.Handler())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func skillHandlers(svc *Service) map[string]a2a.SkillHandler {
	return map[string]a2a.SkillHandler{
		SkillSearchProducts:   svc.HandleSearch,
		SkillCompareProducts:  svc.HandleCompare,
		SkillGetOrder:         svc.HandleOrder,
		SkillGetAfterSale:     svc.HandleAfterSale,
		SkillGetCoupons:       svc.HandleCoupons,
		SkillAddToCart:        svc.HandleAddToCart,
		SkillBatchAddToCart:   svc.HandleBatchAddToCart,
		SkillRequestAfterSale: svc.HandleRequestAfterSale,
	}
}

func testCaller() a2a.CallerContext {
	now := time.Now()
	return a2a.CallerContext{
		SessionID:   "sid-commerce",
		SubjectID:   "buyer-1",
		WorkspaceID: 0,
		Source:      "browser",
		IssuedAt:    now.Unix(),
		ExpiresAt:   now.Add(5 * time.Minute).Unix(),
	}
}

func TestCommerceCardSkillMetadataAndSchemas(t *testing.T) {
	svc, err := NewService("http://trade.test")
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	card := svc.Card("http://127.0.0.1:9106/a2a/commerce")
	if err := a2a.ValidateCard(card); err != nil {
		t.Fatalf("card invalid: %v", err)
	}
	if card.ID != AgentID || card.Name != AgentID || card.ProtocolVersion != a2a.ProtocolVersion ||
		card.URL != "http://127.0.0.1:9106/a2a/commerce" {
		t.Fatalf("card metadata = %+v", card)
	}
	want := map[string]struct {
		local        string
		cancelPolicy string
	}{
		SkillSearchProducts:   {"search_products", "cancellable"},
		SkillCompareProducts:  {"compare_products", "cancellable"},
		SkillGetOrder:         {"get_order", "cancellable"},
		SkillGetAfterSale:     {"get_after_sale", "cancellable"},
		SkillGetCoupons:       {"get_coupons", "cancellable"},
		SkillAddToCart:        {ToolAddToCart, cancelPolicyBeforeExecute},
		SkillBatchAddToCart:   {ToolBatchAddToCart, cancelPolicyBeforeExecute},
		SkillRequestAfterSale: {ToolRequestAfterSale, cancelPolicyBeforeExecute},
	}
	if len(card.Skills) != len(want) {
		t.Fatalf("skills = %d, want %d", len(card.Skills), len(want))
	}
	for _, skill := range card.Skills {
		expected, ok := want[skill.ID]
		if !ok {
			t.Fatalf("unexpected skill %q", skill.ID)
		}
		if expected.local != skill.ReplacesLocalTool {
			t.Fatalf("skill %q replaces %q, want %q", skill.ID, skill.ReplacesLocalTool, expected.local)
		}
		if skill.DisplayName == "" || skill.RunningLabel == "" || skill.Description == "" ||
			skill.CancelPolicy != expected.cancelPolicy || skill.ConfirmationLevel != 1 || skill.NeedsReasoning {
			t.Fatalf("skill metadata = %+v", skill)
		}
	}
	if _, err := NewService(""); err == nil {
		t.Fatal("empty trade URL accepted")
	}
}

func TestCommerceSubagentTasksUseForwardedBuyerBearer(t *testing.T) {
	fake := &fakeTrade{}
	trade := httptest.NewServer(fake.handler(t))
	defer trade.Close()
	ts := newTestCommerceServer(t, trade.URL)
	client := a2a.NewClient(ts.URL+"/a2a/commerce", testControlToken, testSecret(), ts.Client())
	ctx := a2a.WithBuyerToken(context.Background(), testBuyerToken)
	caller := testCaller()
	svc, _ := NewService(trade.URL)
	card := svc.Card("http://subagent.test/a2a/commerce")
	schemas := map[string]a2a.Skill{}
	for _, skill := range card.Skills {
		schemas[skill.ID] = skill
	}

	cases := []struct {
		name         string
		skill        string
		input        string
		artifactName string
		wantSummary  string
		check        func(t *testing.T, data json.RawMessage)
	}{
		{
			name:         "search products",
			skill:        SkillSearchProducts,
			input:        `{"query":"模型A","shop_id":7,"category":"AI 权益","kind":"CREDIT","sort":"price_asc","limit":10,"offset":20}`,
			artifactName: ArtifactProducts,
			wantSummary:  "商品 101",
			check: func(t *testing.T, data json.RawMessage) {
				var out productsOutput
				if err := json.Unmarshal(data, &out); err != nil {
					t.Fatalf("decode search output: %v", err)
				}
				if out.Total != 1 || len(out.Products) != 1 || out.Products[0].ProductID != 101 ||
					out.Products[0].ShopName != "店铺甲" || out.Products[0].PriceCents != 1990 ||
					out.Products[0].Category != "AI 权益" || out.Products[0].AvailableStock != 5 {
					t.Fatalf("search output = %+v", out)
				}
			},
		},
		{
			name:         "compare products",
			skill:        SkillCompareProducts,
			input:        `{"product_ids":[102,101,999]}`,
			artifactName: ArtifactProducts,
			wantSummary:  "商品 102",
			check: func(t *testing.T, data json.RawMessage) {
				var out productsOutput
				if err := json.Unmarshal(data, &out); err != nil {
					t.Fatalf("decode compare output: %v", err)
				}
				if out.Total != 2 || len(out.Products) != 2 ||
					out.Products[0].ProductID != 102 || out.Products[1].ProductID != 101 {
					t.Fatalf("compare output = %+v", out)
				}
			},
		},
		{
			name:         "get order",
			skill:        SkillGetOrder,
			input:        `{"order_id":"42"}`,
			artifactName: ArtifactOrder,
			wantSummary:  "订单 42：状态 PAID。",
			check: func(t *testing.T, data json.RawMessage) {
				var out orderOutput
				if err := json.Unmarshal(data, &out); err != nil {
					t.Fatalf("decode order output: %v", err)
				}
				if out.OrderID != "42" || out.Status != "PAID" {
					t.Fatalf("order output = %+v", out)
				}
			},
		},
		{
			name:         "get after sale",
			skill:        SkillGetAfterSale,
			input:        `{"order_id":"42"}`,
			artifactName: ArtifactAfterSale,
			wantSummary:  "订单 42 的售后状态：REFUNDING。",
			check: func(t *testing.T, data json.RawMessage) {
				var out orderOutput
				if err := json.Unmarshal(data, &out); err != nil {
					t.Fatalf("decode after-sale output: %v", err)
				}
				if out.OrderID != "42" || out.Status != "REFUNDING" {
					t.Fatalf("after-sale output = %+v", out)
				}
			},
		},
		{
			name:         "get coupons",
			skill:        SkillGetCoupons,
			input:        `{}`,
			artifactName: ArtifactCoupons,
			wantSummary:  "优惠券 11：满100减10（状态 AVAILABLE）",
			check: func(t *testing.T, data json.RawMessage) {
				var out couponsOutput
				if err := json.Unmarshal(data, &out); err != nil {
					t.Fatalf("decode coupons output: %v", err)
				}
				if len(out.Coupons) != 1 || out.Coupons[0].CouponID != 11 ||
					out.Coupons[0].Status != "AVAILABLE" || out.Coupons[0].Title != "满100减10" {
					t.Fatalf("coupons output = %+v", out)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task, err := client.SendMessage(ctx, caller, tc.skill, json.RawMessage(tc.input))
			if err != nil {
				t.Fatalf("SendMessage: %v", err)
			}
			if task.State != a2a.TaskCompleted || len(task.Artifacts) != 1 {
				t.Fatalf("task = %+v", task)
			}
			artifact := task.Artifacts[0]
			if artifact.Name != tc.artifactName {
				t.Fatalf("artifact name = %q, want %q", artifact.Name, tc.artifactName)
			}
			if err := a2a.ValidateObject(schemas[tc.skill].OutputSchema, artifact.Data); err != nil {
				t.Fatalf("artifact violates output schema: %v", err)
			}
			if !strings.Contains(string(artifact.Data), tc.wantSummary) {
				t.Fatalf("artifact = %s, want summary %q", artifact.Data, tc.wantSummary)
			}
			tc.check(t, artifact.Data)
			rawTask, _ := json.Marshal(task)
			if strings.Contains(string(rawTask), testBuyerToken) {
				t.Fatalf("task leaked buyer bearer: %s", rawTask)
			}
		})
	}

	requests := fake.snapshot()
	if len(requests) == 0 {
		t.Fatal("trade was never called")
	}
	for _, req := range requests {
		if req.auth != "Bearer "+testBuyerToken {
			t.Fatalf("trade request auth = %q, want forwarded buyer bearer", req.auth)
		}
		if req.method != http.MethodGet {
			t.Fatalf("trade request method = %q, want GET", req.method)
		}
	}
	var searchReq tradeRequest
	foundSearch := false
	for _, req := range requests {
		if req.path == "/api/catalog/products" && req.query["q"] == "模型A" {
			searchReq, foundSearch = req, true
			break
		}
	}
	if !foundSearch {
		t.Fatalf("search request not recorded: %+v", requests)
	}
	for key, want := range map[string]string{
		"shopId": "7", "category": "AI 权益", "kind": "CREDIT", "sort": "price_asc", "limit": "10", "offset": "20",
	} {
		if got := searchReq.query[key]; got != want {
			t.Fatalf("search query %s = %q, want %q", key, got, want)
		}
	}
}

func TestCommerceSubagentMissingBuyerTokenFailsClosed(t *testing.T) {
	fake := &fakeTrade{}
	trade := httptest.NewServer(fake.handler(t))
	defer trade.Close()
	ts := newTestCommerceServer(t, trade.URL)
	client := a2a.NewClient(ts.URL+"/a2a/commerce", testControlToken, testSecret(), ts.Client())
	task, err := client.SendMessage(context.Background(), testCaller(), SkillGetCoupons, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if task.State != a2a.TaskFailed || task.Error == nil {
		t.Fatalf("task without buyer token = %+v, want failed", task)
	}
	if len(fake.snapshot()) != 0 {
		t.Fatalf("trade called without buyer token: %+v", fake.snapshot())
	}
}

func TestCommerceSkillsRejectRawHistoryUnknownAndTrailingInput(t *testing.T) {
	svc, err := NewService("http://trade.test")
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	ctx := a2a.WithBuyerToken(context.Background(), testBuyerToken)
	req := a2a.SkillRequest{Caller: testCaller()}
	cases := []struct {
		name string
		call func() (a2a.SkillResult, error)
	}{
		{"search raw history", func() (a2a.SkillResult, error) {
			r := req
			r.Input = json.RawMessage(`{"query":"模型","messages":[{"role":"user","content":"hi"}]}`)
			return svc.HandleSearch(ctx, r)
		}},
		{"search unknown field", func() (a2a.SkillResult, error) {
			r := req
			r.Input = json.RawMessage(`{"query":"模型","extra":true}`)
			return svc.HandleSearch(ctx, r)
		}},
		{"search trailing json", func() (a2a.SkillResult, error) {
			r := req
			r.Input = json.RawMessage(`{"query":"模型"}{"query":"模型"}`)
			return svc.HandleSearch(ctx, r)
		}},
		{"search invalid utf8", func() (a2a.SkillResult, error) {
			r := req
			r.Input = json.RawMessage("{\"query\":\"" + string([]byte{0xff}) + "\"}")
			return svc.HandleSearch(ctx, r)
		}},
		{"search zero shop", func() (a2a.SkillResult, error) {
			r := req
			r.Input = json.RawMessage(`{"shop_id":0}`)
			return svc.HandleSearch(ctx, r)
		}},
		{"search bad limit", func() (a2a.SkillResult, error) {
			r := req
			r.Input = json.RawMessage(`{"limit":101}`)
			return svc.HandleSearch(ctx, r)
		}},
		{"compare empty ids", func() (a2a.SkillResult, error) {
			r := req
			r.Input = json.RawMessage(`{"product_ids":[]}`)
			return svc.HandleCompare(ctx, r)
		}},
		{"compare unknown field", func() (a2a.SkillResult, error) {
			r := req
			r.Input = json.RawMessage(`{"product_ids":[1],"history":[]}`)
			return svc.HandleCompare(ctx, r)
		}},
		{"order blank", func() (a2a.SkillResult, error) {
			r := req
			r.Input = json.RawMessage(`{"order_id":"   "}`)
			return svc.HandleOrder(ctx, r)
		}},
		{"after sale unknown field", func() (a2a.SkillResult, error) {
			r := req
			r.Input = json.RawMessage(`{"order_id":"42","messages":[]}`)
			return svc.HandleAfterSale(ctx, r)
		}},
		{"coupons not object", func() (a2a.SkillResult, error) {
			r := req
			r.Input = json.RawMessage(`[]`)
			return svc.HandleCoupons(ctx, r)
		}},
		{"coupons unknown field", func() (a2a.SkillResult, error) {
			r := req
			r.Input = json.RawMessage(`{"subject_id":"someone-else"}`)
			return svc.HandleCoupons(ctx, r)
		}},
		{"missing subject", func() (a2a.SkillResult, error) {
			r := req
			r.Caller.SubjectID = ""
			r.Input = json.RawMessage(`{}`)
			return svc.HandleCoupons(ctx, r)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := tc.call()
			if tc.name == "missing subject" {
				if err == nil {
					t.Fatal("missing subject was accepted")
				}
				return
			}
			if err != nil {
				t.Fatalf("invalid input returned internal error: %v", err)
			}
			if result.State != a2a.TaskFailed || result.Error == nil ||
				result.Error.Code != a2a.TaskErrorCodeUserFacing || strings.TrimSpace(result.StatusMessage) == "" {
				t.Fatalf("invalid input result = %+v, want user-facing failed task", result)
			}
		})
	}
}

func TestCommerceSubagentMapsUpstreamAndValidationErrorsToUserFacingStatus(t *testing.T) {
	fake := &fakeTrade{}
	trade := httptest.NewServer(fake.handler(t))
	defer trade.Close()
	ts := newTestCommerceServer(t, trade.URL)
	client := a2a.NewClient(ts.URL+"/a2a/commerce", testControlToken, testSecret(), ts.Client())
	ctx := a2a.WithBuyerToken(context.Background(), testBuyerToken)

	task, err := client.SendMessage(ctx, testCaller(), SkillGetOrder, json.RawMessage(`{"order_id":"404"}`))
	if err != nil {
		t.Fatalf("SendMessage order 404: %v", err)
	}
	if task.State != a2a.TaskFailed || task.Error == nil ||
		task.Error.Code != a2a.TaskErrorCodeUserFacing || task.StatusMessage != "没有找到对应的商城记录。" {
		t.Fatalf("order 404 task = %+v, want user-facing not-found failure", task)
	}

	task, err = client.SendMessage(ctx, testCaller(), SkillSearchProducts, json.RawMessage(`{"limit":101}`))
	if err != nil {
		t.Fatalf("SendMessage bad limit: %v", err)
	}
	if task.State != a2a.TaskFailed || task.Error == nil ||
		task.Error.Code != a2a.TaskErrorCodeUserFacing || task.StatusMessage != "limit 必须是 1 到 100 之间的整数" {
		t.Fatalf("bad limit task = %+v, want user-facing validation failure", task)
	}
}

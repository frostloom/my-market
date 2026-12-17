package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func testBuyerJWT(sub string) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	payload, _ := json.Marshal(map[string]any{"sub": sub})
	return header + "." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

// Fails if the buyer token is read from Authorization: a tenant API key must
// never become a buyer identity.
func TestBuyerTokenFromRequestUsesDedicatedHeader(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/chat", nil)
	req.Header.Set("Authorization", "Bearer sk-tenant")
	if _, ok := BuyerTokenFromRequest(req); ok {
		t.Fatal("tenant Authorization was treated as a buyer token")
	}
	req.Header.Set(BuyerAuthorizationHeader, "Bearer buyer-jwt")
	token, ok := BuyerTokenFromRequest(req)
	if !ok || token != "buyer-jwt" {
		t.Fatalf("buyer token = %q, ok=%v", token, ok)
	}
}

type fakeTradeServer struct {
	mu             sync.Mutex
	authHeaders    []string
	paths          []string
	catalogQueries []map[string]string
	cartVersion    int64
	cartBodies     []map[string]any
}

func (f *fakeTradeServer) handler() http.Handler {
	mux := http.NewServeMux()
	record := func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.authHeaders = append(f.authHeaders, r.Header.Get("Authorization"))
		f.paths = append(f.paths, r.URL.Path)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
	}
	mux.HandleFunc("/api/me/coupons", func(w http.ResponseWriter, r *http.Request) {
		record(w, r)
		_, _ = io.WriteString(w, `{"coupons":[{"couponId":11,"status":"AVAILABLE","title":"满100减10"}],"offers":[]}`)
	})
	products := []map[string]any{
		{"productId": 101, "skuId": 1011, "shopId": 7, "shopName": "店铺甲", "name": "模型A", "spec": "500ml",
			"aiProduct": true, "entitlementKind": "CREDIT", "entitlementPlanRef": "plan-credit-1000",
			"priceCents": 1990, "priceVersion": 2, "availableStock": 5, "productVersion": 3},
		{"productId": 102, "skuId": 1022, "shopId": 8, "shopName": "店铺乙", "name": "模型B", "spec": "",
			"aiProduct": false, "entitlementKind": "NONE", "entitlementPlanRef": "",
			"priceCents": 2990, "priceVersion": 1, "availableStock": 9, "productVersion": 1},
	}
	mux.HandleFunc("/api/catalog/products", func(w http.ResponseWriter, r *http.Request) {
		record(w, r)
		query := r.URL.Query()
		flat := map[string]string{}
		for key := range query {
			flat[key] = query.Get(key)
		}
		f.mu.Lock()
		f.catalogQueries = append(f.catalogQueries, flat)
		f.mu.Unlock()
		needle := strings.ToLower(strings.TrimSpace(query.Get("q")))
		out := make([]map[string]any, 0, len(products))
		for _, product := range products {
			if needle == "" || strings.Contains(strings.ToLower(product["name"].(string)), needle) {
				out = append(out, product)
			}
		}
		w.Header().Set("X-Total-Count", strconv.Itoa(len(out)))
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("/api/catalog/products/", func(w http.ResponseWriter, r *http.Request) {
		record(w, r)
		id := strings.TrimPrefix(r.URL.Path, "/api/catalog/products/")
		for _, product := range products {
			if strconv.Itoa(product["productId"].(int)) == id {
				_ = json.NewEncoder(w).Encode(product)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":{"code":"NOT_FOUND","message":"product is not available"}}`)
	})
	mux.HandleFunc("/api/cart", func(w http.ResponseWriter, r *http.Request) {
		record(w, r)
		_ = json.NewEncoder(w).Encode(map[string]any{"cartVersion": f.cartVersion, "lines": []any{}})
	})
	mux.HandleFunc("/api/cart/lines", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.cartBodies = append(f.cartBodies, body)
		f.cartVersion++
		version := f.cartVersion
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		f.mu.Lock()
		f.authHeaders = append(f.authHeaders, r.Header.Get("Authorization"))
		f.paths = append(f.paths, r.URL.Path)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"cartVersion": version, "lines": []any{}})
	})
	mux.HandleFunc("/api/orders/42", func(w http.ResponseWriter, r *http.Request) {
		record(w, r)
		_, _ = io.WriteString(w, `{"orderId":42,"status":"PAID"}`)
	})
	mux.HandleFunc("/api/orders/lines/77/after-sales", func(w http.ResponseWriter, r *http.Request) {
		record(w, r)
		_, _ = io.WriteString(w, `{"requestId":501}`)
	})
	return mux
}

func newTestTrade(t *testing.T) (*fakeTradeServer, *httptest.Server) {
	t.Helper()
	fake := &fakeTradeServer{cartVersion: 4}
	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)
	return fake, server
}

// Fails if read tools do not send the buyer's bearer or do not surface the
// trade-service response.
func TestCommerceReadToolsUseBuyerToken(t *testing.T) {
	fake, server := newTestTrade(t)
	token := testBuyerJWT("subject-1")
	runtime, err := NewCommerceRuntime(server.URL, token)
	if err != nil {
		t.Fatalf("NewCommerceRuntime: %v", err)
	}
	ctx := context.Background()

	products, err := runCommerceRead(ctx, runtime, commerceSearchProducts, map[string]any{"query": "模型A"})
	if err != nil {
		t.Fatalf("search_products: %v", err)
	}
	if !strings.Contains(products, "商品 101") || strings.Contains(products, "商品 102") {
		t.Fatalf("search result = %q", products)
	}

	coupons, err := runCommerceRead(ctx, runtime, commerceGetCoupons, map[string]any{})
	if err != nil {
		t.Fatalf("get_coupons: %v", err)
	}
	if !strings.Contains(coupons, "优惠券 11") || !strings.Contains(coupons, "满100减10") {
		t.Fatalf("coupon result = %q", coupons)
	}

	order, err := runCommerceRead(ctx, runtime, commerceGetOrder, map[string]any{"order_id": "42"})
	if err != nil {
		t.Fatalf("get_order: %v", err)
	}
	if !strings.Contains(order, "PAID") {
		t.Fatalf("order result = %q", order)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	for _, auth := range fake.authHeaders {
		if auth != "Bearer "+token {
			t.Fatalf("trade received Authorization %q, want buyer bearer", auth)
		}
	}
}

// Fails if a preview created on one request cannot be confirmed once on the
// next request, or if replaying the same confirmation token succeeds.
func TestCommerceWritePreviewConfirmsOnceAcrossRequests(t *testing.T) {
	fake, server := newTestTrade(t)
	token := testBuyerJWT("subject-1")
	ctx := context.Background()

	previewRuntime, err := NewCommerceRuntime(server.URL, token)
	if err != nil {
		t.Fatalf("NewCommerceRuntime: %v", err)
	}
	resolved, preview, confirmation, expiresAt, err := previewCommerceWrite(ctx, previewRuntime, commerceAddToCart, map[string]any{"product_id": float64(101), "quantity": float64(2)})
	if err != nil {
		t.Fatalf("preview add_to_cart: %v", err)
	}
	if !strings.Contains(preview, "101") || confirmation == "" || expiresAt.IsZero() {
		t.Fatalf("preview=%q token=%q expires=%v", preview, confirmation, expiresAt)
	}

	pa := &pendingAction{Tool: commerceAddToCart, Args: resolved, Preview: preview, CommerceToken: confirmation}
	confirmRuntime, err := NewCommerceRuntime(server.URL, token)
	if err != nil {
		t.Fatalf("NewCommerceRuntime confirm: %v", err)
	}
	reply, err := confirmCommerceWrite(ctx, confirmRuntime, pa)
	if err != nil {
		t.Fatalf("confirm add_to_cart: %v", err)
	}
	if !strings.Contains(reply, "已加入购物车") {
		t.Fatalf("reply = %q", reply)
	}
	fake.mu.Lock()
	if len(fake.cartBodies) != 1 || fake.cartBodies[0]["quantity"] != float64(2) || fake.cartBodies[0]["productId"] != float64(101) {
		t.Fatalf("cart bodies = %v", fake.cartBodies)
	}
	fake.mu.Unlock()

	replayRuntime, _ := NewCommerceRuntime(server.URL, token)
	if _, err := confirmCommerceWrite(ctx, replayRuntime, pa); !errors.Is(err, ErrConfirmationTokenUsed) {
		t.Fatalf("replayed confirmation err = %v, want ErrConfirmationTokenUsed", err)
	}
}

// Fails if after-sale preview/confirm does not carry the operation id or
// request id through trade.
func TestCommerceAfterSalePreviewAndConfirm(t *testing.T) {
	_, server := newTestTrade(t)
	token := testBuyerJWT("subject-1")
	ctx := context.Background()
	runtime, _ := NewCommerceRuntime(server.URL, token)

	resolved, preview, confirmation, _, err := previewCommerceWrite(ctx, runtime, commerceRequestAfterSale,
		map[string]any{"line_id": float64(77), "quantity": float64(1), "reason": "不想要了"})
	if err != nil {
		t.Fatalf("preview after-sale: %v", err)
	}
	if !strings.Contains(preview, "77") || resolved["operation_id"] == "" {
		t.Fatalf("resolved=%v preview=%q", resolved, preview)
	}
	pa := &pendingAction{Tool: commerceRequestAfterSale, Args: resolved, Preview: preview, CommerceToken: confirmation}
	reply, err := confirmCommerceWrite(ctx, runtime, pa)
	if err != nil {
		t.Fatalf("confirm after-sale: %v", err)
	}
	if !strings.Contains(reply, "501") || !strings.Contains(reply, "REQUESTED") {
		t.Fatalf("reply = %q", reply)
	}
}

// Fails if commerce tools are exposed without a buyer bearer or fail with a
// confusing message when absent.
func TestCommerceToolsStayClosedWithoutBuyer(t *testing.T) {
	h := &Handler{tb: NewToolbox(NewAdminClient("http://127.0.0.1:1"))}
	base := len(h.availableTools(context.Background()))
	for _, tool := range h.availableTools(context.Background()) {
		if isCommerceTool(tool.Function.Name) {
			t.Fatalf("commerce tool %s exposed without buyer identity", tool.Function.Name)
		}
	}
	runtime, err := NewCommerceRuntime("http://127.0.0.1:1", testBuyerJWT("subject-1"))
	if err != nil {
		t.Fatalf("NewCommerceRuntime: %v", err)
	}
	ctx := WithCommerceRuntime(context.Background(), runtime)
	withBuyer := h.availableTools(ctx)
	if len(withBuyer) != base+len(commerceToolDefinitions()) {
		t.Fatalf("tools with buyer = %d, base = %d", len(withBuyer), base)
	}
	if _, err := runCommerceRead(context.Background(), nil, commerceGetCoupons, nil); !errors.Is(err, errCommerceUnavailable) {
		t.Fatalf("read without runtime err = %v", err)
	}
	if _, _, _, _, err := previewCommerceWrite(context.Background(), nil, commerceAddToCart, nil); !errors.Is(err, errCommerceUnavailable) {
		t.Fatalf("preview without runtime err = %v", err)
	}
	if _, err := confirmCommerceWrite(context.Background(), nil, &pendingAction{Tool: commerceAddToCart}); !errors.Is(err, errCommerceUnavailable) {
		t.Fatalf("confirm without runtime err = %v", err)
	}
}

// Fails if the adapter calls the wrong path or decodes trade's coupon view
// differently from its actual JSON shape.
func TestHTTPReaderReadsCoupons(t *testing.T) {
	var gotPath, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"coupons":[{"couponId":11,"status":"AVAILABLE","title":"满100减10"}],"offers":[]}`)
	}))
	defer server.Close()
	reader := NewHTTPCommerceReader(server.URL, func(context.Context) (string, error) { return "buyer-token", nil })
	coupons, err := reader.Coupons(context.Background(), "subject-1")
	if err != nil {
		t.Fatalf("Coupons: %v", err)
	}
	if gotPath != "/api/me/coupons" || gotAuth != "Bearer buyer-token" {
		t.Fatalf("path=%q auth=%q", gotPath, gotAuth)
	}
	if len(coupons) != 1 || coupons[0].ID != 11 || coupons[0].Status != "AVAILABLE" || coupons[0].Title != "满100减10" {
		t.Fatalf("coupons = %+v", coupons)
	}
}

// Fails if buyer-facing commerce errors include internal URLs, paths, HTTP
// statuses or raw response bodies.
func TestCommerceErrorReplyHidesTransportDetail(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `stack trace /internal/secret token=abc`)
	}))
	defer server.Close()
	reader := NewHTTPCommerceReader(server.URL, func(context.Context) (string, error) { return "t", nil })
	_, err := reader.CartVersion(context.Background(), "buyer")
	if err == nil {
		t.Fatal("502 was reported as success")
	}
	reply := commerceErrorReply(err)
	if reply != "商城服务暂不可用，请稍后重试。" {
		t.Fatalf("reply = %q, want generic upstream message", reply)
	}
	for _, leak := range []string{"commerce reader", "/api/cart", "502", "/internal/secret", "token=abc"} {
		if strings.Contains(reply, leak) {
			t.Fatalf("reply leaked %q: %q", leak, reply)
		}
	}
	if !strings.Contains(err.Error(), "/internal/secret") {
		t.Fatalf("raw detail was not retained for logs: %v", err)
	}

	envelope := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":{"code":"CART_CHANGED","message":"购物车版本已变化"}}`)
	}))
	defer envelope.Close()
	reader = NewHTTPCommerceReader(envelope.URL, func(context.Context) (string, error) { return "t", nil })
	_, err = reader.CartVersion(context.Background(), "buyer")
	if err == nil {
		t.Fatal("409 was reported as success")
	}
	if reply := commerceErrorReply(err); reply != "购物车版本已变化" {
		t.Fatalf("envelope reply = %q, want domain message", reply)
	}

	if reply := commerceErrorReply(errors.New("redis dial 127.0.0.1:6379 failed")); strings.Contains(reply, "redis") || strings.Contains(reply, "6379") {
		t.Fatalf("unknown error leaked detail: %q", reply)
	}
	if reply := commerceErrorReply(commerceUserErrorf("商品 ID 和数量必须是正整数")); reply != "商品 ID 和数量必须是正整数" {
		t.Fatalf("user validation reply = %q", reply)
	}
}

// Fails if add_to_cart previews a product that is not sold, has no stock, or
// asks for more units than are available.
func TestCommerceAddToCartPreviewValidatesPublishedStock(t *testing.T) {
	product := func(stock int) string {
		return `{"productId":101,"skuId":1011,"shopId":7,"name":"模型A","availableStock":` + strconv.Itoa(stock) + `}`
	}
	cases := []struct {
		name        string
		status      int
		body        string
		args        map[string]any
		wantErr     string
		wantName    string
		wantPreview string
	}{
		{name: "missing", status: http.StatusNotFound, body: `{"error":{"message":"product 101 is not available"}}`, args: map[string]any{"product_id": float64(101), "quantity": float64(1)}, wantErr: "不存在"},
		{name: "out of stock", status: http.StatusOK, body: product(0), args: map[string]any{"product_id": float64(101), "quantity": float64(1)}, wantErr: "无库存"},
		{name: "insufficient stock", status: http.StatusOK, body: product(3), args: map[string]any{"product_id": float64(101), "quantity": float64(5)}, wantErr: "库存不足"},
		{name: "fractional quantity", status: http.StatusOK, body: product(5), args: map[string]any{"product_id": float64(101), "quantity": 1.5}, wantErr: "正整数"},
		{name: "ok", status: http.StatusOK, body: product(5), args: map[string]any{"product_id": float64(101), "quantity": float64(2)}, wantPreview: "模型A"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.HasPrefix(r.URL.Path, "/api/catalog/products/") {
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
					return
				}
				_, _ = io.WriteString(w, `{"cartVersion":4,"lines":[]}`)
			}))
			defer server.Close()
			runtime, err := NewCommerceRuntime(server.URL, testBuyerJWT("buyer-1"))
			if err != nil {
				t.Fatalf("NewCommerceRuntime: %v", err)
			}
			resolved, preview, token, _, err := previewCommerceWrite(context.Background(), runtime, commerceAddToCart, tc.args)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(commerceErrorReply(err), tc.wantErr) {
					t.Fatalf("err=%v reply=%q, want %q", err, commerceErrorReply(err), tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("preview: %v", err)
			}
			if token == "" || !strings.Contains(preview, tc.wantPreview) {
				t.Fatalf("token=%q preview=%q", token, preview)
			}
			if len(resolved) != 3 || resolved["product_id"] != int64(101) || resolved["quantity"] != int64(2) || resolved["cart_version"] != int64(4) {
				t.Fatalf("resolved args = %v, want contract keys only", resolved)
			}
		})
	}
}

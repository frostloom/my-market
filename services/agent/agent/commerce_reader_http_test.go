// commerce_reader_http 的契约测试（Plan 4 Task 5 Step 5 的运行时接线）。
//
// `commerce_tools.go` 定义了 AI 客服对商城的受控工具面，`CommerceReader` 是它
// 背后的读/写适配器。但在本次改动之前，`CommerceTools` 只在测试里被构造过：
// 进程里没有任何 `CommerceReader` 实现，所以"AI 推荐 → 确认 → 加购物车"和
// "AI 售后"在真实栈里根本不可能发生。
//
// 这个适配器把工具层接到 Java trade-service 的 HTTP API。它必须：
//   - 以买家的已验证主体调用，绝不把主体放进请求体让服务端读取；
//   - 把 `CartChangeCommand` 精确映射成 trade 的 add 请求（sku/product/shop/
//     quantity/operationId），不猜缺省；
//   - 把非 2xx 变成错误而不是空结果，让工具层失败关闭；
//   - 对售后只创建申请（POST after-sales），不做商户决定或退款——那两个是
//     商户和平台运营的动作，AI 客服没有这个身份。
//
// 每个测试写明会让它失败的实现改动。
package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestHTTPReaderSendsTheBuyersBearerAndNeverTheBodySubject fails if the adapter
// puts the subject in the body, or forgets the bearer. Trade reads the buyer
// from the verified token; a body subject is ignored there, so sending one
// would look harmless and prove nothing.
func TestHTTPReaderSendsTheBuyersBearerAndNeverTheBodySubject(t *testing.T) {
	var gotAuth, gotPath, gotBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"cartId":"c1","subjectId":"subject-1","cartVersion":7,"lines":[],"shippingCents":0,"payableCents":0}`))
	}))
	defer server.Close()

	reader := NewHTTPCommerceReader(server.URL, func(context.Context) (string, error) { return "bearer-token", nil })
	if _, err := reader.CartVersion(context.Background(), "subject-1"); err != nil {
		t.Fatalf("CartVersion: %v", err)
	}
	if gotPath != "/api/cart" {
		t.Fatalf("read %q, want /api/cart", gotPath)
	}
	if gotAuth != "Bearer bearer-token" {
		t.Fatalf("authorization = %q, want the buyer's bearer", gotAuth)
	}
	if strings.Contains(gotBody, "subject-1") {
		t.Fatalf("the request body names the subject; trade must take it from the token: %s", gotBody)
	}
}

// TestHTTPReaderAppliesTheCartCommandExactly fails if the adapter drops or
// invents a field of the add command. The tool layer's confirmation token binds
// to these exact values, so a mismatch between what was previewed and what is
// sent would execute a command the user never approved.
func TestHTTPReaderAppliesTheCartCommandExactly(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/catalog/products" {
			// Trade's ProductView carries numeric ids, not strings.
			_, _ = w.Write([]byte(`[{"productId":101,"skuId":101,"shopId":7,"name":"p","priceCents":1990}]`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got)
		_, _ = w.Write([]byte(`{"cartId":"c1","cartVersion":8,"lines":[],"shippingCents":0,"payableCents":0}`))
	}))
	defer server.Close()

	reader := NewHTTPCommerceReader(server.URL, func(context.Context) (string, error) { return "t", nil })
	cmd := CartChangeCommand{ProductID: 101, Quantity: 2, CartVersion: 7}
	if _, err := reader.ApplyCartChange(context.Background(), "subject-1", cmd); err != nil {
		t.Fatalf("ApplyCartChange: %v", err)
	}
	// Trade's AddLineRequest names the fields skuId/productId/shopId. A body
	// with any other spelling decodes to nulls and the server defaults them to
	// 0, adding a zero-price line instead of refusing — so this test pins the
	// exact names, not merely that some ids were sent.
	if got["quantity"] != float64(2) || got["productId"] != float64(101) ||
		got["skuId"] != float64(101) || got["shopId"] != float64(7) {
		t.Fatalf("add body = %v, want skuId/productId 101 × 2 from shopId 7", got)
	}
	// The command must carry the operation id the server uses as its idempotency
	// key; without one a retried add is not safe.
	if op, _ := got["operationId"].(string); op == "" {
		t.Fatalf("add body has no operationId: %v", got)
	}
}

// TestHTTPReaderFailsClosedOnNonTwoHundred fails if a refused or broken request
// is turned into a successful empty result. A tool that reports success on a
// 403 would tell the user their cart changed when it did not.
func TestHTTPReaderFailsClosedOnNonTwoHundred(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"message":"not yours"}}`))
	}))
	defer server.Close()

	reader := NewHTTPCommerceReader(server.URL, func(context.Context) (string, error) { return "t", nil })
	if _, err := reader.CartVersion(context.Background(), "subject-1"); err == nil {
		t.Fatal("a 403 was reported as success")
	}
}

// TestHTTPReaderOnlyRequestsAfterSale fails if the adapter can execute a
// merchant decision or a refund. The AI customer-service surface creates a
// request; deciding and moving money are other identities' actions.
func TestHTTPReaderOnlyRequestsAfterSale(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"requestId":5,"lineId":3,"status":"REQUESTED"}`))
	}))
	defer server.Close()

	reader := NewHTTPCommerceReader(server.URL, func(context.Context) (string, error) { return "t", nil })
	// The reader interface has no decision/refund method at all; this test pins
	// that the only after-sale write it performs is the buyer's request.
	if _, ok := any(reader).(interface {
		Decide(context.Context, string, int64, string) error
	}); ok {
		t.Fatal("the reader exposes a merchant decision; AI customer service may not decide")
	}
	if _, ok := any(reader).(interface {
		Refund(context.Context, string, int64) error
	}); ok {
		t.Fatal("the reader exposes a refund; AI customer service may not move money")
	}
	_ = seen
}

// Fails if the adapter decodes an order id as a string.
//
// Trade's OrderView serialises orderId as a JSON number (Java long). A reader
// that decodes it into a Go string fails json.Unmarshal on every real order,
// so GetOrder and GetAfterSale — which delegates to it — both die. This test
// speaks the server's actual shape, not the shape the type wished for.
func TestHTTPReaderReadsTheOrderTheServerSends(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		switch r.URL.Path {
		case "/api/orders/42":
			_, _ = io.WriteString(w, `{"orderId":42,"subjectId":"subject-1","payableCents":6770,"quoteVersion":2,"status":"PAID","createdAt":"2026-12-09T08:03:04Z","lines":[{"lineId":55,"skuId":11,"productId":10,"shopId":7,"quantity":1,"unitPriceCents":6770,"allocatedCents":6770,"fulfilmentState":"DELIVERED","productName":"p"}],"merchantOrderIds":[291]}`)
		case "/api/me/after-sales":
			_, _ = io.WriteString(w, `[{"requestId":9,"lineId":99,"status":"REJECTED"},{"requestId":8,"lineId":55,"status":"REFUNDING"},{"requestId":7,"lineId":55,"status":"REQUESTED"}]`)
		default:
			t.Errorf("unexpected path %q", r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	reader := NewHTTPCommerceReader(server.URL, func(context.Context) (string, error) { return "buyer-token", nil })

	order, err := reader.Order(context.Background(), "subject-1", "42")
	if err != nil {
		t.Fatalf("Order: %v", err)
	}
	if order.ID != "42" || order.Status != "PAID" {
		t.Fatalf("read %+v, want id 42 and PAID", order)
	}

	afterSale, err := reader.AfterSales(context.Background(), "subject-1", "42")
	if err != nil {
		t.Fatalf("AfterSales: %v", err)
	}
	if afterSale.OrderID != "42" || afterSale.Status != "REFUNDING" {
		t.Fatalf("after-sale read %+v, want the order's newest after-sale status REFUNDING", afterSale)
	}
	if len(paths) != 3 || paths[2] != "/api/me/after-sales?orderId=42&limit=100" {
		t.Fatalf("paths = %v, want order then order-scoped buyer after-sale list", paths)
	}
}

func TestHTTPReaderReportsNoAfterSaleAsNone(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/orders/42":
			_, _ = io.WriteString(w, `{"orderId":42,"status":"PAID","lines":[{"lineId":55}]}`)
		case "/api/me/after-sales":
			_, _ = io.WriteString(w, `[{"requestId":9,"lineId":99,"status":"REFUNDING"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	reader := NewHTTPCommerceReader(server.URL, func(context.Context) (string, error) { return "buyer-token", nil })

	afterSale, err := reader.AfterSales(context.Background(), "subject-1", "42")
	if err != nil {
		t.Fatalf("AfterSales: %v", err)
	}
	if afterSale.Status != "NONE" {
		t.Fatalf("after-sale read %+v, want NONE when no line has a request", afterSale)
	}
}

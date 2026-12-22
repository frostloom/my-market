package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// recordingCatalogReader records the CatalogQuery the tools send to the
// catalog read surface and returns a fixed page.
type recordingCatalogReader struct {
	fakeCommerceReader
	query CatalogQuery
	page  CatalogPage
}

func (r *recordingCatalogReader) Catalog(_ context.Context, query CatalogQuery) (CatalogPage, error) {
	r.query = query
	return r.page, nil
}

func newCatalogTools(t *testing.T, reader *recordingCatalogReader) *CommerceTools {
	t.Helper()
	tools, err := NewCommerceTools(CommerceConfig{Reader: reader, Nonces: func() string { return "nonce-catalog" }})
	if err != nil {
		t.Fatalf("NewCommerceTools: %v", err)
	}
	return tools
}

// Fails if search_products filters locally instead of forwarding the catalog
// query, or if obviously invalid paging/filter values reach trade.
func TestSearchProductsForwardsCatalogQueryAndValidates(t *testing.T) {
	reader := &recordingCatalogReader{page: CatalogPage{
		Products: []CommerceProduct{{ID: 101, Name: "模型A", PriceCents: 1990}},
		Total:    5,
	}}
	tools := newCatalogTools(t, reader)
	ctx := context.Background()
	p := principal("subject-1")

	page, err := tools.SearchProducts(ctx, p, CatalogQuery{
		Query: " 模型 ", ShopID: 7, Category: " 家居 ", Kind: "credit", Sort: "PRICE_ASC", Limit: 10, Offset: 20,
	})
	if err != nil {
		t.Fatalf("SearchProducts: %v", err)
	}
	if len(page.Products) != 1 || page.Total != 5 {
		t.Fatalf("page = %+v, want 1 product with total 5", page)
	}
	if reader.query.Query != "模型" || reader.query.Category != "家居" || reader.query.Kind != "CREDIT" || reader.query.Sort != "price_asc" ||
		reader.query.ShopID != 7 || reader.query.Limit != 10 || reader.query.Offset != 20 {
		t.Fatalf("catalog query = %+v", reader.query)
	}

	for name, bad := range map[string]CatalogQuery{
		"negative shop":   {ShopID: -1},
		"negative limit":  {Limit: -1},
		"limit too big":   {Limit: 101},
		"negative offset": {Offset: -1},
		"unknown kind":    {Kind: "UNKNOWN"},
		"unknown sort":    {Sort: "cheapest"},
		"long category":   {Category: strings.Repeat("类", 33)},
	} {
		if _, err := tools.SearchProducts(ctx, p, bad); err == nil {
			t.Fatalf("%s was accepted: %+v", name, bad)
		}
	}
}

// Fails if compare_products reads an old catalog shape or reorders the ids the
// model asked to compare.
func TestCompareProductsUsesCatalogInRequestedOrder(t *testing.T) {
	reader := &recordingCatalogReader{page: CatalogPage{Products: []CommerceProduct{
		{ID: 1, Name: "A", PriceCents: 100},
		{ID: 2, Name: "B", PriceCents: 200},
		{ID: 3, Name: "C", PriceCents: 300},
	}}}
	tools := newCatalogTools(t, reader)
	got, err := tools.CompareProducts(context.Background(), principal("subject-1"), []int64{3, 99, 1})
	if err != nil {
		t.Fatalf("CompareProducts: %v", err)
	}
	if len(got) != 2 || got[0].ID != 3 || got[1].ID != 1 {
		t.Fatalf("compare result = %+v, want products 3 then 1", got)
	}
	if reader.query != (CatalogQuery{}) {
		t.Fatalf("compare catalog query = %+v, want empty query", reader.query)
	}
}

// Fails if the HTTP reader drops catalog filters, ignores X-Total-Count, or
// loses enriched ProductView fields.
func TestHTTPReaderCatalogForwardsQueryAndDecodesEnrichedProduct(t *testing.T) {
	var gotQuery url.Values
	withTotal := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/products" {
			t.Errorf("path = %q, want /api/catalog/products", r.URL.Path)
		}
		gotQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		if withTotal {
			w.Header().Set("X-Total-Count", "42")
		}
		_, _ = io.WriteString(w, `[{"productId":101,"skuId":9001,"shopId":7,"shopName":"店铺甲","name":"模型A","spec":"500ml","category":"AI 权益","aiProduct":true,"entitlementKind":"CREDIT","entitlementPlanRef":"plan-credit-1000","priceCents":1990,"priceVersion":3,"availableStock":5,"productVersion":2}]`)
	}))
	defer server.Close()
	reader := NewHTTPCommerceReader(server.URL, func(context.Context) (string, error) { return "t", nil })

	query := CatalogQuery{Query: "模型", ShopID: 7, Category: "AI 权益", Kind: "CREDIT", Sort: "price_asc", Limit: 10, Offset: 20}
	page, err := reader.Catalog(context.Background(), query)
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	for key, want := range map[string]string{
		"q": "模型", "shopId": "7", "category": "AI 权益", "kind": "CREDIT", "sort": "price_asc", "limit": "10", "offset": "20",
	} {
		if got := gotQuery.Get(key); got != want {
			t.Fatalf("query %s = %q, want %q (all=%v)", key, got, want, gotQuery)
		}
	}
	if page.Total != 42 {
		t.Fatalf("total = %d, want X-Total-Count 42", page.Total)
	}
	if len(page.Products) != 1 {
		t.Fatalf("products = %+v", page.Products)
	}
	product := page.Products[0]
	if product.ID != 101 || product.SKU != 9001 || product.ShopID != 7 || product.ShopName != "店铺甲" ||
		product.Name != "模型A" || product.Spec != "500ml" || product.Category != "AI 权益" || !product.AIProduct ||
		product.EntitlementKind != "CREDIT" || product.EntitlementPlanRef != "plan-credit-1000" ||
		product.PriceCents != 1990 || product.PriceVersion != 3 || product.AvailableStock != 5 ||
		product.ProductVersion != 2 {
		t.Fatalf("decoded product = %+v", product)
	}

	// No X-Total-Count header: Total falls back to the returned length.
	withTotal = false
	page, err = reader.Catalog(context.Background(), CatalogQuery{Offset: 0})
	if err != nil {
		t.Fatalf("Catalog without total header: %v", err)
	}
	if page.Total != 1 {
		t.Fatalf("fallback total = %d, want 1", page.Total)
	}
	if gotQuery.Has("q") || gotQuery.Has("shopId") || gotQuery.Has("category") || gotQuery.Has("kind") || gotQuery.Has("sort") ||
		gotQuery.Has("limit") || gotQuery.Has("offset") {
		t.Fatalf("zero query sent parameters: %v", gotQuery)
	}
}

// Fails if the cart add ignores the catalog's skuId or cannot fall back to the
// product id when the catalog omits it.
func TestHTTPReaderCartAddUsesCatalogSKUWithFallback(t *testing.T) {
	cases := []struct {
		name    string
		catalog string
		wantSKU float64
	}{
		{"catalog sku", `[{"productId":101,"skuId":9001,"shopId":7,"name":"p","priceCents":1990}]`, 9001},
		{"zero sku falls back", `[{"productId":101,"skuId":0,"shopId":7,"name":"p","priceCents":1990}]`, 101},
		{"absent sku falls back", `[{"productId":101,"shopId":7,"name":"p","priceCents":1990}]`, 101},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/api/catalog/products" {
					_, _ = io.WriteString(w, tc.catalog)
					return
				}
				raw, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(raw, &got)
				_, _ = io.WriteString(w, `{"cartVersion":8,"lines":[]}`)
			}))
			defer server.Close()
			reader := NewHTTPCommerceReader(server.URL, func(context.Context) (string, error) { return "t", nil })
			if _, err := reader.ApplyCartChange(context.Background(), "subject-1",
				CartChangeCommand{ProductID: 101, Quantity: 2, CartVersion: 7}); err != nil {
				t.Fatalf("ApplyCartChange: %v", err)
			}
			if got["skuId"] != tc.wantSKU || got["productId"] != float64(101) ||
				got["shopId"] != float64(7) || got["quantity"] != float64(2) {
				t.Fatalf("add body = %v, want skuId %v from catalog", got, tc.wantSKU)
			}
			if op, _ := got["operationId"].(string); op == "" {
				t.Fatalf("add body has no operationId: %v", got)
			}
		})
	}
}

// Fails if the model's catalog filter arguments are misparsed or invalid values
// silently become defaults.
func TestCatalogQueryArgParsesAndRejectsBadValues(t *testing.T) {
	query, err := catalogQueryArg(map[string]any{
		"query": " 模型 ", "shop_id": float64(7), "category": " 家居 ", "kind": "CREDIT", "sort": "price_asc",
		"limit": float64(10), "offset": float64(2),
	})
	if err != nil {
		t.Fatalf("catalogQueryArg: %v", err)
	}
	if query.Query != "模型" || query.ShopID != 7 || query.Category != "家居" || query.Kind != "CREDIT" || query.Sort != "price_asc" ||
		query.Limit != 10 || query.Offset != 2 {
		t.Fatalf("parsed query = %+v", query)
	}
	empty, err := catalogQueryArg(map[string]any{"shop_id": nil})
	if err != nil || empty != (CatalogQuery{}) {
		t.Fatalf("nil optional arg = %+v err=%v, want zero query", empty, err)
	}
	for name, args := range map[string]map[string]any{
		"shop zero":       {"shop_id": float64(0)},
		"shop string":     {"shop_id": "abc"},
		"limit zero":      {"limit": float64(0)},
		"limit too big":   {"limit": float64(101)},
		"limit fraction":  {"limit": float64(1.5)},
		"offset negative": {"offset": float64(-1)},
		"category long":   {"category": strings.Repeat("类", 33)},
	} {
		if _, err := catalogQueryArg(args); err == nil {
			t.Fatalf("%s was accepted: %v", name, args)
		}
	}
}

// Fails if enriched facts are dropped from tool output or the existing
// phrases tests and prompts rely on disappear.
func TestFormatProductsIncludesEnrichedFactsAndTotal(t *testing.T) {
	product := CommerceProduct{
		ID: 101, SKU: 9001, ShopID: 7, ShopName: "店铺甲", Name: "模型A", Spec: "500ml",
		Category:  "AI 权益",
		AIProduct: true, EntitlementKind: "CREDIT", EntitlementPlanRef: "plan-credit-1000",
		PriceCents: 1990, AvailableStock: 5, ProductVersion: 2,
	}
	text := formatProducts([]CommerceProduct{product}, "没有找到匹配的商品。")
	for _, want := range []string{
		"商品 101", "价格 19.90 元", "店铺 7", "店铺甲", "规格 500ml",
		"品类 AI 权益", "CREDIT", "plan-credit-1000", "AI 商品", "库存 5", "商品版本 2",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("formatted product %q missing %q", text, want)
		}
	}
	pageText := formatProductPage(CatalogPage{Products: []CommerceProduct{product}, Total: 5}, CatalogQuery{Limit: 1}, "没有找到匹配的商品。")
	if !strings.Contains(pageText, "共 5 件商品") {
		t.Fatalf("paged output does not expose total: %q", pageText)
	}
	plain := formatProductPage(CatalogPage{Products: []CommerceProduct{product}, Total: 1}, CatalogQuery{}, "没有找到匹配的商品。")
	if strings.Contains(plain, "共 ") {
		t.Fatalf("unpaged single-page output should stay concise: %q", plain)
	}
}

// Fails if the model is not told the catalog filters or the compare facts.
func TestCommerceToolDefinitionsExposeCatalogFilters(t *testing.T) {
	var search, compare *Tool
	for _, def := range commerceToolDefinitions() {
		switch def.Function.Name {
		case commerceSearchProducts:
			copied := def
			search = &copied
		case commerceCompareProducts:
			copied := def
			compare = &copied
		}
	}
	if search == nil || compare == nil {
		t.Fatal("search_products or compare_products definition missing")
	}
	props, _ := search.Function.Parameters["properties"].(map[string]any)
	for _, key := range []string{"query", "shop_id", "category", "kind", "sort", "limit", "offset"} {
		if props[key] == nil {
			t.Fatalf("search_products missing property %q: %v", key, props)
		}
	}
	kind, _ := props["kind"].(map[string]any)["enum"].([]string)
	if len(kind) != 3 {
		t.Fatalf("kind enum = %v", kind)
	}
	sort, _ := props["sort"].(map[string]any)["enum"].([]string)
	if len(sort) != 4 {
		t.Fatalf("sort enum = %v", sort)
	}
	for _, word := range []string{"价格", "库存", "店铺", "规格", "权益"} {
		if !strings.Contains(compare.Function.Description, word) {
			t.Fatalf("compare description %q missing %q", compare.Function.Description, word)
		}
	}
}

// Fails if runCommerceRead does not forward catalog filters or does not include
// the total count when results are paged.
func TestCommerceSearchToolForwardsFiltersAndShowsTotal(t *testing.T) {
	fake, server := newTestTrade(t)
	runtime, err := NewCommerceRuntime(server.URL, testBuyerJWT("subject-1"))
	if err != nil {
		t.Fatalf("NewCommerceRuntime: %v", err)
	}
	out, err := runCommerceRead(context.Background(), runtime, commerceSearchProducts, map[string]any{
		"query": "模型", "shop_id": float64(7), "kind": "CREDIT", "sort": "price_asc",
		"limit": float64(1), "offset": float64(2),
	})
	if err != nil {
		t.Fatalf("runCommerceRead: %v", err)
	}
	fake.mu.Lock()
	queries := append([]map[string]string(nil), fake.catalogQueries...)
	fake.mu.Unlock()
	if len(queries) != 1 {
		t.Fatalf("catalog queries = %v", queries)
	}
	for key, want := range map[string]string{
		"q": "模型", "shopId": "7", "kind": "CREDIT", "sort": "price_asc", "limit": "1", "offset": "2",
	} {
		if queries[0][key] != want {
			t.Fatalf("forwarded %s = %q, want %q (all=%v)", key, queries[0][key], want, queries[0])
		}
	}
	for _, want := range []string{"商品 101", "价格 19.90 元", "店铺 7", "店铺甲", "规格 500ml", "权益 CREDIT", "AI 商品", "库存 5", "商品版本 3"} {
		if !strings.Contains(out, want) {
			t.Fatalf("search output %q missing %q", out, want)
		}
	}
	if !strings.Contains(out, "共 ") {
		t.Fatalf("paged search output missing total: %q", out)
	}
}

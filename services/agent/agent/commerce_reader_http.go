// commerce_reader_http 把 AI 客服的工具层接到 Java trade-service 的 HTTP API。
//
// 为什么需要它：`commerce_tools.go` 的受控工具面只有 `CommerceReader` 接口，
// 进程里没有实现，所以"AI 推荐 → 确认 → 加购物车"和"AI 售后"只能停在单测。
// 这个适配器是运行时的那个实现。
//
// 身份：买家是已验证的 Keycloak `sub`（见 docs/specs/identity-workspace-model.md：
// AI 的 `tenant_id` 只是 workspace，绝不是商城买家）。适配器把主体的 bearer
// 从 `TokenSource` 取来放进 `Authorization`，绝不把主体写进请求体——trade 从
// 令牌读买家，请求体里的 `subjectId` 会被忽略。
//
// 边界：售后只创建申请（POST after-sales）。商户决定和退款是商户与平台运营的
// 身份，AI 客服没有这两个方法，也就无法调用。
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// TokenSource yields the bearer for the buyer the tool call is acting for.
// It is a function, not a stored string, because the token is short-lived and
// the caller (the chat handler) is the only place that knows which session's
// verified subject the current turn belongs to.
type TokenSource func(ctx context.Context) (string, error)

// HTTPCommerceReader is the trade-service-backed CommerceReader.
type HTTPCommerceReader struct {
	base  string
	token TokenSource
	cli   *http.Client
}

// NewHTTPCommerceReader builds the adapter. It fails closed without a base URL
// or a token source: an adapter that could not authenticate would turn every
// call into a 401 that the tool layer would report as a failure the user cannot
// fix.
func NewHTTPCommerceReader(baseURL string, token TokenSource) *HTTPCommerceReader {
	return &HTTPCommerceReader{
		base:  strings.TrimRight(baseURL, "/"),
		token: token,
		cli:   &http.Client{Timeout: 8 * time.Second},
	}
}

// do performs one authenticated request and decodes a 2xx JSON body.
func (r *HTTPCommerceReader) do(ctx context.Context, method, path string, body any, out any) error {
	_, err := r.doRequest(ctx, method, path, body, out)
	return err
}

// doRequest is do that also returns the response headers, for endpoints whose
// metadata (such as X-Total-Count) is not part of the JSON body.
func (r *HTTPCommerceReader) doRequest(ctx context.Context, method, path string, body any, out any) (http.Header, error) {
	if r.token == nil {
		return nil, fmt.Errorf("%w: no token source", errCommerceUpstream)
	}
	token, err := r.token(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: buyer token: %w", errCommerceUpstream, err)
	}
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("%w: empty buyer token", errCommerceUpstream)
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("%w: encode: %w", errCommerceUpstream, err)
		}
		reader = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(ctx, method, r.base+path, reader)
	if err != nil {
		return nil, fmt.Errorf("%w: request: %w", errCommerceUpstream, err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := r.cli.Do(request)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errCommerceUpstream, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("%w: read: %w", errCommerceUpstream, err)
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		message, _ := errorEnvelopeMessage(raw)
		return nil, &commerceUpstreamError{
			Method: method, Path: path, Status: response.StatusCode,
			Message: message, Body: truncateResponseBody(raw),
		}
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return nil, fmt.Errorf("%w: decode %s: %w", errCommerceUpstream, path, err)
		}
	}
	return response.Header, nil
}

// errorEnvelopeMessage extracts the domain message from trade's JSON error
// envelope. Other bodies stay in the detail field and are never shown to buyers.
func errorEnvelopeMessage(raw []byte) (string, bool) {
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &envelope) == nil && strings.TrimSpace(envelope.Error.Message) != "" {
		return strings.TrimSpace(envelope.Error.Message), true
	}
	return "", false
}

func truncateResponseBody(raw []byte) string {
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) > 512 {
		trimmed = trimmed[:512]
	}
	return trimmed
}

// cartView is the subset of trade's cart the tool layer reads.
type cartView struct {
	CartVersion int64 `json:"cartVersion"`
	Lines       []struct {
		SKU      int64 `json:"skuId"`
		Quantity int64 `json:"quantity"`
	} `json:"lines"`
}

// CartLine is one line as the tool layer sees it.
type CartLine struct {
	SKU      int64
	Quantity int64
}

// Cart reads the buyer's cart lines. It exists so a caller can prove an add
// actually created the line it previewed; the cart version alone moves for
// reasons that have nothing to do with the line.
func (r *HTTPCommerceReader) Cart(ctx context.Context) ([]CartLine, error) {
	var view cartView
	if err := r.do(ctx, http.MethodGet, "/api/cart", nil, &view); err != nil {
		return nil, err
	}
	lines := make([]CartLine, 0, len(view.Lines))
	for _, line := range view.Lines {
		lines = append(lines, CartLine{SKU: line.SKU, Quantity: line.Quantity})
	}
	return lines, nil
}

// CartVersion returns the buyer's current cart version.
func (r *HTTPCommerceReader) CartVersion(ctx context.Context, _ string) (int64, error) {
	var view cartView
	if err := r.do(ctx, http.MethodGet, "/api/cart", nil, &view); err != nil {
		return 0, err
	}
	return view.CartVersion, nil
}

// CartSnapshot reads the version and line quantities in one request so a
// multi-step preview binds the exact baseline it may restore.
func (r *HTTPCommerceReader) CartSnapshot(ctx context.Context, _ string) (CartSnapshot, error) {
	var view cartView
	if err := r.do(ctx, http.MethodGet, "/api/cart", nil, &view); err != nil {
		return CartSnapshot{}, err
	}
	lines := make([]CartLine, 0, len(view.Lines))
	for _, line := range view.Lines {
		lines = append(lines, CartLine{SKU: line.SKU, Quantity: line.Quantity})
	}
	return CartSnapshot{Version: view.CartVersion, Lines: lines}, nil
}

// SetCartLineQuantity restores one cart line during multi-step compensation.
// PATCH quantity 0 removes the line on Trade.
func (r *HTTPCommerceReader) SetCartLineQuantity(ctx context.Context, _ string, skuID, quantity int64) (string, error) {
	if skuID <= 0 || quantity < 0 {
		return "", commerceUserErrorf("商品 ID 和数量必须是正整数")
	}
	var view cartView
	path := "/api/cart/lines/" + strconv.FormatInt(skuID, 10)
	if err := r.do(ctx, http.MethodPatch, path, map[string]any{"quantity": quantity}, &view); err != nil {
		return "", err
	}
	return strconv.FormatInt(view.CartVersion, 10), nil
}

// ApplyCartChange adds the previewed quantity and returns the cart version the
// server answered with.
//
// The add request needs sku, product and shop. The tool's CartChangeCommand
// names only the product id; the offer's shop and sku are read from trade's
// published catalog, falling back to the product id when skuId is absent. It
// never guesses a shop: a product not in the catalog is an error.
func (r *HTTPCommerceReader) ApplyCartChange(ctx context.Context, _ string, cmd CartChangeCommand) (string, error) {
	product, err := r.catalogProduct(ctx, cmd.ProductID)
	if err != nil {
		return "", err
	}
	sku := product.SKU
	if sku == 0 {
		sku = cmd.ProductID
	}
	body := map[string]any{
		// Trade's AddLineRequest is (skuId, productId, shopId, quantity,
		// operationId). Any other spelling decodes to null and the server
		// defaults it to 0, which silently adds a zero-price line instead of
		// failing — so the names are pinned by a test.
		"skuId":     sku,
		"productId": cmd.ProductID,
		"shopId":    product.ShopID,
		"quantity":  cmd.Quantity,
		// The operation id is the server's idempotency key. It is derived from
		// the confirmed command so a retry after an unknown outcome converges
		// instead of adding twice.
		"operationId": fmt.Sprintf("agent-cart-%d-%d-%d", cmd.ProductID, cmd.Quantity, cmd.CartVersion),
	}
	if strings.TrimSpace(cmd.OperationID) != "" {
		body["operationId"] = cmd.OperationID
	}
	var view cartView
	if err := r.do(ctx, http.MethodPost, "/api/cart/lines", body, &view); err != nil {
		return "", err
	}
	return strconv.FormatInt(view.CartVersion, 10), nil
}

// catalogProductView mirrors trade's ProductView as served by the catalog API.
type catalogProductView struct {
	ProductID          int64  `json:"productId"`
	SKUID              int64  `json:"skuId"`
	ShopID             int64  `json:"shopId"`
	ShopName           string `json:"shopName"`
	Name               string `json:"name"`
	Spec               string `json:"spec"`
	Category           string `json:"category"`
	AIProduct          bool   `json:"aiProduct"`
	EntitlementKind    string `json:"entitlementKind"`
	EntitlementPlanRef string `json:"entitlementPlanRef"`
	PriceCents         int64  `json:"priceCents"`
	PriceVersion       int64  `json:"priceVersion"`
	AvailableStock     int64  `json:"availableStock"`
	ProductVersion     int64  `json:"productVersion"`
}

// Catalog returns one page of the published products the tool layer may
// recommend. Filters and sorting are executed by trade's catalog read model;
// the write path re-reads the offer for the chosen product rather than trusting
// a model-supplied shop or sku.
func (r *HTTPCommerceReader) Catalog(ctx context.Context, query CatalogQuery) (CatalogPage, error) {
	values := url.Values{}
	if q := strings.TrimSpace(query.Query); q != "" {
		values.Set("q", q)
	}
	if query.ShopID > 0 {
		values.Set("shopId", strconv.FormatInt(query.ShopID, 10))
	}
	if category := strings.TrimSpace(query.Category); category != "" {
		values.Set("category", category)
	}
	if kind := strings.TrimSpace(query.Kind); kind != "" {
		values.Set("kind", kind)
	}
	if sort := strings.TrimSpace(query.Sort); sort != "" {
		values.Set("sort", sort)
	}
	if query.Limit > 0 {
		values.Set("limit", strconv.Itoa(query.Limit))
	}
	if query.Offset > 0 {
		values.Set("offset", strconv.Itoa(query.Offset))
	}
	path := "/api/catalog/products"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var products []catalogProductView
	header, err := r.doRequest(ctx, http.MethodGet, path, nil, &products)
	if err != nil {
		return CatalogPage{}, err
	}
	out := make([]CommerceProduct, 0, len(products))
	for _, product := range products {
		out = append(out, product.commerceProduct())
	}
	total := len(out)
	if raw := strings.TrimSpace(header.Get("X-Total-Count")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			total = n
		}
	}
	return CatalogPage{Products: out, Total: total}, nil
}

// CommerceProduct is one published product.
type CommerceProduct struct {
	ID                 int64  `json:"id"`
	SKU                int64  `json:"skuId,omitempty"`
	ShopID             int64  `json:"shopId"`
	ShopName           string `json:"shopName,omitempty"`
	Name               string `json:"name"`
	Spec               string `json:"spec,omitempty"`
	Category           string `json:"category,omitempty"`
	AIProduct          bool   `json:"aiProduct,omitempty"`
	EntitlementKind    string `json:"entitlementKind,omitempty"`
	EntitlementPlanRef string `json:"entitlementPlanRef,omitempty"`
	PriceCents         int64  `json:"priceCents"`
	PriceVersion       int64  `json:"priceVersion,omitempty"`
	AvailableStock     int64  `json:"availableStock"`
	ProductVersion     int64  `json:"productVersion,omitempty"`
}

func (p catalogProductView) commerceProduct() CommerceProduct {
	return CommerceProduct{
		ID:                 p.ProductID,
		SKU:                p.SKUID,
		ShopID:             p.ShopID,
		ShopName:           p.ShopName,
		Name:               p.Name,
		Spec:               p.Spec,
		Category:           p.Category,
		AIProduct:          p.AIProduct,
		EntitlementKind:    p.EntitlementKind,
		EntitlementPlanRef: p.EntitlementPlanRef,
		PriceCents:         p.PriceCents,
		PriceVersion:       p.PriceVersion,
		AvailableStock:     p.AvailableStock,
		ProductVersion:     p.ProductVersion,
	}
}

// Product reads one published offer by product id from the catalog detail
// endpoint. Unknown or unsellable products are reported as a user-facing error.
func (r *HTTPCommerceReader) Product(ctx context.Context, productID int64) (CommerceProduct, error) {
	if productID <= 0 {
		return CommerceProduct{}, commerceUserErrorf("商品 ID 必须是正整数")
	}
	var view catalogProductView
	err := r.do(ctx, http.MethodGet, "/api/catalog/products/"+strconv.FormatInt(productID, 10), nil, &view)
	if err != nil {
		var upstream *commerceUpstreamError
		if errors.As(err, &upstream) && upstream.Status == http.StatusNotFound {
			return CommerceProduct{}, commerceUserErrorf("商品 %d 不存在或暂不可售", productID)
		}
		return CommerceProduct{}, err
	}
	if view.ProductID == productID {
		return view.commerceProduct(), nil
	}
	// Older trade deployments and test doubles only serve the list endpoint;
	// fall back to scanning the published catalog when detail is absent.
	page, err := r.Catalog(ctx, CatalogQuery{})
	if err != nil {
		return CommerceProduct{}, err
	}
	for _, product := range page.Products {
		if product.ID == productID {
			return product, nil
		}
	}
	return CommerceProduct{}, commerceUserErrorf("商品 %d 不存在或暂不可售", productID)
}

// catalogProduct returns the published offer by product id. The write path
// re-reads the offer from trade rather than trusting model-supplied shop or sku.
func (r *HTTPCommerceReader) catalogProduct(ctx context.Context, productID int64) (CommerceProduct, error) {
	return r.Product(ctx, productID)
}

// Order reads one of the buyer's orders.
//
// Trade's OrderView serialises orderId as a JSON number (a Java long). The
// decoder reads it as a number and formats it, because decoding it into a Go
// string fails json.Unmarshal on every real order — and AfterSales delegates
// here, so both read tools would be dead while their unit tests, which never
// call Order, stayed green.
func (r *HTTPCommerceReader) Order(ctx context.Context, _ string, orderID string) (CommerceOrder, error) {
	view, err := r.orderView(ctx, orderID)
	if err != nil {
		return CommerceOrder{}, err
	}
	return CommerceOrder{ID: strconv.FormatInt(view.OrderID, 10), Status: view.Status}, nil
}

// orderView is trade's OrderView subset used by order and after-sale reads.
type orderView struct {
	OrderID int64  `json:"orderId"`
	Status  string `json:"status"`
	Lines   []struct {
		LineID int64 `json:"lineId"`
	} `json:"lines"`
}

func (r *HTTPCommerceReader) orderView(ctx context.Context, orderID string) (orderView, error) {
	var view orderView
	if err := r.do(ctx, http.MethodGet, "/api/orders/"+url.PathEscape(orderID), nil, &view); err != nil {
		return orderView{}, err
	}
	return view, nil
}

// Coupons reads the buyer's coupon instances from trade's welfare endpoint.
// Trade answers {coupons:[{couponId,status,title}],offers:[...]}; the tool layer
// only reports held coupons, so offers are ignored.
func (r *HTTPCommerceReader) Coupons(ctx context.Context, subjectID string) ([]CommerceCoupon, error) {
	var view struct {
		Coupons []struct {
			CouponID int64  `json:"couponId"`
			Status   string `json:"status"`
			Title    string `json:"title"`
		} `json:"coupons"`
	}
	if err := r.do(ctx, http.MethodGet, "/api/me/coupons", nil, &view); err != nil {
		return nil, err
	}
	out := make([]CommerceCoupon, 0, len(view.Coupons))
	for _, coupon := range view.Coupons {
		out = append(out, CommerceCoupon{ID: coupon.CouponID, SubjectID: subjectID, Status: coupon.Status, Title: coupon.Title})
	}
	return out, nil
}

// AfterSales reads the after-sale state of one order.
//
// Trade files after-sale requests against order lines and serves the buyer's
// requests newest first on /api/me/after-sales (entries carry lineId, not
// orderId). The reader matches the order's line ids against that list and
// reports the newest request's status, or NONE when no line has a request.
func (r *HTTPCommerceReader) AfterSales(ctx context.Context, _ string, orderID string) (CommerceAfterSale, error) {
	order, err := r.orderView(ctx, orderID)
	if err != nil {
		return CommerceAfterSale{}, err
	}
	var entries []struct {
		LineID int64  `json:"lineId"`
		Status string `json:"status"`
	}
	path := "/api/me/after-sales?orderId=" + strconv.FormatInt(order.OrderID, 10) + "&limit=100"
	if err := r.do(ctx, http.MethodGet, path, nil, &entries); err != nil {
		return CommerceAfterSale{}, err
	}
	lineIDs := make(map[int64]struct{}, len(order.Lines))
	for _, line := range order.Lines {
		lineIDs[line.LineID] = struct{}{}
	}
	status := "NONE"
	for _, entry := range entries {
		if _, ok := lineIDs[entry.LineID]; ok {
			status = entry.Status
			break
		}
	}
	return CommerceAfterSale{OrderID: strconv.FormatInt(order.OrderID, 10), Status: status}, nil
}

// RequestAfterSale files the buyer's after-sale request against one line.
//
// It is the only after-sale write on this adapter: trade's decision and refund
// endpoints take a merchant or platform-operator identity that the AI customer
// service does not hold, so they are absent rather than reachable.
func (r *HTTPCommerceReader) RequestAfterSale(ctx context.Context, _ string, cmd AfterSaleCommand) (string, error) {
	body := map[string]any{
		"quantity":    cmd.Quantity,
		"reason":      cmd.Reason,
		"operationId": cmd.OperationID,
	}
	var view struct {
		RequestID int64 `json:"requestId"`
	}
	path := "/api/orders/lines/" + strconv.FormatInt(cmd.LineID, 10) + "/after-sales"
	if err := r.do(ctx, http.MethodPost, path, body, &view); err != nil {
		return "", err
	}
	return strconv.FormatInt(view.RequestID, 10), nil
}

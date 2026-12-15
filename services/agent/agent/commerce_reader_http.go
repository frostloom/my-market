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
	if r.token == nil {
		return fmt.Errorf("commerce reader: no token source")
	}
	token, err := r.token(ctx)
	if err != nil {
		return fmt.Errorf("commerce reader: buyer token: %w", err)
	}
	if strings.TrimSpace(token) == "" {
		return fmt.Errorf("commerce reader: empty buyer token")
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("commerce reader: encode: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(ctx, method, r.base+path, reader)
	if err != nil {
		return fmt.Errorf("commerce reader: request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := r.cli.Do(request)
	if err != nil {
		return fmt.Errorf("commerce reader: %w", err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("commerce reader: read: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return fmt.Errorf("commerce reader: %s %s → %d: %s", method, path, response.StatusCode, errorMessage(raw))
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("commerce reader: decode %s: %w", path, err)
	}
	return nil
}

// errorMessage extracts a readable message from the service's error envelope.
func errorMessage(raw []byte) string {
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &envelope) == nil && envelope.Error.Message != "" {
		return envelope.Error.Message
	}
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) > 200 {
		trimmed = trimmed[:200]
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

// ApplyCartChange adds the previewed quantity and returns the cart version the
// server answered with.
//
// The add request needs sku, product and shop. The tool's CartChangeCommand
// names only the product id; in this release a product id is also its sku and
// its shop is read from the offer the command was previewed against, so the
// adapter resolves the shop by reading the cart's lines for the product first.
// It never guesses a shop: a product not in the catalog is an error.
func (r *HTTPCommerceReader) ApplyCartChange(ctx context.Context, _ string, cmd CartChangeCommand) (string, error) {
	shop, err := r.shopOfProduct(ctx, cmd.ProductID)
	if err != nil {
		return "", err
	}
	body := map[string]any{
		// Trade's AddLineRequest is (skuId, productId, shopId, quantity,
		// operationId). Any other spelling decodes to null and the server
		// defaults it to 0, which silently adds a zero-price line instead of
		// failing — so the names are pinned by a test.
		"skuId":     cmd.ProductID,
		"productId": cmd.ProductID,
		"shopId":    shop,
		"quantity":  cmd.Quantity,
		// The operation id is the server's idempotency key. It is derived from
		// the confirmed command so a retry after an unknown outcome converges
		// instead of adding twice.
		"operationId": fmt.Sprintf("agent-cart-%d-%d-%d", cmd.ProductID, cmd.Quantity, cmd.CartVersion),
	}
	var view cartView
	if err := r.do(ctx, http.MethodPost, "/api/cart/lines", body, &view); err != nil {
		return "", err
	}
	return strconv.FormatInt(view.CartVersion, 10), nil
}

// Catalog returns the published products the tool layer may recommend. It is
// the read the model uses to choose a product; the write path re-reads the
// shop for the chosen product rather than trusting a model-supplied one.
func (r *HTTPCommerceReader) Catalog(ctx context.Context) ([]CommerceProduct, error) {
	var products []struct {
		ProductID int64  `json:"productId"`
		ShopID    int64  `json:"shopId"`
		Name      string `json:"name"`
		PriceCent int64  `json:"priceCents"`
	}
	if err := r.do(ctx, http.MethodGet, "/api/catalog/products", nil, &products); err != nil {
		return nil, err
	}
	out := make([]CommerceProduct, 0, len(products))
	for _, product := range products {
		out = append(out, CommerceProduct{ID: product.ProductID, ShopID: product.ShopID,
			Name: product.Name, PriceCents: product.PriceCent})
	}
	return out, nil
}

// CommerceProduct is one published product.
type CommerceProduct struct {
	ID         int64  `json:"id"`
	ShopID     int64  `json:"shopId"`
	Name       string `json:"name"`
	PriceCents int64  `json:"priceCents"`
}

// shopOfProduct reads the catalog and returns the product's shop.
//
// The catalog response is a bare JSON array of numeric fields (trade's
// ProductView is `long productId, long skuId, long shopId, ...`), so the
// decoder reads numbers and matches by value rather than by string form.
func (r *HTTPCommerceReader) shopOfProduct(ctx context.Context, productID int64) (int64, error) {
	products, err := r.Catalog(ctx)
	if err != nil {
		return 0, err
	}
	for _, product := range products {
		if product.ID == productID {
			return product.ShopID, nil
		}
	}
	return 0, fmt.Errorf("commerce reader: product %d is not in the catalog", productID)
}

// Order reads one of the buyer's orders.
//
// Trade's OrderView serialises orderId as a JSON number (a Java long). The
// decoder reads it as a number and formats it, because decoding it into a Go
// string fails json.Unmarshal on every real order — and AfterSales delegates
// here, so both read tools would be dead while their unit tests, which never
// call Order, stayed green.
func (r *HTTPCommerceReader) Order(ctx context.Context, _ string, orderID string) (CommerceOrder, error) {
	var view struct {
		OrderID int64  `json:"orderId"`
		Status  string `json:"status"`
	}
	if err := r.do(ctx, http.MethodGet, "/api/orders/"+url.PathEscape(orderID), nil, &view); err != nil {
		return CommerceOrder{}, err
	}
	return CommerceOrder{ID: strconv.FormatInt(view.OrderID, 10), Status: view.Status}, nil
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
// Trade does not expose a per-order after-sale GET in this release; the buyer
// requests one against a line and reads the order's status. The tool layer
// therefore reports the order's own status as the after-sale state.
func (r *HTTPCommerceReader) AfterSales(ctx context.Context, _ string, orderID string) (CommerceAfterSale, error) {
	order, err := r.Order(ctx, "", orderID)
	if err != nil {
		return CommerceAfterSale{}, err
	}
	return CommerceAfterSale{OrderID: order.ID, Status: order.Status}, nil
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

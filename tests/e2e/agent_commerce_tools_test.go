//go:build e2e_agent_commerce

// AI 客服的受控商城工具跨语言 E2E（Plan 4 Task 5 Step 5）。
//
// 它证明的不是"工具函数能算对 token"——那是单测的事；它证明的是：AI 客服的
// 工具层经由真实 HTTP 调用 Java trade-service，能在真实 Keycloak 主体下
//   - 读到买家的购物车版本；
//   - 经 Preview→Confirm 把一件商品加进购物车，且服务端的购物车版本真的前进；
//   - 同一确认令牌重放第二次被拒（一次性）；
//   - 经 Preview→Confirm 对一条已支付订单行创建售后申请，且 trade 真的返回
//     了 request id（状态是 REQUESTED，不是已退款）。
//
// 身份：买家是已验证的 Keycloak `sub`（见 docs/specs/identity-workspace-model.md）。
// 令牌由浏览器流程取得，绝不把 AI 的 tenant 当买家。
//
// 需要真实栈：trade-service、Keycloak、一个可登录买家、一条已支付订单行。
//
//	go test -tags e2e_agent_commerce ./tests/e2e/... -run TestAgentCommerceToolsDriveTrade -v
//
// 环境：
//
//	MARKET_E2E_TRADE_URL       trade-service，例如 http://127.0.0.1:18092
//	MARKET_E2E_BUYER_TOKEN     买家 bearer（必填；由浏览器流程取得）
//	MARKET_E2E_AFTERSALE_LINE_ID  一条属于该买家、可申请售后的订单行 id
//	MARKET_E2E_ORDER_ID           该买家的一条已支付订单 id（读取工具用；可选）
package e2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/services/agent/agent"
)

// subjectOf reads the verified subject (`sub`) from a bearer without trusting
// any other claim. The stack has already verified the token; this only names
// the buyer for the tool layer's binding.
func subjectOf(t *testing.T, token string) string {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("bearer is not a JWT")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode claims: %v", err)
	}
	var claims struct {
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil || claims.Sub == "" {
		t.Fatalf("bearer has no sub: %v", err)
	}
	return claims.Sub
}

func TestAgentCommerceToolsDriveTrade(t *testing.T) {
	tradeURL := os.Getenv("MARKET_E2E_TRADE_URL")
	token := os.Getenv("MARKET_E2E_BUYER_TOKEN")
	if tradeURL == "" || token == "" {
		t.Skip("MARKET_E2E_TRADE_URL and MARKET_E2E_BUYER_TOKEN are required")
	}
	subject := subjectOf(t, token)
	principal := authcontext.Principal{SubjectID: subject, Issuer: "e2e", Audience: "my-market-api"}
	ctx := context.Background()

	// Build the reader exactly as the agent runtime does: the caller's bearer.
	reader := agent.NewHTTPCommerceReader(tradeURL, func(context.Context) (string, error) { return token, nil })
	tools, err := agent.NewCommerceTools(agent.CommerceConfig{Reader: reader})
	if err != nil {
		t.Fatalf("NewCommerceTools: %v", err)
	}

	version, err := reader.CartVersion(ctx, subject)
	if err != nil {
		t.Fatalf("CartVersion: %v", err)
	}

	// Pick a real published product rather than a hardcoded id: the catalog is
	// deployment data, and a test that names a fixed product only runs on the
	// stack that happened to seed it.
	page, err := reader.Catalog(ctx, agent.CatalogQuery{})
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if len(page.Products) == 0 {
		t.Skip("the catalog is empty: nothing to add")
	}
	offer := page.Products[0]
	product := offer.ID
	sku := offer.SKU
	if sku == 0 {
		sku = product
	}
	quantityOf := func(lines []agent.CartLine, sku int64) int64 {
		for _, line := range lines {
			if line.SKU == sku {
				return line.Quantity
			}
		}
		return 0
	}
	before, err := reader.Cart(ctx)
	if err != nil {
		t.Fatalf("Cart before add: %v", err)
	}

	// Cart: preview → confirm → the server's cart really has the line the user
	// approved. Asserting the line (sku + quantity), not just the cart version:
	// the version moves for unrelated reasons, and a body with the wrong field
	// names adds a zero-sku line while still moving the version.
	cmd := agent.CartChangeCommand{ProductID: product, Quantity: 1, CartVersion: version}
	preview, err := tools.PreviewCartChange(ctx, principal, cmd)
	if err != nil {
		t.Fatalf("PreviewCartChange: %v", err)
	}
	if _, err := tools.ConfirmCartChange(ctx, principal, preview.Token, cmd); err != nil {
		t.Fatalf("ConfirmCartChange: %v", err)
	}
	afterLines, err := reader.Cart(ctx)
	if err != nil {
		t.Fatalf("Cart after add: %v", err)
	}
	if got, want := quantityOf(afterLines, sku), quantityOf(before, sku)+1; got != want {
		t.Fatalf("cart line for sku %d is %d, want %d (lines: %+v)", sku, got, want, afterLines)
	}
	// Replaying the same token must be refused: one preview, one execution.
	if _, err := tools.ConfirmCartChange(ctx, principal, preview.Token, cmd); err == nil {
		t.Fatal("the cart token was redeemed twice")
	}

	// The read tools against the same real order: GetOrder decodes trade's
	// numeric orderId (a Java long), and GetAfterSale delegates to it. A reader
	// that typed the id as a string failed every real order while its unit
	// tests stayed green — this is the live proof that it now reads one.
	if orderID := os.Getenv("MARKET_E2E_ORDER_ID"); orderID != "" {
		order, err := tools.GetOrder(ctx, principal, orderID)
		if err != nil {
			t.Fatalf("GetOrder(%s): %v", orderID, err)
		}
		if order.ID != orderID {
			t.Fatalf("GetOrder read id %q, want %q", order.ID, orderID)
		}
		if order.Status == "" {
			t.Fatalf("GetOrder read no status: %+v", order)
		}
		afterSaleState, err := tools.GetAfterSale(ctx, principal, orderID)
		if err != nil {
			t.Fatalf("GetAfterSale(%s): %v", orderID, err)
		}
		if afterSaleState.OrderID != orderID {
			t.Fatalf("GetAfterSale read %+v, want order %s", afterSaleState, orderID)
		}
		t.Logf("read order %s (status %s) and its after-sale state %s", order.ID, order.Status, afterSaleState.Status)
	}

	// After-sale: preview → confirm → trade created a REQUESTED request.
	lineID := os.Getenv("MARKET_E2E_AFTERSALE_LINE_ID")
	if lineID == "" {
		t.Skip("MARKET_E2E_AFTERSALE_LINE_ID is not set: no paid line to file against")
	}
	line, err := strconv.ParseInt(lineID, 10, 64)
	if err != nil {
		t.Fatalf("MARKET_E2E_AFTERSALE_LINE_ID is not a number: %v", err)
	}
	afterSale := agent.AfterSaleCommand{
		LineID:      line,
		Quantity:    1,
		Reason:      "端到端测试：AI 售后只创建申请",
		OperationID: "e2e-agent-aftersale-" + strconv.FormatInt(version, 10),
	}
	asPreview, err := tools.PreviewAfterSaleRequest(ctx, principal, afterSale)
	if err != nil {
		t.Fatalf("PreviewAfterSaleRequest: %v", err)
	}
	requestID, err := tools.ConfirmAfterSaleRequest(ctx, principal, asPreview.Token, afterSale)
	if err != nil {
		t.Fatalf("ConfirmAfterSaleRequest: %v", err)
	}
	if requestID == "" {
		t.Fatal("trade created no after-sale request")
	}
	t.Logf("filed after-sale request %s against line %d", requestID, line)
}

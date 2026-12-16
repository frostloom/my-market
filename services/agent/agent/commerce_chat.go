// commerce_chat 把受控商城工具接入 AI 客服对话循环：只读工具即时执行，写工具
// 先预览并保存 ConfirmationToken，待用户确认后再消费一次令牌执行。
//
// 买家身份只来自本轮请求的 X-Buyer-Authorization（见 commerce_runtime.go）。
// 模型给出的 subject/shop/price 都不是身份或价格；执行层按令牌里的主体调用
// trade-service，最终由商城重新校验。
package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/frostloom/my-market/libs/go/authcontext"
)

const (
	commerceSearchProducts   = "search_products"
	commerceCompareProducts  = "compare_products"
	commerceGetOrder         = "get_order"
	commerceGetAfterSale     = "get_after_sale"
	commerceGetCoupons       = "get_coupons"
	commerceAddToCart        = "add_to_cart"
	commerceRequestAfterSale = "request_after_sale"
)

var errCommerceUnavailable = errors.New(commerceUnavailable())

var commerceReadToolNames = map[string]bool{
	commerceSearchProducts:  true,
	commerceCompareProducts: true,
	commerceGetOrder:        true,
	commerceGetAfterSale:    true,
	commerceGetCoupons:      true,
}

var commerceWriteToolNames = map[string]bool{
	commerceAddToCart:        true,
	commerceRequestAfterSale: true,
}

func isCommerceReadTool(name string) bool  { return commerceReadToolNames[name] }
func isCommerceWriteTool(name string) bool { return commerceWriteToolNames[name] }
func isCommerceTool(name string) bool      { return isCommerceReadTool(name) || isCommerceWriteTool(name) }

// commerceToolDefinitions are exposed to the LLM only when the turn carries a
// verified buyer bearer and the deployment configured trade-service.
func commerceToolDefinitions() []Tool {
	return []Tool{
		commerceToolDef(commerceSearchProducts, "搜索已发布商品目录；query 为商品名称关键词，留空返回全部商品。",
			map[string]any{"query": map[string]any{"type": "string", "description": "商品名称关键词，可留空"}}, nil),
		commerceToolDef(commerceCompareProducts, "按商品 ID 比较已发布商品的价格和名称。",
			map[string]any{"product_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "要比较的商品 ID 列表"}}, []string{"product_ids"}),
		commerceToolDef(commerceGetOrder, "查询当前买家一笔订单的状态。",
			map[string]any{"order_id": map[string]any{"type": "string", "description": "订单号"}}, []string{"order_id"}),
		commerceToolDef(commerceGetAfterSale, "查询当前买家一笔订单的售后状态。",
			map[string]any{"order_id": map[string]any{"type": "string", "description": "订单号"}}, []string{"order_id"}),
		commerceToolDef(commerceGetCoupons, "查询当前买家持有的优惠券。",
			map[string]any{}, nil),
		commerceToolDef(commerceAddToCart, "把指定商品加入当前买家购物车；只生成预览，用户确认后才执行。",
			map[string]any{
				"product_id": map[string]any{"type": "integer", "description": "商品 ID"},
				"quantity":   map[string]any{"type": "integer", "description": "增加数量，正整数"},
			}, []string{"product_id", "quantity"}),
		commerceToolDef(commerceRequestAfterSale, "为当前买家一条已支付订单行提交售后申请；只生成预览，用户确认后才执行，创建申请不会直接退款。",
			map[string]any{
				"line_id":  map[string]any{"type": "integer", "description": "订单行 ID"},
				"quantity": map[string]any{"type": "integer", "description": "申请售后数量，正整数"},
				"reason":   map[string]any{"type": "string", "description": "售后原因"},
			}, []string{"line_id", "quantity", "reason"}),
	}
}

func commerceToolDef(name, description string, properties map[string]any, required []string) Tool {
	params := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		params["required"] = required
	}
	var tool Tool
	tool.Type = "function"
	tool.Function.Name = name
	tool.Function.Description = description
	tool.Function.Parameters = params
	return tool
}

// availableTools returns the billing toolbox plus the commerce tools when this
// turn has a buyer identity.
func (h *Handler) availableTools(ctx context.Context) []Tool {
	tools := h.billingTools(ctx)
	if commerceRuntimeFrom(ctx) != nil {
		tools = append(tools, commerceToolDefinitions()...)
	}
	return tools
}

// billingTools exposes workspace billing tools only for legacy key/admin
// sessions or a Keycloak workspace member whose role allows AI use. A plain
// Keycloak buyer has no workspace and therefore gets commerce tools only.
func (h *Handler) billingTools(ctx context.Context) []Tool {
	if h.tb == nil {
		return nil
	}
	identity, ok := requestIdentityFrom(ctx)
	if !ok || !identity.JWT {
		return h.tb.All()
	}
	if identity.WorkspaceAccess == nil || !identity.WorkspaceAccess.CanUseAI {
		return nil
	}
	if identity.WorkspaceAccess.CanViewBilling {
		return h.tb.All()
	}
	return h.tb.ReadOnly()
}

func (h *Handler) billingToolAllowed(ctx context.Context, name string) bool {
	if h.tb == nil {
		return false
	}
	tool := h.tb.tools[name]
	if tool == nil {
		return false
	}
	identity, ok := requestIdentityFrom(ctx)
	if !ok || !identity.JWT {
		return true
	}
	if identity.WorkspaceAccess == nil || !identity.WorkspaceAccess.CanUseAI {
		return false
	}
	if tool.confirm && !identity.WorkspaceAccess.CanViewBilling {
		return false
	}
	return true
}

const commerceEnabledPrompt = `【商城工具】本轮已携带买家身份，可使用 search_products、compare_products、get_order、get_after_sale、get_coupons 只读工具，以及 add_to_cart、request_after_sale 写工具。商品、订单、优惠券、购物车和售后数据只用工具返回；写工具只生成预览，用户明确回复确认后才执行。`

const commerceUnavailablePrompt = `【商城工具】本轮没有携带商城买家登录令牌，商城工具不可用。用户要求购物车、订单、优惠券或售后操作时，说明需要以商城买家身份登录后再试，不要编造结果。`

func (h *Handler) commercePrompt(ctx context.Context) string {
	if h.commerceBaseURL == "" {
		return ""
	}
	if commerceRuntimeFrom(ctx) != nil {
		return commerceEnabledPrompt
	}
	return commerceUnavailablePrompt
}

// buyerSubjectFromToken names the buyer for the tool layer's binding. Trade
// verifies the token on every call; this only reads the sub claim to bind the
// confirmation token to the same subject.
func buyerSubjectFromToken(token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", errors.New("买家令牌格式无效")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		raw, err = base64.URLEncoding.DecodeString(parts[1])
	}
	if err != nil {
		return "", errors.New("买家令牌格式无效")
	}
	var claims struct {
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil || strings.TrimSpace(claims.Sub) == "" {
		return "", errors.New("买家令牌缺少 subject")
	}
	return claims.Sub, nil
}

func commercePrincipal(runtime *CommerceRuntime) (authcontext.Principal, error) {
	if runtime == nil {
		return authcontext.Principal{}, errCommerceUnavailable
	}
	subject, err := buyerSubjectFromToken(runtime.token)
	if err != nil {
		return authcontext.Principal{}, err
	}
	return authcontext.Principal{SubjectID: subject, Issuer: "agent", Audience: "my-market-api"}, nil
}

// runCommerceRead executes one read tool and formats the result for the LLM.
func runCommerceRead(ctx context.Context, runtime *CommerceRuntime, name string, args map[string]any) (string, error) {
	principal, err := commercePrincipal(runtime)
	if err != nil {
		return "", err
	}
	tools := runtime.Tools()
	switch name {
	case commerceSearchProducts:
		products, err := tools.SearchProducts(ctx, principal, stringArg(args, "query"))
		if err != nil {
			return "", err
		}
		return formatProducts(products, "没有找到匹配的商品。"), nil
	case commerceCompareProducts:
		ids, err := int64SliceArg(args, "product_ids")
		if err != nil || len(ids) == 0 {
			return "", errors.New("请提供要比较的商品 ID 列表")
		}
		products, err := tools.CompareProducts(ctx, principal, ids)
		if err != nil {
			return "", err
		}
		return formatProducts(products, "没有找到这些商品 ID 对应的已发布商品。"), nil
	case commerceGetOrder:
		orderID := strings.TrimSpace(stringArg(args, "order_id"))
		if orderID == "" {
			return "", errors.New("请提供订单号")
		}
		order, err := tools.GetOrder(ctx, principal, orderID)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("订单 %s：状态 %s。", order.ID, order.Status), nil
	case commerceGetAfterSale:
		orderID := strings.TrimSpace(stringArg(args, "order_id"))
		if orderID == "" {
			return "", errors.New("请提供订单号")
		}
		afterSale, err := tools.GetAfterSale(ctx, principal, orderID)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("订单 %s 的售后状态：%s。", afterSale.OrderID, afterSale.Status), nil
	case commerceGetCoupons:
		coupons, err := tools.GetCoupons(ctx, principal)
		if err != nil {
			return "", err
		}
		if len(coupons) == 0 {
			return "当前没有优惠券。", nil
		}
		lines := make([]string, 0, len(coupons))
		for _, coupon := range coupons {
			label := coupon.Title
			if label == "" {
				label = "优惠券"
			}
			lines = append(lines, fmt.Sprintf("优惠券 %d：%s（状态 %s）", coupon.ID, label, coupon.Status))
		}
		return strings.Join(lines, "\n"), nil
	default:
		return "", fmt.Errorf("未知商城读工具 %s", name)
	}
}

func formatProducts(products []CommerceProduct, empty string) string {
	if len(products) == 0 {
		return empty
	}
	lines := make([]string, 0, len(products))
	for _, product := range products {
		lines = append(lines, fmt.Sprintf("商品 %d：%s，价格 %.2f 元，店铺 %d",
			product.ID, product.Name, float64(product.PriceCents)/100, product.ShopID))
	}
	return strings.Join(lines, "\n")
}

// previewCommerceWrite resolves the model's request against live trade state
// and returns the resolved args, preview text and confirmation token.
func previewCommerceWrite(ctx context.Context, runtime *CommerceRuntime, name string, args map[string]any) (map[string]any, string, string, error) {
	principal, err := commercePrincipal(runtime)
	if err != nil {
		return nil, "", "", err
	}
	tools := runtime.Tools()
	switch name {
	case commerceAddToCart:
		productID, okProduct := int64Arg(args, "product_id")
		quantity, okQuantity := int64Arg(args, "quantity")
		if !okProduct || !okQuantity || productID <= 0 || quantity <= 0 {
			return nil, "", "", errors.New("商品 ID 和数量必须是正整数")
		}
		version, err := tools.Reader().CartVersion(ctx, principal.SubjectID)
		if err != nil {
			return nil, "", "", err
		}
		cmd := CartChangeCommand{ProductID: productID, Quantity: quantity, CartVersion: version}
		preview, err := tools.PreviewCartChange(ctx, principal, cmd)
		if err != nil {
			return nil, "", "", err
		}
		resolved := map[string]any{"product_id": productID, "quantity": quantity, "cart_version": version}
		return resolved, preview.Preview, preview.Token, nil
	case commerceRequestAfterSale:
		lineID, okLine := int64Arg(args, "line_id")
		quantity, okQuantity := int64Arg(args, "quantity")
		reason := strings.TrimSpace(stringArg(args, "reason"))
		if !okLine || !okQuantity || lineID <= 0 || quantity <= 0 {
			return nil, "", "", errors.New("订单行 ID 和数量必须是正整数")
		}
		if reason == "" {
			return nil, "", "", errors.New("请填写售后原因")
		}
		cmd := AfterSaleCommand{
			LineID: lineID, Quantity: quantity, Reason: reason,
			OperationID: "agent-aftersale-" + randHex(8),
		}
		preview, err := tools.PreviewAfterSaleRequest(ctx, principal, cmd)
		if err != nil {
			return nil, "", "", err
		}
		resolved := map[string]any{
			"line_id": lineID, "quantity": quantity, "reason": reason, "operation_id": cmd.OperationID,
		}
		return resolved, preview.Preview, preview.Token, nil
	default:
		return nil, "", "", fmt.Errorf("未知商城写工具 %s", name)
	}
}

// confirmCommerceWrite consumes the stored confirmation token and executes the
// previewed command with the confirming request's verified buyer.
func confirmCommerceWrite(ctx context.Context, runtime *CommerceRuntime, pa *pendingAction) (string, error) {
	principal, err := commercePrincipal(runtime)
	if err != nil {
		return "", err
	}
	tools := runtime.Tools()
	switch pa.Tool {
	case commerceAddToCart:
		productID, _ := int64Arg(pa.Args, "product_id")
		quantity, _ := int64Arg(pa.Args, "quantity")
		version, _ := int64Arg(pa.Args, "cart_version")
		cmd := CartChangeCommand{ProductID: productID, Quantity: quantity, CartVersion: version}
		updated, err := tools.ConfirmCartChange(ctx, principal, pa.CommerceToken, cmd)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("已加入购物车：商品 %d 数量 %d（购物车版本 %s）。", productID, quantity, updated), nil
	case commerceRequestAfterSale:
		lineID, _ := int64Arg(pa.Args, "line_id")
		quantity, _ := int64Arg(pa.Args, "quantity")
		cmd := AfterSaleCommand{
			LineID: lineID, Quantity: quantity,
			Reason: stringArg(pa.Args, "reason"), OperationID: stringArg(pa.Args, "operation_id"),
		}
		requestID, err := tools.ConfirmAfterSaleRequest(ctx, principal, pa.CommerceToken, cmd)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("已提交售后申请，申请编号 %s（状态 REQUESTED）；这只创建申请，不会直接退款。", requestID), nil
	default:
		return "", fmt.Errorf("未知商城写工具 %s", pa.Tool)
	}
}

func stringArg(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return value
}

func int64Arg(args map[string]any, key string) (int64, bool) {
	switch v := args[key].(type) {
	case float64:
		if math.Trunc(v) != v {
			return 0, false
		}
		return int64(v), true
	case int:
		return int64(v), true
	case int64:
		return v, true
	case json.Number:
		n, err := v.Int64()
		return n, err == nil
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}

func int64SliceArg(args map[string]any, key string) ([]int64, error) {
	raw, ok := args[key]
	if !ok {
		return nil, errors.New("missing " + key)
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, errors.New("invalid " + key)
	}
	out := make([]int64, 0, len(items))
	for _, item := range items {
		n, ok := int64Arg(map[string]any{"v": item}, "v")
		if !ok {
			return nil, errors.New("invalid " + key)
		}
		out = append(out, n)
	}
	return out, nil
}

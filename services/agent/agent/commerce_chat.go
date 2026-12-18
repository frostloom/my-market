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
	"time"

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
		commerceToolDef(commerceSearchProducts, "搜索已发布商品目录；支持关键词、店铺、权益类型筛选与排序分页，返回价格、店铺、规格、库存等实时信息。",
			map[string]any{
				"query":   map[string]any{"type": "string", "description": "商品名称/规格/店铺关键词，可留空"},
				"shop_id": map[string]any{"type": "integer", "description": "店铺 ID，可选，正整数"},
				"kind": map[string]any{"type": "string", "enum": []string{"NONE", "CREDIT", "SUBSCRIPTION"},
					"description": "权益类型，可选"},
				"sort": map[string]any{"type": "string", "enum": []string{"default", "newest", "price_asc", "price_desc"},
					"description": "排序方式，可选"},
				"limit":  map[string]any{"type": "integer", "description": "每页数量，1 到 100，可选"},
				"offset": map[string]any{"type": "integer", "description": "偏移量，非负整数，可选"},
			}, nil),
		commerceToolDef(commerceCompareProducts, "按商品 ID 比较已发布商品的价格、库存、店铺、规格和权益。",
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
// turn has a buyer identity, with replaced local tools filtered out and remote
// subagent skills appended when enabled.
func (h *Handler) availableTools(ctx context.Context) []Tool {
	tools := h.billingTools(ctx)
	if commerceRuntimeFrom(ctx) != nil {
		tools = append(tools, commerceToolDefinitions()...)
	}
	if h.subagentsEnabled && h.subagents != nil {
		replaced := h.subagents.ReplacedLocalTools()
		filtered := make([]Tool, 0, len(tools))
		for _, tool := range tools {
			if replaced[tool.Function.Name] {
				continue
			}
			filtered = append(filtered, tool)
		}
		for _, tool := range h.subagents.Tools() {
			agentID, skillID, ok := h.subagents.ToolTarget(tool.Function.Name)
			if !ok {
				continue
			}
			skill, ok := h.subagents.skillDefinition(agentID, skillID)
			if !ok {
				continue
			}
			if skillRequiresCommerceBuyer(skill) && commerceRuntimeFrom(ctx) == nil {
				continue
			}
			if isBillingTool(skill.ReplacesLocalTool) && !h.billingRemoteToolAllowed(ctx, skill.ReplacesLocalTool) {
				continue
			}
			filtered = append(filtered, tool)
		}
		tools = filtered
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
	if identity.WorkspaceAccess == nil {
		return h.tb.publicKnowledgeTools()
	}
	if !identity.WorkspaceAccess.CanUseAI {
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
	if identity.WorkspaceAccess == nil {
		return !tool.confirm && tool.name == platformKnowledgeToolName && h.tb.knowledge != nil
	}
	if !identity.WorkspaceAccess.CanUseAI {
		return false
	}
	if tool.confirm && !identity.WorkspaceAccess.CanViewBilling {
		return false
	}
	return true
}

const commerceEnabledPrompt = `【商城工具】本轮已携带买家身份，可使用商城只读工具（search_products、compare_products、get_order、get_after_sale、get_coupons，或已注册并替代它们的商城子 Agent 工具），以及 add_to_cart、request_after_sale 写工具（或已注册并替代它们的商城子 Agent 写工具；确认令牌与动作状态由子 Agent 保管）。
- 推荐：用商品搜索工具（search_products 或对应子 Agent 工具）按用户预算/用途筛选（query、shop_id、kind、sort、limit、offset）；只推荐本轮工具返回的商品，不编造目录条目；有 2 个及以上候选时先比较商品；摘要价格、店铺、规格/权益、库存；用户条件不足时先问一个简短澄清问题；结果给出总数时可按 offset/limit 继续翻页。
- 规则问答：平台、购物、支付、优惠券、售后规则使用当前可用的平台规则知识工具（本地 search_platform_knowledge 或已注册规则子 Agent），并按当前端的输出规则决定是否标注资料编号；余额、订单、库存、价格和资格只用本轮实时工具返回。
- 写操作：add_to_cart 只在用户选定商品或明确要求时调用；预览不是执行，用户在操作卡片中确认后才执行、可暂停/恢复/取消（灰度兼容期也可回复「确认」或「取消」）；可同时存在多个待确认卡片；预览 5 分钟内有效，购物车版本变化即失效，失效后需重新预览；不声称订单、支付或退款已完成；request_after_sale 只创建售后申请。
- 默认简洁回答。`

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
		return "", commerceUserErrorf("买家令牌格式无效，请重新登录后再试")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		raw, err = base64.URLEncoding.DecodeString(parts[1])
	}
	if err != nil {
		return "", commerceUserErrorf("买家令牌格式无效，请重新登录后再试")
	}
	var claims struct {
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil || strings.TrimSpace(claims.Sub) == "" {
		return "", commerceUserErrorf("买家令牌无效，请重新登录后再试")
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
		query, err := catalogQueryArg(args)
		if err != nil {
			return "", err
		}
		page, err := tools.SearchProducts(ctx, principal, query)
		if err != nil {
			return "", err
		}
		return formatProductPage(page, query, "没有找到匹配的商品。"), nil
	case commerceCompareProducts:
		ids, err := int64SliceArg(args, "product_ids")
		if err != nil || len(ids) == 0 {
			return "", commerceUserErrorf("请提供要比较的商品 ID 列表")
		}
		products, err := tools.CompareProducts(ctx, principal, ids)
		if err != nil {
			return "", err
		}
		return formatProducts(products, "没有找到这些商品 ID 对应的已发布商品。"), nil
	case commerceGetOrder:
		orderID := strings.TrimSpace(stringArg(args, "order_id"))
		if orderID == "" {
			return "", commerceUserErrorf("请提供订单号")
		}
		order, err := tools.GetOrder(ctx, principal, orderID)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("订单 %s：状态 %s。", order.ID, order.Status), nil
	case commerceGetAfterSale:
		orderID := strings.TrimSpace(stringArg(args, "order_id"))
		if orderID == "" {
			return "", commerceUserErrorf("请提供订单号")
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

func catalogQueryArg(args map[string]any) (CatalogQuery, error) {
	query := CatalogQuery{
		Query: strings.TrimSpace(stringArg(args, "query")),
		Kind:  strings.TrimSpace(stringArg(args, "kind")),
		Sort:  strings.TrimSpace(stringArg(args, "sort")),
	}
	if raw, ok := args["shop_id"]; ok && raw != nil {
		n, valid := int64Arg(args, "shop_id")
		if !valid || n <= 0 {
			return CatalogQuery{}, commerceUserErrorf("shop_id 必须是正整数")
		}
		query.ShopID = n
	}
	if raw, ok := args["limit"]; ok && raw != nil {
		n, valid := int64Arg(args, "limit")
		if !valid || n < 1 || n > 100 {
			return CatalogQuery{}, commerceUserErrorf("limit 必须是 1 到 100 之间的整数")
		}
		query.Limit = int(n)
	}
	if raw, ok := args["offset"]; ok && raw != nil {
		n, valid := int64Arg(args, "offset")
		if !valid || n < 0 {
			return CatalogQuery{}, commerceUserErrorf("offset 必须是非负整数")
		}
		query.Offset = int(n)
	}
	return query, nil
}

// FormatProductList formats products for a tool result using the same buyer-facing
// wording as the main agent's local commerce read tools.
func FormatProductList(products []CommerceProduct, empty string) string {
	return formatProducts(products, empty)
}

// FormatCatalogPage formats a catalog page for a tool result using the same
// buyer-facing wording as the main agent's local commerce read tools.
func FormatCatalogPage(page CatalogPage, query CatalogQuery, empty string) string {
	return formatProductPage(page, query, empty)
}

func formatProducts(products []CommerceProduct, empty string) string {
	if len(products) == 0 {
		return empty
	}
	lines := make([]string, 0, len(products))
	for _, product := range products {
		var b strings.Builder
		fmt.Fprintf(&b, "商品 %d：%s，价格 %.2f 元，店铺 %d", product.ID, product.Name, float64(product.PriceCents)/100, product.ShopID)
		if product.ShopName != "" {
			fmt.Fprintf(&b, "（%s）", product.ShopName)
		}
		if product.Spec != "" {
			fmt.Fprintf(&b, "，规格 %s", product.Spec)
		}
		if product.EntitlementKind != "" {
			if product.EntitlementPlanRef != "" {
				fmt.Fprintf(&b, "，权益 %s（%s）", product.EntitlementKind, product.EntitlementPlanRef)
			} else {
				fmt.Fprintf(&b, "，权益 %s", product.EntitlementKind)
			}
		}
		if product.AIProduct {
			b.WriteString("，AI 商品")
		}
		fmt.Fprintf(&b, "，库存 %d", product.AvailableStock)
		if product.ProductVersion > 0 {
			fmt.Fprintf(&b, "，商品版本 %d", product.ProductVersion)
		}
		lines = append(lines, b.String())
	}
	return strings.Join(lines, "\n")
}

func formatProductPage(page CatalogPage, query CatalogQuery, empty string) string {
	text := formatProducts(page.Products, empty)
	if page.Total > len(page.Products) || query.Limit > 0 || query.Offset > 0 {
		if len(page.Products) == 0 {
			return fmt.Sprintf("%s共 %d 件商品。", text, page.Total)
		}
		return fmt.Sprintf("%s\n共 %d 件商品，当前返回 %d 件（offset=%d）。", text, page.Total, len(page.Products), query.Offset)
	}
	return text
}

// CommerceWritePreview is the result of validating a proposed commerce write
// against live trade state. Token is the opaque single-use confirmation token.
type CommerceWritePreview struct {
	Args      map[string]any
	Preview   string
	Token     string
	ExpiresAt time.Time
}

// PreviewCommerceWrite resolves a proposed commerce write against live trade
// state. It is shared by the main agent's local path and the commerce subagent
// so both produce identical validation, previews and confirmation bindings.
func PreviewCommerceWrite(ctx context.Context, tools *CommerceTools, principal authcontext.Principal, name string, args map[string]any) (CommerceWritePreview, error) {
	if tools == nil {
		return CommerceWritePreview{}, errCommerceUnavailable
	}
	switch name {
	case commerceAddToCart:
		productID, okProduct := int64Arg(args, "product_id")
		quantity, okQuantity := int64Arg(args, "quantity")
		if !okProduct || !okQuantity || productID <= 0 || quantity <= 0 {
			return CommerceWritePreview{}, commerceUserErrorf("商品 ID 和数量必须是正整数")
		}
		product, err := catalogProductForPreview(ctx, tools, productID)
		if err != nil {
			return CommerceWritePreview{}, err
		}
		if product.AvailableStock <= 0 {
			return CommerceWritePreview{}, commerceUserErrorf("商品 %d 当前无库存", productID)
		}
		if quantity > product.AvailableStock {
			return CommerceWritePreview{}, commerceUserErrorf("商品 %d 库存不足，当前可售 %d 件", productID, product.AvailableStock)
		}
		version, err := tools.Reader().CartVersion(ctx, principal.SubjectID)
		if err != nil {
			return CommerceWritePreview{}, err
		}
		cmd := CartChangeCommand{ProductID: productID, Quantity: quantity, CartVersion: version}
		preview, err := tools.PreviewCartChange(ctx, principal, cmd)
		if err != nil {
			return CommerceWritePreview{}, err
		}
		previewText := preview.Preview
		if strings.TrimSpace(product.Name) != "" {
			previewText = fmt.Sprintf("%s商品：%s，当前库存 %d 件。", previewText, product.Name, product.AvailableStock)
		}
		resolved := map[string]any{"product_id": productID, "quantity": quantity, "cart_version": version}
		return CommerceWritePreview{Args: resolved, Preview: previewText, Token: preview.Token, ExpiresAt: preview.ExpiresAt}, nil
	case commerceRequestAfterSale:
		lineID, okLine := int64Arg(args, "line_id")
		quantity, okQuantity := int64Arg(args, "quantity")
		reason := strings.TrimSpace(stringArg(args, "reason"))
		if !okLine || !okQuantity || lineID <= 0 || quantity <= 0 {
			return CommerceWritePreview{}, commerceUserErrorf("订单行 ID 和数量必须是正整数")
		}
		if reason == "" {
			return CommerceWritePreview{}, commerceUserErrorf("请填写售后原因")
		}
		cmd := AfterSaleCommand{
			LineID: lineID, Quantity: quantity, Reason: reason,
			OperationID: "agent-aftersale-" + randHex(8),
		}
		preview, err := tools.PreviewAfterSaleRequest(ctx, principal, cmd)
		if err != nil {
			return CommerceWritePreview{}, err
		}
		resolved := map[string]any{
			"line_id": lineID, "quantity": quantity, "reason": reason, "operation_id": cmd.OperationID,
		}
		return CommerceWritePreview{Args: resolved, Preview: preview.Preview, Token: preview.Token, ExpiresAt: preview.ExpiresAt}, nil
	default:
		return CommerceWritePreview{}, fmt.Errorf("未知商城写工具 %s", name)
	}
}

// catalogProductForPreview resolves the exact published offer before parking a
// cart preview. The detail surface is preferred; a CatalogReader fallback keeps
// in-process readers working without trusting the model's product fields.
func catalogProductForPreview(ctx context.Context, tools *CommerceTools, productID int64) (CommerceProduct, error) {
	if detail, ok := tools.Reader().(CatalogProductReader); ok {
		return detail.Product(ctx, productID)
	}
	catalog, ok := tools.Reader().(CatalogReader)
	if !ok {
		return CommerceProduct{}, commerceUserErrorf("暂时无法确认商品信息，请稍后重试")
	}
	page, err := catalog.Catalog(ctx, CatalogQuery{Limit: 100})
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

// previewCommerceWrite resolves the model's request against live trade state
// and returns the resolved args, preview text, confirmation token and expiry.
func previewCommerceWrite(ctx context.Context, runtime *CommerceRuntime, name string, args map[string]any) (map[string]any, string, string, time.Time, error) {
	principal, err := commercePrincipal(runtime)
	if err != nil {
		return nil, "", "", time.Time{}, err
	}
	preview, err := PreviewCommerceWrite(ctx, runtime.Tools(), principal, name, args)
	if err != nil {
		return nil, "", "", time.Time{}, err
	}
	return preview.Args, preview.Preview, preview.Token, preview.ExpiresAt, nil
}

// ConfirmCommerceWrite consumes the confirmation token and executes the
// previewed command. The token and resolved args are owned by the caller; the
// subagent calls this directly with its own tools and buyer principal.
func ConfirmCommerceWrite(ctx context.Context, tools *CommerceTools, principal authcontext.Principal, tool, token string, args map[string]any) (string, error) {
	if tools == nil {
		return "", errCommerceUnavailable
	}
	switch tool {
	case commerceAddToCart:
		productID, _ := int64Arg(args, "product_id")
		quantity, _ := int64Arg(args, "quantity")
		version, _ := int64Arg(args, "cart_version")
		cmd := CartChangeCommand{ProductID: productID, Quantity: quantity, CartVersion: version}
		updated, err := tools.ConfirmCartChange(ctx, principal, token, cmd)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("已加入购物车：商品 %d 数量 %d（购物车版本 %s）。", productID, quantity, updated), nil
	case commerceRequestAfterSale:
		lineID, _ := int64Arg(args, "line_id")
		quantity, _ := int64Arg(args, "quantity")
		cmd := AfterSaleCommand{
			LineID: lineID, Quantity: quantity,
			Reason: stringArg(args, "reason"), OperationID: stringArg(args, "operation_id"),
		}
		requestID, err := tools.ConfirmAfterSaleRequest(ctx, principal, token, cmd)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("已提交售后申请，申请编号 %s（状态 REQUESTED）；这只创建申请，不会直接退款。", requestID), nil
	default:
		return "", fmt.Errorf("未知商城写工具 %s", tool)
	}
}

// confirmCommerceWrite consumes the stored confirmation token and executes the
// previewed command with the confirming request's verified buyer.
func confirmCommerceWrite(ctx context.Context, runtime *CommerceRuntime, pa *pendingAction) (string, error) {
	principal, err := commercePrincipal(runtime)
	if err != nil {
		return "", err
	}
	return ConfirmCommerceWrite(ctx, runtime.Tools(), principal, pa.Tool, pa.CommerceToken, pa.Args)
}

func stringArg(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return value
}

func int64Arg(args map[string]any, key string) (int64, bool) {
	switch v := args[key].(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v || v < math.MinInt64 || v >= float64(math.MaxInt64) {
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

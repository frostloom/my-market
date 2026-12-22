// Package commerce implements the commerce A2A subagent.
//
// It owns product search/compare, order, after-sale and coupon reads, plus the
// two buyer write skills (add_to_cart, request_after_sale). Every call acts for
// the buyer whose bearer the main agent forwards on the internal request
// header; the bearer is never placed in task inputs, artifacts, task metadata
// or audit events. Write skills preview against live trade state and return a
// confirmation artifact; confirmation tokens and action state stay inside the
// subagent and are advanced through actions/decide.
package commerce

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/pkg/a2a"
	"github.com/frostloom/my-market/services/agent/agent"
)

const (
	AgentID = "commerce"

	SkillSearchProducts  = "commerce.search_products"
	SkillCompareProducts = "commerce.compare_products"
	SkillGetOrder        = "commerce.get_order"
	SkillGetAfterSale    = "commerce.get_after_sale"
	SkillGetCoupons      = "commerce.get_coupons"

	ArtifactProducts  = "commerce_products"
	ArtifactOrder     = "commerce_order"
	ArtifactAfterSale = "commerce_after_sale"
	ArtifactCoupons   = "commerce_coupons"
)

var productOutputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required": []string{
		"product_id", "sku_id", "shop_id", "shop_name", "name", "spec", "category",
		"ai_product", "entitlement_kind", "entitlement_plan_ref",
		"price_cents", "price_version", "available_stock", "product_version",
	},
	"properties": map[string]any{
		"product_id":           map[string]any{"type": "integer"},
		"sku_id":               map[string]any{"type": "integer"},
		"shop_id":              map[string]any{"type": "integer"},
		"shop_name":            map[string]any{"type": "string"},
		"name":                 map[string]any{"type": "string"},
		"spec":                 map[string]any{"type": "string"},
		"category":             map[string]any{"type": "string"},
		"ai_product":           map[string]any{"type": "boolean"},
		"entitlement_kind":     map[string]any{"type": "string"},
		"entitlement_plan_ref": map[string]any{"type": "string"},
		"price_cents":          map[string]any{"type": "integer"},
		"price_version":        map[string]any{"type": "integer"},
		"available_stock":      map[string]any{"type": "integer"},
		"product_version":      map[string]any{"type": "integer"},
	},
}

var productsOutputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"summary", "total", "products"},
	"properties": map[string]any{
		"summary":  map[string]any{"type": "string"},
		"total":    map[string]any{"type": "integer"},
		"products": map[string]any{"type": "array", "items": productOutputSchema},
	},
}

var orderOutputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"summary", "order_id", "status"},
	"properties": map[string]any{
		"summary":  map[string]any{"type": "string"},
		"order_id": map[string]any{"type": "string"},
		"status":   map[string]any{"type": "string"},
	},
}

var couponsOutputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"summary", "coupons"},
	"properties": map[string]any{
		"summary": map[string]any{"type": "string"},
		"coupons": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"coupon_id", "status", "title"},
				"properties": map[string]any{
					"coupon_id": map[string]any{"type": "integer"},
					"status":    map[string]any{"type": "string"},
					"title":     map[string]any{"type": "string"},
				},
			},
		},
	},
}

var searchInputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"properties": map[string]any{
		"query":    map[string]any{"type": "string", "maxLength": 256},
		"shop_id":  map[string]any{"type": "integer"},
		"category": map[string]any{"type": "string", "maxLength": 32},
		"kind":     map[string]any{"type": "string", "enum": []string{"NONE", "CREDIT", "SUBSCRIPTION"}},
		"sort":     map[string]any{"type": "string", "enum": []string{"default", "newest", "price_asc", "price_desc"}},
		"limit":    map[string]any{"type": "integer"},
		"offset":   map[string]any{"type": "integer"},
	},
}

var compareInputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"product_ids"},
	"properties": map[string]any{
		"product_ids": map[string]any{
			"type":  "array",
			"items": map[string]any{"type": "integer"},
		},
	},
}

var orderInputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"order_id"},
	"properties": map[string]any{
		"order_id": map[string]any{"type": "string", "minLength": 1, "maxLength": 64},
	},
}

var couponsInputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"properties":           map[string]any{},
}

// Service executes the commerce skills against trade-service.
type Service struct {
	tools   *agent.CommerceTools
	actions ActionStore
	events  EventRecorder
	now     func() time.Time
}

// Config wires the commerce subagent. Zero values use in-memory stores suitable
// for tests; production passes a shared secret, Redis token/action stores and
// an audit event recorder.
type Config struct {
	TradeURL string
	Secret   []byte
	Usage    agent.TokenUsage
	Actions  ActionStore
	Events   EventRecorder
	Now      func() time.Time
}

type Option func(*Config)

func WithConfirmationSecret(secret []byte) Option {
	return func(cfg *Config) { cfg.Secret = append([]byte(nil), secret...) }
}

func WithTokenUsage(usage agent.TokenUsage) Option {
	return func(cfg *Config) { cfg.Usage = usage }
}

func WithActionStore(store ActionStore) Option {
	return func(cfg *Config) { cfg.Actions = store }
}

func WithEventRecorder(recorder EventRecorder) Option {
	return func(cfg *Config) { cfg.Events = recorder }
}

func WithNow(now func() time.Time) Option {
	return func(cfg *Config) { cfg.Now = now }
}

// NewService builds the commerce subagent backed by tradeURL with in-memory
// action/token stores.
func NewService(tradeURL string) (*Service, error) {
	return NewServiceWithOptions(tradeURL)
}

// NewServiceWithOptions builds the commerce subagent and applies wiring
// options.
func NewServiceWithOptions(tradeURL string, opts ...Option) (*Service, error) {
	cfg := Config{TradeURL: tradeURL}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return NewServiceWithConfig(cfg)
}

// NewServiceWithConfig builds the commerce subagent with explicit shared
// state and audit dependencies.
func NewServiceWithConfig(cfg Config) (*Service, error) {
	base := strings.TrimSpace(cfg.TradeURL)
	if base == "" {
		return nil, errors.New("commerce subagent: COMMERCE_TRADE_URL is required")
	}
	reader := agent.NewHTTPCommerceReader(base, func(ctx context.Context) (string, error) {
		token, ok := a2a.BuyerTokenFromContext(ctx)
		if !ok {
			return "", errors.New("买家登录令牌缺失")
		}
		return token, nil
	})
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	tools, err := agent.NewCommerceTools(agent.CommerceConfig{
		Reader: reader,
		Secret: cfg.Secret,
		Usage:  cfg.Usage,
		Now:    now,
	})
	if err != nil {
		return nil, err
	}
	actions := cfg.Actions
	if actions == nil {
		actions = NewMemoryActionStore()
	}
	return &Service{tools: tools, actions: actions, events: cfg.Events, now: now}, nil
}

// Card returns the Agent Card for the commerce subagent.
func (s *Service) Card(baseURL string) a2a.AgentCard {
	return a2a.AgentCard{
		ProtocolVersion: a2a.ProtocolVersion,
		ID:              AgentID,
		Name:            AgentID,
		Description:     "查询当前买家的商城信息，并预览、确认购物车与售后申请操作",
		Version:         "1.0.0",
		URL:             baseURL,
		Skills: []a2a.Skill{
			{
				ID:                SkillSearchProducts,
				Name:              "search_products",
				Description:       "搜索已发布商品目录，支持关键词、品类、店铺、权益类型筛选与排序分页，返回价格、店铺、规格、库存等实时信息",
				DisplayName:       "商品搜索",
				RunningLabel:      "正在查询商品",
				InputSchema:       searchInputSchema,
				OutputSchema:      productsOutputSchema,
				NeedsReasoning:    false,
				CancelPolicy:      "cancellable",
				ConfirmationLevel: 1,
				ReplacesLocalTool: "search_products",
			},
			{
				ID:                SkillCompareProducts,
				Name:              "compare_products",
				Description:       "按商品 ID 比较已发布商品的价格、库存、店铺、规格和权益",
				DisplayName:       "商品比较",
				RunningLabel:      "正在比较商品",
				InputSchema:       compareInputSchema,
				OutputSchema:      productsOutputSchema,
				NeedsReasoning:    false,
				CancelPolicy:      "cancellable",
				ConfirmationLevel: 1,
				ReplacesLocalTool: "compare_products",
			},
			{
				ID:                SkillGetOrder,
				Name:              "get_order",
				Description:       "查询当前买家一笔订单的状态",
				DisplayName:       "订单查询",
				RunningLabel:      "正在查询订单",
				InputSchema:       orderInputSchema,
				OutputSchema:      orderOutputSchema,
				NeedsReasoning:    false,
				CancelPolicy:      "cancellable",
				ConfirmationLevel: 1,
				ReplacesLocalTool: "get_order",
			},
			{
				ID:                SkillGetAfterSale,
				Name:              "get_after_sale",
				Description:       "查询当前买家一笔订单的售后状态",
				DisplayName:       "售后查询",
				RunningLabel:      "正在查询售后",
				InputSchema:       orderInputSchema,
				OutputSchema:      orderOutputSchema,
				NeedsReasoning:    false,
				CancelPolicy:      "cancellable",
				ConfirmationLevel: 1,
				ReplacesLocalTool: "get_after_sale",
			},
			{
				ID:                SkillGetCoupons,
				Name:              "get_coupons",
				Description:       "查询当前买家持有的优惠券",
				DisplayName:       "优惠券查询",
				RunningLabel:      "正在查询优惠券",
				InputSchema:       couponsInputSchema,
				OutputSchema:      couponsOutputSchema,
				NeedsReasoning:    false,
				CancelPolicy:      "cancellable",
				ConfirmationLevel: 1,
				ReplacesLocalTool: "get_coupons",
			},
			{
				ID:                SkillAddToCart,
				Name:              ToolAddToCart,
				Description:       "把指定商品加入当前买家购物车；先返回待确认预览，用户确认后执行",
				DisplayName:       "加入购物车",
				RunningLabel:      "正在准备加入购物车",
				InputSchema:       addToCartInputSchema,
				OutputSchema:      confirmationOutputSchema,
				NeedsReasoning:    false,
				CancelPolicy:      cancelPolicyBeforeExecute,
				ConfirmationLevel: 1,
				ReplacesLocalTool: ToolAddToCart,
			},
			{
				ID:                SkillBatchAddToCart,
				Name:              ToolBatchAddToCart,
				Description:       "把 1 到 5 件不同商品依次加入当前买家购物车；先返回待确认预览，用户确认后执行，失败时自动恢复已变更数量",
				DisplayName:       "批量加入购物车",
				RunningLabel:      "正在准备批量加入购物车",
				InputSchema:       batchAddToCartInputSchema,
				OutputSchema:      confirmationOutputSchema,
				NeedsReasoning:    false,
				CancelPolicy:      cancelPolicyBeforeExecute,
				ConfirmationLevel: 1,
				ReplacesLocalTool: ToolBatchAddToCart,
			},
			{
				ID:                SkillRequestAfterSale,
				Name:              ToolRequestAfterSale,
				Description:       "为当前买家一条已支付订单行提交售后申请；先返回待确认预览，用户确认后仅创建申请",
				DisplayName:       "提交售后申请",
				RunningLabel:      "正在准备提交售后申请",
				InputSchema:       requestAfterSaleInputSchema,
				OutputSchema:      confirmationOutputSchema,
				NeedsReasoning:    false,
				CancelPolicy:      cancelPolicyBeforeExecute,
				ConfirmationLevel: 1,
				ReplacesLocalTool: ToolRequestAfterSale,
			},
		},
	}
}

type searchInput struct {
	Query    string `json:"query"`
	ShopID   *int64 `json:"shop_id"`
	Category string `json:"category"`
	Kind     string `json:"kind"`
	Sort     string `json:"sort"`
	Limit    *int64 `json:"limit"`
	Offset   *int64 `json:"offset"`
}

type compareInput struct {
	ProductIDs []int64 `json:"product_ids"`
}

type orderInput struct {
	OrderID string `json:"order_id"`
}

type couponsInput struct{}

type productOutput struct {
	ProductID          int64  `json:"product_id"`
	SKUID              int64  `json:"sku_id"`
	ShopID             int64  `json:"shop_id"`
	ShopName           string `json:"shop_name"`
	Name               string `json:"name"`
	Spec               string `json:"spec"`
	Category           string `json:"category"`
	AIProduct          bool   `json:"ai_product"`
	EntitlementKind    string `json:"entitlement_kind"`
	EntitlementPlanRef string `json:"entitlement_plan_ref"`
	PriceCents         int64  `json:"price_cents"`
	PriceVersion       int64  `json:"price_version"`
	AvailableStock     int64  `json:"available_stock"`
	ProductVersion     int64  `json:"product_version"`
}

type productsOutput struct {
	Summary  string          `json:"summary"`
	Total    int             `json:"total"`
	Products []productOutput `json:"products"`
}

type orderOutput struct {
	Summary string `json:"summary"`
	OrderID string `json:"order_id"`
	Status  string `json:"status"`
}

type couponOutput struct {
	CouponID int64  `json:"coupon_id"`
	Status   string `json:"status"`
	Title    string `json:"title"`
}

type couponsOutput struct {
	Summary string         `json:"summary"`
	Coupons []couponOutput `json:"coupons"`
}

func userFailure(message string) (a2a.SkillResult, error) {
	message = strings.TrimSpace(message)
	if message == "" {
		message = "操作没有完成，请稍后重试。"
	}
	return a2a.SkillResult{
		State:         a2a.TaskFailed,
		StatusMessage: message,
		Error: &a2a.TaskError{
			Code:    a2a.TaskErrorCodeUserFacing,
			Message: message,
		},
	}, nil
}

func toolFailure(err error) (a2a.SkillResult, error) {
	return userFailure(agent.CommerceErrorReply(err))
}

func commercePrincipal(ctx context.Context, req a2a.SkillRequest) (authcontext.Principal, error) {
	if _, ok := a2a.BuyerTokenFromContext(ctx); !ok {
		return authcontext.Principal{}, errors.New("买家登录令牌缺失")
	}
	subject := strings.TrimSpace(req.Caller.SubjectID)
	if subject == "" {
		return authcontext.Principal{}, errors.New("买家主体缺失")
	}
	return authcontext.Principal{SubjectID: subject, Issuer: "agent", Audience: "my-market-api"}, nil
}

// HandleSearch executes commerce.search_products.
func (s *Service) HandleSearch(ctx context.Context, req a2a.SkillRequest) (a2a.SkillResult, error) {
	if s == nil || s.tools == nil {
		return a2a.SkillResult{}, errors.New("商城子 Agent 未配置")
	}
	principal, err := commercePrincipal(ctx, req)
	if err != nil {
		return a2a.SkillResult{}, err
	}
	var input searchInput
	if err := decodeStrict(req.Input, &input); err != nil {
		return userFailure("参数格式不正确")
	}
	query := agent.CatalogQuery{
		Query:    strings.TrimSpace(input.Query),
		Category: strings.TrimSpace(input.Category),
		Kind:     strings.ToUpper(strings.TrimSpace(input.Kind)),
		Sort:     strings.ToLower(strings.TrimSpace(input.Sort)),
	}
	if utf8.RuneCountInString(query.Query) > 256 {
		return userFailure("query 长度不能超过 256 个字符")
	}
	if utf8.RuneCountInString(query.Category) > 32 {
		return userFailure("category 长度不能超过 32 个字符")
	}
	if input.ShopID != nil {
		if *input.ShopID <= 0 {
			return userFailure("shop_id 必须是正整数")
		}
		query.ShopID = *input.ShopID
	}
	if input.Limit != nil {
		if *input.Limit < 1 || *input.Limit > 100 {
			return userFailure("limit 必须是 1 到 100 之间的整数")
		}
		query.Limit = int(*input.Limit)
	}
	if input.Offset != nil {
		if *input.Offset < 0 {
			return userFailure("offset 必须是非负整数")
		}
		query.Offset = int(*input.Offset)
	}
	page, err := s.tools.SearchProducts(ctx, principal, query)
	if err != nil {
		return toolFailure(err)
	}
	return productsResult(ArtifactProducts, agent.FormatCatalogPage(page, query, "没有找到匹配的商品。"), page.Total, page.Products)
}

// HandleCompare executes commerce.compare_products.
func (s *Service) HandleCompare(ctx context.Context, req a2a.SkillRequest) (a2a.SkillResult, error) {
	if s == nil || s.tools == nil {
		return a2a.SkillResult{}, errors.New("商城子 Agent 未配置")
	}
	principal, err := commercePrincipal(ctx, req)
	if err != nil {
		return a2a.SkillResult{}, err
	}
	var input compareInput
	if err := decodeStrict(req.Input, &input); err != nil {
		return userFailure("参数格式不正确")
	}
	if len(input.ProductIDs) == 0 {
		return userFailure("请提供要比较的商品 ID 列表")
	}
	products, err := s.tools.CompareProducts(ctx, principal, input.ProductIDs)
	if err != nil {
		return toolFailure(err)
	}
	return productsResult(ArtifactProducts, agent.FormatProductList(products, "没有找到这些商品 ID 对应的已发布商品。"), len(products), products)
}

// HandleOrder executes commerce.get_order.
func (s *Service) HandleOrder(ctx context.Context, req a2a.SkillRequest) (a2a.SkillResult, error) {
	if s == nil || s.tools == nil {
		return a2a.SkillResult{}, errors.New("商城子 Agent 未配置")
	}
	principal, err := commercePrincipal(ctx, req)
	if err != nil {
		return a2a.SkillResult{}, err
	}
	var input orderInput
	if err := decodeStrict(req.Input, &input); err != nil {
		return userFailure("参数格式不正确")
	}
	orderID := strings.TrimSpace(input.OrderID)
	if orderID == "" {
		return userFailure("请提供订单号")
	}
	order, err := s.tools.GetOrder(ctx, principal, orderID)
	if err != nil {
		return toolFailure(err)
	}
	return artifactResult(ArtifactOrder, orderOutput{
		Summary: fmt.Sprintf("订单 %s：状态 %s。", order.ID, order.Status),
		OrderID: order.ID,
		Status:  order.Status,
	})
}

// HandleAfterSale executes commerce.get_after_sale.
func (s *Service) HandleAfterSale(ctx context.Context, req a2a.SkillRequest) (a2a.SkillResult, error) {
	if s == nil || s.tools == nil {
		return a2a.SkillResult{}, errors.New("商城子 Agent 未配置")
	}
	principal, err := commercePrincipal(ctx, req)
	if err != nil {
		return a2a.SkillResult{}, err
	}
	var input orderInput
	if err := decodeStrict(req.Input, &input); err != nil {
		return userFailure("参数格式不正确")
	}
	orderID := strings.TrimSpace(input.OrderID)
	if orderID == "" {
		return userFailure("请提供订单号")
	}
	afterSale, err := s.tools.GetAfterSale(ctx, principal, orderID)
	if err != nil {
		return toolFailure(err)
	}
	return artifactResult(ArtifactAfterSale, orderOutput{
		Summary: fmt.Sprintf("订单 %s 的售后状态：%s。", afterSale.OrderID, afterSale.Status),
		OrderID: afterSale.OrderID,
		Status:  afterSale.Status,
	})
}

// HandleCoupons executes commerce.get_coupons.
func (s *Service) HandleCoupons(ctx context.Context, req a2a.SkillRequest) (a2a.SkillResult, error) {
	if s == nil || s.tools == nil {
		return a2a.SkillResult{}, errors.New("商城子 Agent 未配置")
	}
	principal, err := commercePrincipal(ctx, req)
	if err != nil {
		return a2a.SkillResult{}, err
	}
	var input couponsInput
	if err := decodeStrict(req.Input, &input); err != nil {
		return userFailure("参数格式不正确")
	}
	coupons, err := s.tools.GetCoupons(ctx, principal)
	if err != nil {
		return toolFailure(err)
	}
	items := make([]couponOutput, 0, len(coupons))
	lines := make([]string, 0, len(coupons))
	for _, coupon := range coupons {
		items = append(items, couponOutput{CouponID: coupon.ID, Status: coupon.Status, Title: coupon.Title})
		label := coupon.Title
		if label == "" {
			label = "优惠券"
		}
		lines = append(lines, fmt.Sprintf("优惠券 %d：%s（状态 %s）", coupon.ID, label, coupon.Status))
	}
	summary := "当前没有优惠券。"
	if len(lines) > 0 {
		summary = strings.Join(lines, "\n")
	}
	return artifactResult(ArtifactCoupons, couponsOutput{Summary: summary, Coupons: items})
}

func productsResult(artifactName, summary string, total int, products []agent.CommerceProduct) (a2a.SkillResult, error) {
	items := make([]productOutput, 0, len(products))
	for _, product := range products {
		items = append(items, productOutput{
			ProductID:          product.ID,
			SKUID:              product.SKU,
			ShopID:             product.ShopID,
			ShopName:           product.ShopName,
			Name:               product.Name,
			Spec:               product.Spec,
			Category:           product.Category,
			AIProduct:          product.AIProduct,
			EntitlementKind:    product.EntitlementKind,
			EntitlementPlanRef: product.EntitlementPlanRef,
			PriceCents:         product.PriceCents,
			PriceVersion:       product.PriceVersion,
			AvailableStock:     product.AvailableStock,
			ProductVersion:     product.ProductVersion,
		})
	}
	return artifactResult(artifactName, productsOutput{Summary: summary, Total: total, Products: items})
}

func artifactResult(name string, output any) (a2a.SkillResult, error) {
	data, err := json.Marshal(output)
	if err != nil {
		return a2a.SkillResult{}, fmt.Errorf("encode commerce artifact: %w", err)
	}
	return a2a.SkillResult{
		State: a2a.TaskCompleted,
		Artifacts: []a2a.Artifact{{
			Name:     name,
			MIMEType: "application/json",
			Data:     data,
		}},
	}, nil
}

func decodeStrict(raw json.RawMessage, out any) error {
	if !utf8.Valid(raw) {
		return errors.New("input 必须为合法 UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("invalid input: %w", err)
	}
	var trailing json.RawMessage
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("invalid input: trailing JSON")
	}
	return nil
}

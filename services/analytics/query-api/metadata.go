package queryapi

// Metadata describes one approved metric for the operations UI. Quality stays
// provisional until the semantic definitions are frozen (pre-R4 review draft).
type Metadata struct {
	Name            string   `json:"name"`
	Label           string   `json:"label"`
	Kind            string   `json:"kind"`
	Description     string   `json:"description"`
	Unit            string   `json:"unit"`
	Quality         string   `json:"quality"`
	Dimensions      []string `json:"dimensions"`
	SampleCountRule string   `json:"sample_count_rule"`
}

var metricMetadata = map[string]Metadata{
	"ai_request_success_rate": {
		Name: "ai_request_success_rate", Label: "AI 请求成功率", Kind: "rate",
		Description: "成功完成的 AI 请求数 / 全部已完成 AI 请求数。", Unit: "ratio",
		SampleCountRule: "去重后的已完成 AI 请求数",
	},
	"provider_p99_ms": {
		Name: "provider_p99_ms", Label: "上游 P99 延迟", Kind: "sum",
		Description: "实际上游尝试延迟的 99 分位（毫秒）。", Unit: "ms",
		SampleCountRule: "上游尝试次数",
	},
	"ai_tokens": {
		Name: "ai_tokens", Label: "AI Token 用量", Kind: "sum",
		Description: "已结算用量的输入与输出 Token 合计。", Unit: "token",
		SampleCountRule: "去重后的用量结算数",
	},
	"ai_cost_rmb_minor": {
		Name: "ai_cost_rmb_minor", Label: "AI 成本（分）", Kind: "sum",
		Description: "已结算用量的 RMB 成本，单位为分。", Unit: "rmb_minor",
		SampleCountRule: "去重后的用量结算数",
	},
	"product_exposure_click_rate": {
		Name: "product_exposure_click_rate", Label: "商品曝光点击率", Kind: "rate",
		Description: "产生点击的商品曝光数 / 商品曝光总数。", Unit: "ratio",
		SampleCountRule: "去重后的商品曝光数",
	},
	"add_to_cart_rate": {
		Name: "add_to_cart_rate", Label: "点击加购率", Kind: "rate",
		Description: "产生加购的商品点击数 / 商品点击总数。", Unit: "ratio",
		SampleCountRule: "去重后的商品点击数",
	},
	"payment_conversion_rate": {
		Name: "payment_conversion_rate", Label: "支付转化率", Kind: "rate",
		Description: "已支付结算单数 / 已确认结算单数。", Unit: "ratio",
		SampleCountRule: "去重后的已确认结算单数",
	},
	"refund_quantity_rate": {
		Name: "refund_quantity_rate", Label: "退款件数率", Kind: "rate",
		Description: "退款件数 / 已支付件数。", Unit: "ratio",
		SampleCountRule: "已支付件数",
	},
	"review_rate": {
		Name: "review_rate", Label: "评价率", Kind: "rate",
		Description: "已提交评价的履约单数 / 已完成履约单数。", Unit: "ratio",
		SampleCountRule: "去重后的已完成履约数",
	},
	"chat_initiated_purchase_rate": {
		Name: "chat_initiated_purchase_rate", Label: "对话成交率", Kind: "rate",
		Description: "产生已支付结算单的会话数 / 发起会话数。", Unit: "ratio",
		SampleCountRule: "去重后的发起会话数",
	},
	"coupon_claim_rate": {
		Name: "coupon_claim_rate", Label: "领券率", Kind: "rate",
		Description: "产生领券记录的优惠券曝光数 / 优惠券曝光总数。", Unit: "ratio",
		SampleCountRule: "去重后的优惠券曝光数",
	},
	"coupon_redemption_rate": {
		Name: "coupon_redemption_rate", Label: "券核销率", Kind: "rate",
		Description: "已核销的优惠券实例数 / 已领取优惠券实例数。", Unit: "ratio",
		SampleCountRule: "去重后的已领取优惠券实例数",
	},
	"seckill_success_rate": {
		Name: "seckill_success_rate", Label: "秒杀成功率", Kind: "rate",
		Description: "秒杀预约接受的尝试数 / 秒杀尝试总数。", Unit: "ratio",
		SampleCountRule: "去重后的秒杀尝试数",
	},
	"ai_recommendation_conversion_rate": {
		Name: "ai_recommendation_conversion_rate", Label: "AI 推荐转化率", Kind: "rate",
		Description: "产生已支付结算单的推荐数 / 推荐曝光数。", Unit: "ratio",
		SampleCountRule: "去重后的推荐曝光数",
	},
}

func sampleQuery(metric, window string) (string, bool) {
	switch metric {
	case "ai_request_success_rate":
		return simpleSample("uniqExact(JSONExtractString(payload, 'request_id'))",
			"analytics.raw_fact FINAL", "type = 'AIRequestCompleted'", window), true
	case "provider_p99_ms":
		return simpleSample("count()", "analytics.raw_fact FINAL",
			"type = 'ProviderAttemptCompleted'", window), true
	case "ai_tokens", "ai_cost_rmb_minor":
		return simpleSample("uniqExact(JSONExtractString(payload, 'usage_settlement_id'))",
			"analytics.raw_fact FINAL", "type = 'AIUsageSettled'", window), true
	case "product_exposure_click_rate":
		return simpleSample("uniqExact(JSONExtractString(payload, 'exposure_id'))",
			"analytics.raw_behavior FINAL", "type = 'ProductExposed'", window), true
	case "add_to_cart_rate":
		return simpleSample("uniqExact(JSONExtractString(payload, 'click_id'))",
			"analytics.raw_behavior FINAL", "type = 'ProductClicked'", window), true
	case "payment_conversion_rate":
		return simpleSample("uniqExact(JSONExtractString(payload, 'checkout_id'))",
			"analytics.raw_fact FINAL", "type = 'CheckoutConfirmed'", window), true
	case "refund_quantity_rate":
		return "SELECT sum(JSONExtractInt(cc.payload, 'paid_quantity')) FROM " +
			"(SELECT payload, coalesce(subject_id, '') AS subject_id, " +
			"JSONExtractString(payload, 'checkout_id') AS checkout_id " +
			"FROM analytics.raw_fact FINAL WHERE type = 'CheckoutConfirmed' AND " + window + ") cc " +
			"INNER JOIN (SELECT business_id, coalesce(subject_id, '') AS subject_id " +
			"FROM analytics.raw_fact FINAL WHERE type = 'PaymentSucceeded' AND " + window + ") ps " +
			"ON cc.checkout_id = ps.business_id AND cc.subject_id = ps.subject_id", true
	case "review_rate":
		return simpleSample("uniqExact(business_id)", "analytics.raw_fact FINAL",
			"type = 'FulfillmentCompleted'", window), true
	case "chat_initiated_purchase_rate":
		return simpleSample("uniqExact(business_id)", "analytics.raw_fact FINAL",
			"type = 'ConversationInitiated'", window), true
	case "coupon_claim_rate":
		return simpleSample("uniqExact(JSONExtractString(payload, 'exposure_id'))",
			"analytics.raw_behavior FINAL", "type = 'CouponOfferExposed'", window), true
	case "coupon_redemption_rate":
		return simpleSample("uniqExact(JSONExtractString(payload, 'coupon_instance_id'))",
			"analytics.raw_fact FINAL", "type = 'CouponClaimed'", window), true
	case "seckill_success_rate":
		return simpleSample("uniqExact(JSONExtractString(payload, 'seckill_attempt_id'))",
			"analytics.raw_fact FINAL", "type = 'SeckillAttemptRecorded'", window), true
	case "ai_recommendation_conversion_rate":
		return simpleSample("uniqExact(JSONExtractString(payload, 'recommendation_id'))",
			"analytics.raw_behavior FINAL",
			"type = 'ProductExposed' AND JSONHas(payload, 'recommendation_id')", window), true
	default:
		return "", false
	}
}

func simpleSample(expression, source, filter, window string) string {
	return sumSQL(expression, source, filter, window)
}

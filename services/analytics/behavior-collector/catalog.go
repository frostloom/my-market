package behaviorcollector

import "github.com/frostloom/my-market/pkg/analytics"

// catalog 是 Collector 接受的行为类型与字段白名单。
//
// 它逐条对应 analytics/contracts/event-catalog.yaml 中 kind=behavior 的条目：
// 每个类型一个所有者，字段只有 minimal_fields（必填）与 optional_fields 中
// 属于 payload 的那些（可选）。目录里没有的类型不在这里，因此会被拒绝。
//
// 白名单是封闭的：不在声明里的字段就是拒绝。分析库删不掉一条已经落进
// ClickHouse 的自由文本，所以"多出来的字段先收下再说"不是宽容，是泄漏。
var catalog = map[string]declaration{
	"ProductExposed": {
		owner:    analytics.OwnerCommerceTrade,
		required: []string{"exposure_id", "product_id", "shop_id", "merchant_id"},
		optional: []string{"recommendation_id"},
	},
	"PageViewed": {
		owner:    analytics.OwnerCommerceTrade,
		required: []string{"page_view_id", "page_route"},
	},
	"SearchPerformed": {
		owner:    analytics.OwnerCommerceTrade,
		required: []string{"search_id", "result_count"},
	},
	"ProductClicked": {
		owner:    analytics.OwnerCommerceTrade,
		required: []string{"click_id", "exposure_id", "product_id", "shop_id", "merchant_id"},
		optional: []string{"recommendation_id"},
	},
	"CouponOfferExposed": {
		owner:    analytics.OwnerCommerceMarketing,
		required: []string{"exposure_id", "coupon_template_id", "shop_id"},
	},
	"ConversationOpened": {
		owner:    analytics.OwnerCommerceMessaging,
		required: []string{"open_observation_id", "conversation_id"},
	},
	"ConversationMessageSent": {
		owner:    analytics.OwnerCommerceMessaging,
		required: []string{"message_observation_id", "conversation_id"},
	},
}

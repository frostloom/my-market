package agent

import "context"

const (
	billingGetBalance         = "get_balance"
	billingGetConsumption     = "get_consumption"
	billingGetRecentBills     = "get_recent_bills"
	billingListModels         = "list_models"
	billingListPlans          = "list_plans"
	billingGetSubscription    = "get_my_subscription"
	billingRecharge           = "recharge"
	billingRefundRecharge     = "refund_recharge"
	billingSubscribePlan      = "subscribe_plan"
	billingChangePlan         = "change_plan"
	billingCancelSubscription = "cancel_subscription"
)

var billingReadToolNames = map[string]bool{
	billingGetBalance:      true,
	billingGetConsumption:  true,
	billingGetRecentBills:  true,
	billingListModels:      true,
	billingListPlans:       true,
	billingGetSubscription: true,
}

var billingWriteToolNames = map[string]bool{
	billingRecharge:           true,
	billingRefundRecharge:     true,
	billingSubscribePlan:      true,
	billingChangePlan:         true,
	billingCancelSubscription: true,
}

func isBillingReadTool(name string) bool  { return billingReadToolNames[name] }
func isBillingWriteTool(name string) bool { return billingWriteToolNames[name] }
func isBillingTool(name string) bool      { return isBillingReadTool(name) || isBillingWriteTool(name) }

// billingRemoteToolAllowed applies the same workspace role gates to remote
// skills that replace local billing tools: workspace members need CanUseAI,
// writes also need CanViewBilling, and plain buyers without a workspace get no
// billing access at all.
func (h *Handler) billingRemoteToolAllowed(ctx context.Context, name string) bool {
	if !isBillingTool(name) {
		return true
	}
	identity, ok := requestIdentityFrom(ctx)
	if !ok || !identity.JWT {
		return true
	}
	if identity.WorkspaceAccess == nil {
		return false
	}
	if !identity.WorkspaceAccess.CanUseAI {
		return false
	}
	if isBillingWriteTool(name) && !identity.WorkspaceAccess.CanViewBilling {
		return false
	}
	return true
}

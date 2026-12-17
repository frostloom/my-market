package store

import (
	"encoding/json"
	"testing"
)

func TestPlanAndMeViewJSONExposeContractFields(t *testing.T) {
	raw, err := json.Marshal(Plan{Name: "p", TierQuota: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	var plan map[string]any
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"ID", "Name", "PlanType", "PriceMoney", "ValidityDays", "RefreshHours",
		"WindowQuotaCent", "WeekQuotaCent", "CycleQuotaCent", "AllowedModels", "TierQuota", "Status",
		"CreatedAt", "UpdatedAt"} {
		if _, ok := plan[key]; !ok {
			t.Fatalf("plan JSON missing %s: %s", key, raw)
		}
	}

	raw, err = json.Marshal(MeView{})
	if err != nil {
		t.Fatal(err)
	}
	var view map[string]any
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"balance", "balance_cent", "ledger_balance", "consistent",
		"subscription", "allowance", "refresh_hours", "plans", "consumption",
		"consumption_by_model", "topups", "money_allowance"} {
		if _, ok := view[key]; !ok {
			t.Fatalf("me view JSON missing %s: %s", key, raw)
		}
	}
}

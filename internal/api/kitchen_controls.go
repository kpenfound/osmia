package api

import (
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/control"
)

// KitchenBudgetStatus discloses shared daily spend, observation time and cost coverage.
type KitchenBudgetStatus struct {
	Day          string              `json:"day"`
	StartsAt     time.Time           `json:"starts_at"`
	EndsAt       time.Time           `json:"ends_at"`
	Timezone     string              `json:"timezone"`
	SpendUSD     string              `json:"spend_usd"`
	LimitUSD     string              `json:"limit_usd"`
	UnknownCosts int                 `json:"unknown_costs"`
	Kitchen      control.Spend       `json:"kitchen"`
	Costs        []control.CostEntry `json:"costs"`
	Notice       string              `json:"notice"`
}

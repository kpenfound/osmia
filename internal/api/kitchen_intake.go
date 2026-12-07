package api

import (
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// KitchenOrderRequest binds a retry identity to direct text and ordered projects.
// Issue and pull request links are ordinary request text.
type KitchenOrderRequest struct {
	Operation  state.OperationID  `json:"operation"`
	Kitchen    state.KitchenID    `json:"kitchen"`
	Text       string             `json:"text"`
	Projects   []config.ProjectID `json:"projects"`
	NewProject *NewProject        `json:"new_project,omitempty"`
}

// DesignKitchenRequest pins the exact design preview the owner reviewed.
type DesignKitchenRequest struct {
	Operation     state.OperationID `json:"operation"`
	Kitchen       state.KitchenID   `json:"kitchen"`
	BriefRevision int               `json:"brief_revision"`
}

// KitchenOrderResponse identifies the permanently owned accepted order.
type KitchenOrderResponse struct {
	Order state.Order `json:"order"`
}

// KitchenOrdersResponse lists retained requests and observations for one kitchen.
type KitchenOrdersResponse struct {
	Orders []state.OrderView `json:"orders"`
}

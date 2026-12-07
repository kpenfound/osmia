// Package github observes kitchen PRs and queues ordinary news for continuing conversations.
package github

import (
	"context"
	"errors"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/pulls"
)

// ErrValidation denotes an invalid association or forwarding request.
var ErrValidation = errors.New("invalid kitchen PR request")

// ErrUnavailable means remote evidence or network capacity is unavailable.
var ErrUnavailable = errors.New("kitchen PR observation unavailable")

// Identity identifies one PR independently of its URL.
type Identity struct {
	Project    config.ProjectID `json:"project"`
	Repository string           `json:"repository"`
	Number     int              `json:"number"`
}

// Change explicitly confirms, corrects or detaches an association; it never changes a remote PR.
type Change struct {
	Operation string    `json:"operation"`
	Pull      Identity  `json:"pull"`
	Detach    bool      `json:"detach,omitempty"`
	Replaces  *Identity `json:"replaces,omitempty"`
	Reason    string    `json:"reason"`
}

// Forward explicitly sends visible news through ordinary durable delivery.
type Forward struct {
	Operation string        `json:"operation"`
	News      state.EventID `json:"news"`
}

// View supplies current associations and ordinary news independently from execution state.
type View struct {
	Pulls      []state.PullRequestFact `json:"pulls"`
	News       []state.Entry           `json:"news"`
	Unresolved int                     `json:"unresolved"`
	Uncertain  int                     `json:"uncertain"`
	Notice     string                  `json:"notice"`
}

// Observer persists facts and deduplicated wakes without admitting or retiring a chef.
type Observer struct {
	Directory string
	Store     *state.Store
	GitHub    pulls.Observer
	Now       func() time.Time
	Acquire   func(config.ProjectID) (func(), bool)
	Deliver   func(context.Context, state.OrderID) error
}

package service

import (
	"errors"
	"net/http"
	"strings"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

func kitchenIntakeError(err error) *APIError {
	code := Internal
	if errors.Is(err, state.ErrNotFound) {
		code = NotFound
	}
	return &APIError{Code: code, Message: err.Error()}
}

func (s *Service) kitchenIntakeHTTP(w http.ResponseWriter, r *http.Request) bool {
	direct := r.Method == http.MethodPost && r.URL.Path == Prefix+"/kitchens/orders"
	design := ""
	if path, ok := strings.CutSuffix(r.URL.Path, "/kitchen"); ok && r.Method == http.MethodPost {
		if id, ok := strings.CutPrefix(path, Prefix+"/design/"); ok {
			design = id
		}
	}
	order, read := strings.CutPrefix(r.URL.Path, Prefix+"/kitchens/orders/")
	read = read && r.Method == http.MethodGet
	if !direct && design == "" && !read {
		return false
	}
	store, err := state.Open(r.Context(), s.current().Root)
	if err != nil {
		failWith(w, &APIError{Code: Internal, Message: err.Error()})
		return true
	}
	defer store.Close()
	if read {
		out, err := store.View(r.Context(), state.OrderID(order))
		if err != nil {
			failWith(w, kitchenIntakeError(err))
		} else {
			respond(w, 200, out)
		}
		return true
	}
	var request api.KitchenOrderRequest
	revision := 0
	if direct {
		if !decode(w, r, &request) {
			return true
		}
	} else {
		var selected api.DesignKitchenRequest
		if !decode(w, r, &selected) {
			return true
		}
		request.Operation, request.Kitchen, revision = selected.Operation, selected.Kitchen, selected.BriefRevision
	}
	out, refusal := s.intake().KitchenOrder(r.Context(), store, request, design, revision)
	if refusal != nil {
		failWith(w, refusal)
	} else {
		respond(w, 200, out)
	}
	return true
}

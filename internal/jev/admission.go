package jev

import (
	"context"

	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/admission"
)

type admissionKey struct{}
type admissionCheck struct {
	parent    context.Context
	reference admission.Reference
	refresh   admission.Refresh
}

type callKey struct{}

type judgmentCall struct {
	cancel  context.CancelCauseFunc
	invoked bool
}

// WithAdmission supplies current workflow authority for every judgment invocation.
func WithAdmission(ctx context.Context, ref admission.Reference, refresh admission.Refresh) context.Context {
	return context.WithValue(ctx, admissionKey{}, admissionCheck{ctx, ref, refresh})
}

// CheckAdmission refreshes each enclosing workflow task without invoking a model.
func CheckAdmission(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	check, ok := ctx.Value(admissionKey{}).(admissionCheck)
	if !ok {
		return ctx.Err()
	}
	if err := CheckAdmission(check.parent); err != nil {
		return err
	}
	return check.refresh(ctx, check.reference)
}

type admittedProvider struct{ Provider }

func (p admittedProvider) Evaluate(ctx context.Context, req systemone.Request) (systemone.Response, error) {
	if err := CheckAdmission(ctx); err != nil {
		if call, ok := ctx.Value(callKey{}).(*judgmentCall); ok {
			call.cancel(err)
		}
		return systemone.Response{}, err
	}
	if call, ok := ctx.Value(callKey{}).(*judgmentCall); ok {
		call.invoked = true
	}
	return p.Provider.Evaluate(ctx, req)
}

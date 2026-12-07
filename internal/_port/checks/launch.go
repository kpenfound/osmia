package checks

import (
	"context"
	"sync"
	"time"

	"github.com/kpenfound/osmia/internal/api"
)

type launchKey struct{}

// TimeExecution returns a context whose check runs are timed with now, and a
// function that ends the execution and returns its times. The execution starts
// at the first ReportLaunch; later launches do not move it. The returned times
// are nil when nothing launched.
func TimeExecution(ctx context.Context, now func() time.Time) (context.Context, func() *api.CheckExecution) {
	var mu sync.Mutex
	var launched *time.Time
	ctx = context.WithValue(ctx, launchKey{}, func() {
		mu.Lock()
		defer mu.Unlock()
		if launched == nil {
			at := now()
			launched = &at
		}
	})
	return ctx, func() *api.CheckExecution {
		mu.Lock()
		defer mu.Unlock()
		if launched == nil {
			return nil
		}
		return &api.CheckExecution{LaunchedAt: *launched, EndedAt: now()}
	}
}

// ReportLaunch says a `dagger check` process has started. A ReviewChecks calls
// it with the context of its Check, after each process starts. Listing checks
// and preparing the export are not launches.
func ReportLaunch(ctx context.Context) {
	if report, ok := ctx.Value(launchKey{}).(func()); ok {
		report()
	}
}

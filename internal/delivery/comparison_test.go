package delivery

import (
	"context"
	"testing"

	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
)

func TestComparedJevWorkstreamWaitsForOwnerBeforeLanding(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	fixturekit.Must(t, intake.RecordComparisonHold(context.Background(), f.repo, stream, "comparison", f.clock.Now()))
	gate, err := f.controller().DeliveryRouteGate(context.Background(), f.repo, stream)
	fixturekit.Must(t, err)
	if gate != nil {
		t.Fatal("compared work offered Jev an automatic delivery route")
	}
	result := f.land(byJev())
	if result.Outcome != LandingRefusedBeforePush || f.upstreamMain() != f.base {
		t.Fatalf("Jev bypassed owner review: %+v", result)
	}
	if result := f.land(byOwner()); result.Outcome != Landed {
		t.Fatalf("owner could not land reviewed comparison: %+v", result)
	}
}

func TestComparedWorkstreamRejectsPreviouslyQueuedJevLanding(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	op := f.requestedLanding(byJev())
	fixturekit.Must(t, intake.RecordComparisonHold(context.Background(), f.repo, stream, "comparison", f.clock.Now()))
	lander := &Lander{S: f.controller(), Repository: f.repo}
	result, err := lander.Apply(context.Background(), op)
	fixturekit.Must(t, err)
	if result.Outcome != LandOutcomeFailed || f.upstreamMain() != f.base {
		t.Fatalf("queued landing bypassed owner review: %+v", result)
	}
}

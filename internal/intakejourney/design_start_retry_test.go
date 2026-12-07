package intakejourney

import (
	"context"
	"reflect"
	"sync"
	"testing"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestDesignStartRetryReturnsPinnedResponseDuringRecovery(t *testing.T) {
	t.Parallel()
	recovering := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	s, c, project := journey.NewDesignFixture(t, func(opts *journey.Options) {
		opts.Boundary = func(ctx context.Context, name string) error {
			if name == "design-handoff-title-requested" {
				once.Do(func() {
					close(recovering)
					select {
					case <-release:
					case <-ctx.Done():
					}
				})
			}
			return ctx.Err()
		}
	})
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), fixturekit.DemoTimeout)
	defer cancel()
	opened, err := c.OpenDesign(ctx, project)
	fixturekit.Must(t, err)
	stream := opened.Design.Workstream
	repository := s.Sole().Repository
	fixturekit.Must(t, intakefixture.RecordDesignDraft(t, repository, stream, "Decisions: preserve uploads. Intent and tradeoffs: compatibility. Rejected options: breaking changes."))
	started, err := c.DesignStart(ctx, stream)
	fixturekit.Must(t, err)
	select {
	case <-recovering:
	case <-ctx.Done():
		t.Fatal("workgroup recovery did not reach the handoff")
	}
	pinned, found, err := intake.DesignStartIntentOf(repository, started.Workstream)
	fixturekit.Must(t, err)
	if !found {
		t.Fatal("accepted start has no pinned intent")
	}
	fixturekit.Must(t, intakefixture.RecordDesignDraftRevision(t, repository, stream, 2, "Decisions: a different goal. Intent and tradeoffs: speed. Rejected options: compatibility."))
	var retried api.DesignStartResponse
	fixturekit.Must(t, c.Do(ctx, "POST", "/v1/design/"+string(stream)+"/start", api.DesignStartRequest{BriefRevision: &pinned.BriefRevision}, &retried))
	if retried != started {
		t.Fatalf("retry returned %+v, want accepted start %+v", retried, started)
	}
	revision := 2
	err = c.Do(ctx, "POST", "/v1/design/"+string(stream)+"/start", api.DesignStartRequest{BriefRevision: &revision}, &api.DesignStartResponse{})
	if !intakefixture.Failed(err, api.Conflict) {
		t.Fatalf("retry with a different revision: %v", err)
	}
	after, found, err := intake.DesignStartIntentOf(repository, started.Workstream)
	fixturekit.Must(t, err)
	if !found || !reflect.DeepEqual(after, pinned) {
		t.Fatalf("retry changed the pinned intent: got %+v, want %+v", after, pinned)
	}
	documents, err := trace.DocumentsByID(repository, started.Workstream, intake.HandedDocument)
	fixturekit.Must(t, err)
	if len(documents) != 1 || documents[0].Content != pinned.Handed.Content {
		t.Fatalf("retry changed the handed brief: %+v", documents)
	}
}

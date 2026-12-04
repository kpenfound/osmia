package executionjourney

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/isolation"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type managerSnapshot struct {
	before int
	docs   []trace.Document
}

func (f *managerFixture) snapshotManagerView(ctx context.Context, repo *trace.Repository, scope coreadapter.Scope, selectView func(context.Context, coreadapter.Scope) (isolation.Selection, error)) (isolation.Selection, error) {
	if f.beforeView != nil {
		if err := f.beforeView(ctx, repo); err != nil {
			return isolation.Selection{}, err
		}
	}
	before, err := trace.Documents(repo, fixturekit.Stream, false)
	if err != nil {
		return isolation.Selection{}, err
	}
	selection, err := selectView(ctx, scope)
	if err != nil {
		return selection, err
	}
	after, err := trace.Documents(repo, fixturekit.Stream, false)
	if err != nil {
		return isolation.Selection{}, err
	}
	f.mu.Lock()
	f.views[scope.Turn] = managerSnapshot{before: len(before), docs: after}
	f.mu.Unlock()
	return selection, nil
}

func (s managerSnapshot) committed(viewed map[string]string) ([]trace.Document, bool) {
	for n := s.before; n <= len(s.docs); n++ {
		staged := map[string]string{}
		for _, doc := range s.docs[:n] {
			staged[doc.Path] = doc.Content
		}
		if maps.Equal(staged, viewed) {
			return s.docs[:n], true
		}
	}
	return nil, false
}

func (f *managerFixture) recordActor(turn string) trace.Actor {
	manager, err := f.current.ManagerThread(fixturekit.Stream)
	if err != nil {
		f.problem("manager thread", err)
		return trace.Actor{}
	}
	for _, queued := range manager.Turns {
		if queued.Request.TurnID == turn {
			f.actors[turn] = queued.Request.Actor
			return queued.Request.Actor
		}
	}
	f.problem("manager turn has no accepted request", turn)
	return trace.Actor{}
}

func awaitFixture(ctx context.Context, ready func() (bool, error)) error {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if ok, err := ready(); ok || err != nil {
			return err
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func TestOwnerViewOrdersTheSecondMasonsClassification(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		visible bool
	}{{"recorded before the snapshot", true}, {"recorded after the snapshot", false}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newManagerFixture(t)
			if test.visible {
				f.beforeView = func(ctx context.Context, repo *trace.Repository) error {
					return awaitFixture(ctx, func() (bool, error) {
						docs, err := trace.Documents(repo, fixturekit.Stream, false, "judgments/")
						return len(docs) > 0, err
					})
				}
			} else {
				second := f.engine.Turns["build2"]
				f.engine.Turns["build2"] = func(ctx context.Context, req agent.Request, turn *agent.Turn, session *mcp.ClientSession) (*agent.Result, error) {
					if err := awaitFixture(ctx, func() (bool, error) {
						f.mu.Lock()
						defer f.mu.Unlock()
						return len(f.views) > 0, nil
					}); err != nil {
						return nil, err
					}
					return second(ctx, req, turn, session)
				}
			}
			f.start()
			owner := f.askQuestions()
			f.mu.Lock()
			snapshot, path := f.views[owner.Turn], f.classification.Path
			f.mu.Unlock()
			visible := slices.ContainsFunc(snapshot.docs, func(doc trace.Document) bool { return doc.Path == path })
			if visible != test.visible {
				t.Fatalf("the owner's view was staged with the classification recorded: %v, want %v", visible, test.visible)
			}
			f.restartKeepsOwnerReceipt()
			f.checkProblems()
		})
	}
}

func TestOwnerViewRefusesAnUnattributedDocument(t *testing.T) {
	t.Parallel()
	header := func(id string) trace.Header {
		return trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: 1, Workstream: fixturekit.Stream, Actor: trace.Actor{Kind: "service", ID: jev.Role}, Cause: "request_build2", Depth: 2}
	}
	for _, test := range []struct {
		name     string
		doc      trace.Document
		problems []string
	}{
		{"another turn's judgment", trace.Document{Header: header("judgment_other"), Path: jev.Path("judgment_other"), Content: `{"task":"mason-classification","version":1,"scope":{"turn":"build"},"state":"fallback","attempt":1}`}, []string{"manager view judgment judgments/judgment_other.json"}},
		{"another decision", trace.Document{Header: header("judgment_decision"), Path: jev.Path("judgment_decision"), Content: `{"task":"decide-transition","version":1,"state":"fallback","attempt":1}`}, []string{"manager view judgment judgments/judgment_decision.json"}},
		{"another root", trace.Document{Header: header("source_other"), Path: "sources/source_other.json", Content: "{}"}, []string{"manager view holds an unexpected document"}},
		{"another receipt", trace.Document{Header: header("admission-other"), Path: "admissions/admission-other.json", Content: "{}"}, []string{"manager receipt document scope", "manager viewed admission identity and content"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newManagerFixture(t)
			finding := func(problem, prefix string) bool {
				return strings.HasPrefix(problem, prefix) && strings.Contains(problem, " "+test.doc.Path)
			}
			f.expected = func(problem string) bool {
				return slices.ContainsFunc(test.problems, func(prefix string) bool { return finding(problem, prefix) })
			}
			f.beforeView = func(ctx context.Context, repo *trace.Repository) error {
				doc := test.doc
				doc.Project, doc.At = repo.Project(), f.clock.Now()
				if err := repo.RecordDocuments(ctx, []trace.Document{doc}); err != nil && !errors.Is(err, trace.ErrConflict) {
					return err
				}
				return nil
			}
			f.start()
			message := f.send("Where do we stand?")
			f.await("the owner's reply", func() bool { return f.ownerDone(message) })
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, prefix := range test.problems {
				if !slices.ContainsFunc(f.problems, func(problem string) bool { return finding(problem, prefix) }) {
					t.Fatalf("the owner's view accepted %s without %q: %v", test.doc.Path, prefix, f.problems)
				}
			}
			if unexpected := f.unexpectedProblems(); len(unexpected) != 0 {
				t.Fatalf("the owner's view of %s saw unexpected findings:\n%s", test.doc.Path, strings.Join(unexpected, "\n"))
			}
		})
	}
}

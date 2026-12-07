package intakejourney

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/servicetest"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/trace"
)

func comparisonDesign(t *testing.T) (*designProjects, *state.Store, api.DesignKitchenRequest) {
	t.Helper()
	d := newDesignProjects(t)
	store := registerIntakeKitchen(t, d.s)
	options := d.s.Options
	options.Repositories = servicetest.NewFakeGitHub(t, "owner").Client()
	d.s.Options = options
	kitchenIntakeBoundary(t, d, func(string) error { return nil })
	current, err := d.c.ProjectConfig(context.Background(), d.home)
	fixturekit.Must(t, err)
	upstream, fork := "owner/design", ""
	_, err = d.c.SaveProjectConfig(context.Background(), d.home, api.ProjectConfigEdit{Pin: current.Pin, Set: api.ProjectConfigValues{Upstream: &upstream, Fork: &fork}})
	fixturekit.Must(t, err)
	revision := recordDesignProjects(t, d.repo, d.stream, "Implement inline filters.", []config.ProjectID{d.other, d.home})
	return d, store, api.DesignKitchenRequest{Operation: "compare", Kitchen: "ki_intake", BriefRevision: revision}
}

func TestBothRecoversIndependentAttemptsFromOnePinAcrossRestart(t *testing.T) {
	for _, boundary := range []string{"both-pinned", "both-workgroup-pinned", "both-workgroup-started", "both-kitchen-accepted"} {
		t.Run(boundary, func(t *testing.T) {
			d, store, request := comparisonDesign(t)
			ctx := context.Background()
			var crashed atomic.Bool
			kitchenIntakeBoundary(t, d, func(name string) error {
				if name == boundary && crashed.CompareAndSwap(false, true) {
					return errors.New("lost response")
				}
				return nil
			})
			path := api.Prefix + "/design/" + string(d.stream) + "/both"
			var out api.ComparisonResponse
			_ = d.c.Do(ctx, "POST", path, request, &out)
			if !crashed.Load() {
				t.Fatal("did not interrupt the selected boundary")
			}
			pin, err := store.Comparison(ctx, state.ComparisonIdentity(d.stream))
			fixturekit.Must(t, err)
			recordDesignProjects(t, d.repo, d.stream, "Changed brief.", []config.ProjectID{d.home})
			fixturekit.Must(t, d.c.Do(ctx, "POST", api.Prefix+"/design/"+string(d.stream)+"/destroy", nil, &api.SessionDestroyResponse{}))
			kitchenIntakeBoundary(t, d, func(string) error { return nil })
			index, err := d.c.Comparisons(ctx)
			fixturekit.Must(t, err)
			if len(index.Comparisons) != 1 || index.Comparisons[0].ID != pin.ID {
				t.Fatal("interrupted comparison disappeared with its design")
			}
			fixturekit.Must(t, d.c.Do(ctx, "POST", path, request, &out))
			if out.Order != pin.Order || out.Workstream != pin.Workstream || out.Request.Text != "Implement inline filters." || out.Request.Projects[0].Project != d.other || out.Design.BriefRevision != request.BriefRevision {
				t.Fatalf("recovery changed the pin: %+v", out)
			}
			fixturekit.Must(t, d.c.Do(ctx, "POST", api.Prefix+"/comparisons/"+pin.ID+"/retry", nil, &out))
			orders, err := store.Orders(ctx, "ki_intake")
			fixturekit.Must(t, err)
			if len(orders) != 1 || orders[0].ID != pin.Order || !reflect.DeepEqual(orders[0].Request, pin.Request) {
				t.Fatalf("orders: %+v", orders)
			}
			intent, found, err := intake.DesignStartIntentOf(d.repo, out.Workstream)
			fixturekit.Must(t, err)
			if !found || intent.Comparison != pin.ID || intent.BriefRevision != request.BriefRevision || !strings.HasPrefix(intent.Handed.Content, pin.Request.Text) {
				t.Fatalf("workgroup pin: %+v", intent)
			}
			held, err := intake.ComparedWorkstream(d.repo, out.Workstream)
			fixturekit.Must(t, err)
			if !held || out.WorkgroupAttempt.State == "pending" {
				t.Fatalf("workgroup not independently started: %+v", out)
			}
		})
	}
}

func TestBothOfflineKitchenDoesNotHoldWorkgroupAndDesignStaysOpen(t *testing.T) {
	t.Parallel()
	d, store, request := comparisonDesign(t)
	ctx := context.Background()
	var out api.ComparisonResponse
	fixturekit.Must(t, d.c.Do(ctx, "POST", api.Prefix+"/design/"+string(d.stream)+"/both", request, &out))
	if out.WorkgroupAttempt.State == "pending" || out.KitchenAttempt.State == "pending" {
		t.Fatalf("attempts not accepted: %+v", out)
	}
	open, err := intake.IsDesignWorkstream(d.repo, d.stream)
	fixturekit.Must(t, err)
	if !open {
		t.Fatal("design conversation was closed")
	}
	design, err := d.c.Design(ctx, d.stream)
	fixturekit.Must(t, err)
	if design.Design.Comparison != out.ID {
		t.Fatal("design did not retain its durable comparison link")
	}
	view, err := store.View(ctx, out.Order)
	fixturekit.Must(t, err)
	if view.Comparison != out.ID {
		t.Fatal("order did not retain its durable comparison link")
	}
	order, err := store.Order(ctx, out.Order)
	fixturekit.Must(t, err)
	if strings.Contains(order.Request.Text, "Transcript") || strings.Contains(order.Request.Text, "workgroup") {
		t.Fatalf("kitchen context is not neutral: %+v", order.Request)
	}
	request.Operation = "changed-retry"
	if err := d.c.Do(ctx, "POST", api.Prefix+"/design/"+string(d.stream)+"/both", request, &out); !intakefixture.Failed(err, api.Conflict) {
		t.Fatalf("changed identity accepted: %v", err)
	}
	revision := recordDesignProjects(t, d.repo, d.stream, "Later edit", []config.ProjectID{d.home})
	request.Operation = "stale"
	request.BriefRevision = revision - 1
	if err := d.c.Do(ctx, "POST", api.Prefix+"/design/"+string(d.stream)+"/both", request, &out); !intakefixture.Failed(err, api.Conflict) {
		t.Fatalf("stale preview: %v", err)
	}
}

func TestBothBusyKitchenAndOrdinaryStartRecoverTheSharedPin(t *testing.T) {
	t.Parallel()
	d, store, request := comparisonDesign(t)
	ctx := context.Background()
	busy, err := store.CreateOrder(ctx, "already-cooking", request.Kitchen, state.Request{Text: "Existing order", Projects: []state.ProjectSelection{{Project: d.home, Repository: "owner/design", SettingsRevision: 2}}})
	fixturekit.Must(t, err)
	admitted, err := d.s.KitchenControls().Admit(ctx, control.AdmissionRequest{Order: busy.ID, Invocation: "busy", Readiness: control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}}, control.Conditions{Online: true, Reconciled: true})
	fixturekit.Must(t, err)
	if !admitted.Allowed {
		t.Fatalf("busy fixture was not admitted: %+v", admitted)
	}
	var crashed atomic.Bool
	kitchenIntakeBoundary(t, d, func(name string) error {
		if name == "both-pinned" && crashed.CompareAndSwap(false, true) {
			return errors.New("lost response")
		}
		return nil
	})
	var out api.ComparisonResponse
	if err := d.c.Do(ctx, "POST", api.Prefix+"/design/"+string(d.stream)+"/both", request, &out); err == nil {
		t.Fatal("expected interruption after pin")
	}
	var started api.DesignStartResponse
	fixturekit.Must(t, d.c.Do(ctx, "POST", api.Prefix+"/design/"+string(d.stream)+"/start", api.DesignStartRequest{BriefRevision: &request.BriefRevision}, &started))
	fixturekit.Must(t, d.c.Do(ctx, "POST", api.Prefix+"/design/"+string(d.stream)+"/both", request, &out))
	if started.Workstream != out.Workstream || out.WorkgroupAttempt.State == "pending" || out.KitchenAttempt.State == "pending" {
		t.Fatalf("starts were coupled: %+v %+v", started, out)
	}
	held, err := intake.ComparedWorkstream(d.repo, out.Workstream)
	fixturekit.Must(t, err)
	if !held {
		t.Fatal("ordinary start lost the compared owner hold")
	}
	fixturekit.ConversationAwait(t, func() bool {
		selected, found, err := intake.DesignSelectionOf(d.repo, out.Workstream)
		if err != nil || !found || len(selected.Members) != 2 {
			return false
		}
		for _, member := range selected.Members {
			repo, err := d.s.Repository(member.Repo)
			if err != nil {
				return false
			}
			held, err := intake.ComparedWorkstream(repo, member.Workstream)
			if err != nil || !held {
				return false
			}
		}
		return true
	})
	next, err := d.s.KitchenControls().Admit(ctx, control.AdmissionRequest{Order: out.Order, Invocation: "compared", Readiness: control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}}, control.Conditions{Online: true, Reconciled: true})
	fixturekit.Must(t, err)
	if next.Allowed {
		t.Fatal("busy kitchen did not retain its capacity hold")
	}
}

func TestBothRejectsContributorForkAndNewRepositoryBeforeStarting(t *testing.T) {
	for _, scenario := range []string{"contributor", "fork", "new repository", "stale preview"} {
		t.Run(scenario, func(t *testing.T) {
			d, store, request := comparisonDesign(t)
			ctx := context.Background()
			switch scenario {
			case "contributor":
				options := d.s.Options
				options.Repositories = servicetest.NewFakeGitHub(t, "someone-else").Client()
				d.s.Options = options
				kitchenIntakeBoundary(t, d, func(string) error { return nil })
			case "fork":
				current, err := d.c.ProjectConfig(ctx, d.other)
				fixturekit.Must(t, err)
				fork := "contributor/client"
				_, err = d.c.SaveProjectConfig(ctx, d.other, api.ProjectConfigEdit{Pin: current.Pin, Set: api.ProjectConfigValues{Fork: &fork}})
				fixturekit.Must(t, err)
			case "new repository":
				brief, revision, err := intake.LatestDesignBrief(d.repo, d.stream)
				fixturekit.Must(t, err)
				brief.NewProject = &api.NewProject{Name: "New", Repo: "new", Charter: "Keep it small"}
				body, err := json.Marshal(brief)
				fixturekit.Must(t, err)
				h := intake.OwnerHeader(intake.DesignDraftDocument, d.home, d.stream, intake.DraftBriefToolName, time.Now())
				h.Schema, h.Revision = "osmia.trace.document", revision+1
				fixturekit.Must(t, d.repo.RecordDocuments(ctx, []trace.Document{{Header: h, Path: intake.DesignDraftPath, Content: string(body)}}))
				request.BriefRevision++
			case "stale preview":
				recordDesignProjects(t, d.repo, d.stream, "Later", []config.ProjectID{d.home})
			}
			var out api.ComparisonResponse
			err := d.c.Do(ctx, "POST", api.Prefix+"/design/"+string(d.stream)+"/both", request, &out)
			if err == nil {
				t.Fatal("restricted comparison accepted")
			}
			orders, err := store.Orders(ctx, "ki_intake")
			fixturekit.Must(t, err)
			if len(orders) != 0 {
				t.Fatal("refusal created a kitchen attempt")
			}
			if _, err := store.Comparison(ctx, state.ComparisonIdentity(d.stream)); !errors.Is(err, state.ErrNotFound) {
				t.Fatalf("refusal pinned a comparison: %v", err)
			}
			if _, found, err := intake.DesignStartIntentOf(d.repo, intake.DesignWorkgroupStream(d.home, d.stream)); err == nil && found {
				t.Fatal("refusal started a workgroup")
			}
		})
	}
}

func TestComparisonOwnerDecisionSurvivesRetryWithoutForwardingAnswers(t *testing.T) {
	t.Parallel()
	d, store, request := comparisonDesign(t)
	ctx := context.Background()
	var out api.ComparisonResponse
	fixturekit.Must(t, d.c.Do(ctx, "POST", api.Prefix+"/design/"+string(d.stream)+"/both", request, &out))
	order, err := store.Order(ctx, out.Order)
	fixturekit.Must(t, err)
	_, err = store.Append(ctx, out.Order, state.Event{ID: "separate-answer", At: order.AcceptedAt, Message: &state.Message{Conversation: order.Conversation, Author: state.Chef, Text: "Kitchen-only answer."}})
	fixturekit.Must(t, err)
	path := api.Prefix + "/comparisons/" + out.ID + "/decision"
	decision := api.ComparisonDecisionRequest{Operation: "preference", Preference: "kitchen", Reason: "The API handles empty filters.", Synthesis: "Combine the API with the workgroup layout.", Target: "kitchen"}
	fixturekit.Must(t, d.c.Do(ctx, "POST", path, decision, &out))
	accepted := out.Decision
	kitchenIntakeBoundary(t, d, func(string) error { return nil })
	fixturekit.Must(t, d.c.Do(ctx, "POST", path, decision, &out))
	if !reflect.DeepEqual(out.Decision, accepted) || out.Decision.Revision != 1 {
		t.Fatalf("decision retry: %+v", out.Decision)
	}
	for _, entry := range out.WorkgroupConversation {
		if strings.Contains(entry.Text, "Kitchen-only answer") {
			t.Fatal("answer crossed attempts")
		}
	}
	if len(out.KitchenConversation) != 1 || out.KitchenConversation[0].Event.Message.Text != "Kitchen-only answer." {
		t.Fatal("kitchen answer was lost or decision automatically sent input")
	}
	decision.Operation = "stale-decision"
	if err := d.c.Do(ctx, "POST", path, decision, &out); !intakefixture.Failed(err, api.Conflict) {
		t.Fatalf("stale decision overwrote choice: %v", err)
	}
	decision.Revision = 1
	decision.Reason = ""
	if err := d.c.Do(ctx, "POST", path, decision, &out); !intakefixture.Failed(err, api.Validation) {
		t.Fatalf("preference without reason: %v", err)
	}
}

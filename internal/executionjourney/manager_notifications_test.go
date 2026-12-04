package executionjourney

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/jev/jevfixture"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

const savedDiscoveryID = "discovery-0e63b4ed80b454f790dd6f1f2fcf619e66de44fd3292ab96fea5744bbffa1943"
const savedDiscoveryBody = "Restart coverage omits acknowledged chunks; disposition: open"

func saveManagerDiscovery(t *testing.T, repo *trace.Repository, request trace.TurnRequest, at time.Time) {
	t.Helper()
	h := request.Header
	h.Schema, h.ID, h.At = "osmia.trace.document", savedDiscoveryID, at
	h.Actor, h.Cause = trace.Actor{Kind: "agent", ID: savedManagerName}, request.TurnID
	doc := trace.Document{Header: h, Path: "discoveries/" + savedDiscoveryID + ".json",
		Content: `{"id":"` + savedDiscoveryID + `","description":"Restart coverage omits acknowledged chunks","criterion":"spec#1","disposition":"open"}` + "\n"}
	spec := h
	spec.ID = plan.SpecDocument
	fixturekit.Must(t, repo.RecordDocuments(context.Background(), []trace.Document{{Header: spec, Path: plan.SpecPath, Content: fixturekit.ValidSpec}}))
	h.Schema, h.ID = "osmia.trace.transition", savedDiscoveryID+"-1"
	_, err := repo.RecordDocumentsWith(context.Background(), []trace.Document{doc}, trace.Transaction{
		Transition: trace.Transition{Header: h, Subject: savedDiscoveryID, To: "open", Reason: "Restart coverage omits acknowledged chunks; "},
		Events:     []trace.Event{trace.Notice(h.ID, "discovery", savedDiscoveryBody)},
	})
	fixturekit.Must(t, err)
}

func awaitSavedManagerNotices(t *testing.T, repo *trace.Repository) {
	t.Helper()
	intakefixture.Soon(t, "saved manager notices to settle", func() bool {
		entries, err := repo.Outbox(fixturekit.Stream)
		fixturekit.Must(t, err)
		for _, entry := range entries {
			if !entry.Acknowledged {
				return false
			}
		}
		return true
	})
}

func assertSavedManagerDecision(t *testing.T, repo *trace.Repository, turns *fixturekit.ManagerTurns, ownerTurn string) {
	t.Helper()
	stream := fixturekit.Stream
	assertSettledUnitNotice(t, repo, stream, "saved-notice", trace.NoticeKind, "Unit resume is contested.")
	deliveries, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	var notices []trace.TaskDelivery
	for _, reserved := range deliveries {
		if reserved.Task.Family == "manager-notification" {
			notices = append(notices, reserved)
			continue
		}
		if reserved.Request.Actor != intake.OwnerActor || reserved.Request.TurnID != ownerTurn || reserved.Request.Task != reserved.Reference {
			t.Fatalf("a delivery belongs to neither the saved discovery nor the owner's message: %+v", reserved)
		}
	}
	if len(deliveries) != 2 || len(notices) != 1 {
		t.Fatalf("saved discovery and owner message reserved %d deliveries with %d notices, want one each: %+v", len(deliveries), len(notices), deliveries)
	}
	delivery := notices[0]
	task := delivery.Task
	source := savedDiscoveryID + "-1"
	notice := trace.Notice(source, "discovery", savedDiscoveryBody)
	if task.Family != "manager-notification" || task.Key != savedDiscoveryID || task.Target != (admission.Target{Project: string(repo.Project()), Workstream: string(stream), Kind: "notification", ID: savedDiscoveryID}) || task.Cause != source+"/"+notice.ID || task.Decision != "assign necessary discovered work" || len(task.Evidence) != 1 || task.Evidence[0] != (admission.Evidence{Ref: savedDiscoveryID, Version: source}) {
		t.Fatalf("saved discovery lacks exact decision authority: %+v", delivery)
	}
	transitions, err := trace.Read[trace.Transition](repo, stream)
	fixturekit.Must(t, err)
	found := false
	for _, tr := range transitions {
		if tr.ID == source {
			found = tr.Subject == savedDiscoveryID && tr.To == "open" && tr.Actor == (trace.Actor{Kind: "agent", ID: savedManagerName}) && tr.Cause == "saved"
		}
	}
	if !found {
		t.Fatal("discovery delivery lacks its original manager turn and open transition")
	}
	doc, err := trace.Get[trace.Document](repo, stream, savedDiscoveryID, 1)
	fixturekit.Must(t, err)
	if doc.Path != "discoveries/"+savedDiscoveryID+".json" || doc.Cause != "saved" || doc.Actor.ID != savedManagerName || !bytes.Contains([]byte(doc.Content), []byte(`"disposition":"open"`)) {
		t.Fatalf("saved discovery document: %+v", doc)
	}
	entries, err := repo.Outbox(stream)
	fixturekit.Must(t, err)
	found = false
	for _, entry := range entries {
		if entry.TransitionID == source {
			found = entry.Event == notice && entry.Acknowledged && len(entry.History) > 0 && entry.History[len(entry.History)-1].Kind == "acknowledge"
		}
	}
	if !found {
		t.Fatalf("saved discovery notice was not durably acknowledged: %+v", entries)
	}
	manager, err := repo.ManagerThread(stream)
	fixturekit.Must(t, err)
	if len(manager.Turns) != 3 || manager.Turns[0].Request.ID != "request_saved" || manager.Turns[1].Request.Task != delivery.Reference || manager.Turns[1].CompletedAt.IsZero() || manager.Turns[2].Request.TurnID != ownerTurn || manager.Turns[2].Request.Actor.Kind != "owner" || manager.Turns[2].CompletedAt.IsZero() {
		t.Fatalf("saved manager history must contain the original turn, one discovery decision and the explicit owner request: %+v", manager.Turns)
	}
	if old := manager.Turns[0]; old.Request.Prompt != savedOwnerQuestion || old.Response == nil || old.Response.Result.FinalResponse != savedManagerAnswer || old.Response.Result.Session.ID != "saved-session" {
		t.Fatalf("saved manager question, answer or backend session changed: %+v", old)
	}
	calls := turns.Calls()
	if len(calls) != 2 || calls[0].Scope.Turn != manager.Turns[1].Request.TurnID || calls[1].Scope.Turn != ownerTurn {
		t.Fatalf("saved manager invoked models beyond its discovery decision and explicit owner request: %+v", calls)
	}
}

func TestSavedManagerObservationsStayQuietAcrossRestart(t *testing.T) {
	t.Parallel()
	opts, cfg := journey.ConversationFixture(t, "saved-manager-observations-")
	appendManagerConfig(t, opts.Config.Root, managerEndToEndConfig+jevfixture.Config(jevfixture.Key(t, true)))
	saveManagerTrace(t, cfg, false)
	passed, count := journey.CountingSchedule()
	count(&opts)
	opts.Reconciliation.Now = func() time.Time { return time.Now().UTC() }
	provider := &jevfixture.Provider{}
	opts.JevProvider = provider.Factory()
	turns := &fixturekit.ManagerTurns{}
	journey.RunManager(&opts, cfg, turns)
	var advice atomic.Int64
	threads := opts.Threads
	opts.Threads = func(repo *trace.Repository, cfg *config.Config) (coreadapter.Reconciler, error) {
		bound, err := threads(repo, cfg)
		if err != nil {
			return nil, err
		}
		dispatcher := bound.(thread.Dispatcher)
		dispatcher.Runner.Advise = func(context.Context, trace.TurnRequest, coreadapter.Scope) string {
			advice.Add(1)
			return ""
		}
		return dispatcher, nil
	}
	for range 2 {
		s, c := journey.StartT(t, opts)
		repo := s.Sole().Repository
		awaitSavedManagerNotices(t, repo)
		intakefixture.AwaitPasses(t, passed, 3)
		assertSettledUnitNotice(t, repo, fixturekit.Stream, "saved-notice", trace.NoticeKind, "Unit resume is contested.")
		manager, err := repo.ManagerThread(fixturekit.Stream)
		fixturekit.Must(t, err)
		deliveries, err := repo.TaskDeliveries(fixturekit.Stream)
		fixturekit.Must(t, err)
		if len(manager.Turns) != 1 || manager.Turns[0].Request.ID != "request_saved" || len(deliveries) != 0 || len(turns.Calls()) != 0 || advice.Load() != 0 {
			t.Fatalf("unsupported saved observation started work: turns=%+v deliveries=%+v models=%d advice=%d", manager.Turns, deliveries, len(turns.Calls()), advice.Load())
		}
		if old := manager.Turns[0]; old.Request.Prompt != savedOwnerQuestion || old.Response == nil || old.Response.Result.FinalResponse != savedManagerAnswer || old.Response.Result.Session.ID != "saved-session" || old.CompletedAt.IsZero() {
			t.Fatalf("saved manager question, answer or backend session changed: %+v", old)
		}
		contest, found, err := execution.UnitContest(repo, fixturekit.Stream, "resume")
		fixturekit.Must(t, err)
		if !found || contest.ID != "contest-1" {
			t.Fatalf("saved owner-held contest changed: %+v", contest)
		}
		_, held, err := execution.ContestEscalated(repo, fixturekit.Stream, "resume", contest)
		fixturekit.Must(t, err)
		status, err := c.Status(context.Background(), fixturekit.Stream)
		fixturekit.Must(t, err)
		if !held || len(status.Gates) != 1 || status.Gates[0].Kind != "contested" || status.Gates[0].Reference != "resume" {
			t.Fatalf("saved escalation lost its owner hold: held=%v gates=%+v", held, status.Gates)
		}
		assertIncompleteSavedContestUnjudged(t, repo, provider)
		c.Close()
		fixturekit.Must(t, s.Close())
	}
}

func assertIncompleteSavedContestUnjudged(t *testing.T, repo *trace.Repository, provider *jevfixture.Provider) {
	t.Helper()
	docs, err := trace.Read[trace.Document](repo, fixturekit.Stream)
	fixturekit.Must(t, err)
	var judgments []string
	for _, doc := range docs {
		if doc.Header.Schema == "osmia.trace.document" && bytes.HasPrefix([]byte(doc.Path), []byte("judgments/")) {
			judgments = append(judgments, doc.Path)
		}
	}
	if len(judgments) != 0 || len(provider.Requests()) != 0 {
		t.Fatalf("the saved contest lacks its attempts, seal, handed brief and cause, so its owner gate must stay unjudged: judgments=%v provider calls=%d", judgments, len(provider.Requests()))
	}
	result, err := jev.Recorded(repo, fixturekit.Stream, jev.KindEscalatedContest, jev.ContestKey("contest-1"))
	fixturekit.Must(t, err)
	if result.Status != jev.None || result.Recorded {
		t.Fatalf("the incomplete saved contest has a recorded judgment: %+v", result)
	}
	routes, err := router.Records(repo, fixturekit.Stream)
	fixturekit.Must(t, err)
	if len(routes) != 0 {
		t.Fatalf("the incomplete saved contest was routed: %+v", routes)
	}
}

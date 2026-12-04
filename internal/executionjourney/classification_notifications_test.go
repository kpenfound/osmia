package executionjourney

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/jev/jevfixture"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

type classificationActivity struct {
	passed *atomic.Int64
	log    *fixturekit.PromptLog
	mu     sync.Mutex
	advice map[string]int
	routes jevfixture.Transitions
}

func newClassificationActivity() (*classificationActivity, func(*journey.Options)) {
	passed, schedule := journey.CountingSchedule()
	p := &classificationActivity{passed: passed, advice: map[string]int{}, routes: jevfixture.Transitions{Free: true}}
	return p, func(opts *journey.Options) {
		schedule(opts)
		threads := opts.Threads
		opts.Threads = func(repo *trace.Repository, cfg *config.Config) (coreadapter.Reconciler, error) {
			bound, err := threads(repo, cfg)
			if err != nil {
				return nil, err
			}
			dispatcher := bound.(thread.Dispatcher)
			advise := dispatcher.Runner.Advise
			dispatcher.Runner.Advise = func(ctx context.Context, req trace.TurnRequest, scope coreadapter.Scope) string {
				if scope.Role == trace.Manager {
					p.mu.Lock()
					p.advice[req.ID]++
					p.mu.Unlock()
				}
				if advise != nil {
					return advise(ctx, req, scope)
				}
				return ""
			}
			return dispatcher, nil
		}
	}
}

func (p *classificationActivity) attach(f *journey.ShedFixture) {
	if p.log == nil {
		p.log = fixturekit.NewPromptLog(f.Engine)
	}
	service.InspectForTest(f.S.Core()).SetRouterJudge(jevfixture.TransitionJudge(f.S.Now, &p.routes))
}

func (p *classificationActivity) start(t *testing.T, f *journey.ShedFixture) {
	t.Helper()
	f.Start(t)
	p.attach(f)
}

func (p *classificationActivity) assert(t *testing.T, f *journey.ShedFixture, stream config.WorkstreamID, decisions int) {
	t.Helper()
	awaitAcknowledgedNotices(f, t, stream)
	intakefixture.AwaitPasses(t, p.passed, 3)
	intakefixture.Soon(t, "any current contest decision to complete", func() bool {
		manager, err := f.Repository().ManagerThread(stream)
		fixturekit.Must(t, err)
		for _, turn := range manager.Turns {
			if turn.CompletedAt.IsZero() {
				return false
			}
		}
		return true
	})
	awaitAcknowledgedNotices(f, t, stream)
	manager, err := f.Repository().ManagerThread(stream)
	fixturekit.Must(t, err)
	if len(manager.Turns) != decisions {
		t.Fatalf("manager queued %d turns, want %d current contest decisions", len(manager.Turns), decisions)
	}
	deliveries, err := f.Repository().TaskDeliveries(stream)
	fixturekit.Must(t, err)
	reserved := 0
	for _, delivery := range deliveries {
		if delivery.Task.Family == "manager-notification" {
			reserved++
		}
	}
	if reserved != decisions {
		t.Fatalf("reserved %d manager notifications, want %d contest decisions: %+v", reserved, decisions, deliveries)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	advice, models := 0, 0
	for _, n := range p.advice {
		advice += n
	}
	for _, call := range p.log.Turns() {
		if call.Profile == trace.Manager {
			models++
		}
	}
	if advice != decisions || models != decisions {
		t.Fatalf("manager advice=%d models=%d, want only %d contest decisions", advice, models, decisions)
	}
	for _, turn := range manager.Turns {
		delivery, err := f.Repository().TaskDelivery(turn.Request.Task)
		fixturekit.Must(t, err)
		task := delivery.Task
		source, _, _ := strings.Cut(task.Cause, "/")
		tr := intakefixture.TransitionByID(t, f.Repository(), stream, source)
		notice := trace.Notice(source, "unit", fmt.Sprintf("Unit resume is contested: %s.", tr.Reason))
		if task.Family != "manager-notification" || task.Key != trace.UnitSubject("resume") || task.Decision != "resolve contested unit resume" ||
			task.Target != (admission.Target{Project: string(f.Project), Workstream: string(stream), Kind: "notification", ID: trace.UnitSubject("resume")}) ||
			len(task.Evidence) != 2 || task.Evidence[0] != (admission.Evidence{Ref: trace.UnitSubject("resume"), Version: source}) ||
			tr.Subject != trace.UnitSubject("resume") || tr.To != intake.UnitContested || tr.Unit != "resume" ||
			task.Evidence[1] != (admission.Evidence{Ref: fmt.Sprintf("%s/%s/%s", f.Project, stream, source), Version: fmt.Sprint(tr.Revision)}) ||
			task.Cause != source+"/"+notice.ID || turn.CompletedAt.IsZero() || turn.Response == nil {
			t.Fatalf("manager turn %s lacks contested-unit authority: task=%+v source=%+v", turn.Request.ID, task, tr)
		}
		entries, err := f.Repository().Outbox(stream)
		fixturekit.Must(t, err)
		found := false
		for _, entry := range entries {
			if entry.TransitionID == source && entry.Event == notice && entry.Acknowledged {
				found = true
			}
		}
		if !found {
			t.Fatalf("contest decision lacks its exact acknowledged source notice: source=%s expected=%+v", source, notice)
		}
		calls := 0
		for _, call := range p.log.Turns() {
			if call.Name == turn.Request.TurnID {
				calls++
			}
		}
		if calls != 1 || p.advice[turn.Request.ID] != 1 {
			t.Fatalf("contest decision invoked models=%d advice=%d, want one each", calls, p.advice[turn.Request.ID])
		}
	}
	t.Logf("manager activity: %d contest deliveries, enqueues, advice calls and model invocations; zero classification-only activity", decisions)
}

func awaitContestDecision(t *testing.T, f *journey.ShedFixture, stream config.WorkstreamID) {
	t.Helper()
	intakefixture.Soon(t, "the current unraised contest decision to finish", func() bool {
		manager, err := f.Repository().ManagerThread(stream)
		fixturekit.Must(t, err)
		return len(manager.Turns) == 1 && !manager.Turns[0].CompletedAt.IsZero()
	})
}

func assertClassificationReceipt(t *testing.T, f *journey.ShedFixture, stream config.WorkstreamID, turn trace.QueuedTurn, attempts int) {
	t.Helper()
	c := turn.Response.Classification
	current := f.Thread(t, stream, turn.Request.AgentID).Turns[turn.Sequence-1]
	if current.Response == nil || current.Response.ID != turn.Response.ID || !reflect.DeepEqual(current.Response.Classification, c) {
		t.Fatalf("classification changed after settlement: turn=%s classification=%+v", turn.Request.TurnID, current.Response)
	}
	id := trace.EventID(turn.Response.ID, "classification")
	reason := fmt.Sprintf("mason turn %s classified %s: %s; tool counts %v", turn.Request.TurnID, c.Class, c.Evidence, c.ToolCounts)
	if c.Judgment != "" {
		reason += "; Jev judgment " + c.Judgment
	}
	if c.Class == "gave_up" {
		reason += "; unit contested"
	} else if attempts >= f.S.Cfg.Mason.MaxCleanTurns {
		reason += fmt.Sprintf("; clean-turn bound exhausted (%d/%d), unit contested", attempts, f.S.Cfg.Mason.MaxCleanTurns)
	}
	source := intakefixture.TransitionByID(t, f.Repository(), stream, id)
	if source.Subject != id || source.From != "" || source.To != "recorded" || source.Reason != reason ||
		source.Cause != turn.Response.ID || source.Unit != "resume" || source.Actor != intake.MasonActor {
		t.Fatalf("classification source: %+v", source)
	}
	state, err := f.Repository().Workflow(stream, id)
	fixturekit.Must(t, err)
	if state.Value != "recorded" || state.Version != 1 {
		t.Fatalf("classification receipt: %+v", state)
	}
	assertSettledUnitNotice(t, f.Repository(), stream, id, trace.NoticeKind, reason)
	entries, err := f.Repository().Outbox(stream)
	fixturekit.Must(t, err)
	for _, entry := range entries {
		if entry.TransitionID == id && entry.Event != trace.Notice(id, trace.ManagerKey, reason) {
			t.Fatalf("classification event: %+v", entry)
		}
	}
}

func (p *classificationActivity) assertJudgments(t *testing.T, f *journey.ShedFixture, stream config.WorkstreamID, requests []systemone.Request) {
	t.Helper()
	requests = append(append([]systemone.Request(nil), requests...), p.routes.Requests()...)
	docs, err := trace.Read[trace.Document](f.Repository(), stream)
	fixturekit.Must(t, err)
	latest := map[string]jev.Record{}
	for _, doc := range docs {
		if strings.HasPrefix(doc.Path, "judgments/") {
			var record jev.Record
			fixturekit.Must(t, json.Unmarshal([]byte(doc.Content), &record))
			latest[doc.ID] = record
		}
	}
	mason := f.Thread(t, stream, intake.MasonAgent("resume"))
	routes, err := router.Records(f.Repository(), stream)
	fixturekit.Must(t, err)
	transitions, err := trace.Read[trace.Transition](f.Repository(), stream)
	fixturekit.Must(t, err)
	count := 0
	for id, record := range latest {
		authorized := false
		if record.Task == "mason-classification" {
			for _, turn := range mason.Turns {
				if turn.Response != nil && turn.Response.Classification != nil && len(record.Sources) == 1 &&
					record.Sources[0] == (jev.Source{Kind: "turn-request", ID: turn.Request.ID, Revision: turn.Request.Revision}) &&
					record.Scope.Turn == turn.Request.TurnID {
					authorized = true
				}
			}
		}
		for _, route := range routes {
			if record.Task == jev.TransitionTask && route.Judgment == id && classificationWorkflowRoute(route, mason, f.S.Cfg.Mason.MaxCleanTurns) {
				authorized = true
			}
		}
		if record.Task == jev.KindEscalatedContest.Task() {
			for _, tr := range transitions {
				if tr.Subject == trace.UnitSubject("resume") && tr.To == intake.UnitContested && record.Occurrence != nil && record.Occurrence.Key == jev.ContestKey(tr.ID) {
					authorized = true
				}
			}
		}
		if !authorized {
			t.Fatalf("unexpected judgment beyond classification, unit workflow and the owner contest: task=%s occurrence=%+v sources=%+v", record.Task, record.Occurrence, record.Sources)
		}
		count += record.Requests
		if record.Requests > 0 {
			matched := 0
			for _, request := range requests {
				body, err := request.Body(record.Model)
				fixturekit.Must(t, err)
				var sent, stored any
				fixturekit.Must(t, json.Unmarshal(body, &sent))
				fixturekit.Must(t, json.Unmarshal(record.Request, &stored))
				if reflect.DeepEqual(sent, stored) {
					matched++
				}
			}
			if matched != record.Requests {
				t.Fatalf("judgment %s recorded %d provider requests, matched %d; request=%s provider=%+v", id, record.Requests, matched, record.Request, requests)
			}
		}
	}
	if count != len(requests) {
		t.Fatalf("provider made %d calls, want exactly the %d recorded authorized requests", len(requests), count)
	}
}

func classificationWorkflowRoute(route router.Record, mason trace.Thread, bound int) bool {
	if route.Subject != trace.UnitSubject(mason.Identity.Unit) {
		return false
	}
	switch route.Trigger {
	case execution.TriggerMasonEndedClean, execution.TriggerTurnFailed:
		for _, turn := range mason.Turns {
			if turn.Response == nil || route.Cause != turn.Response.ID {
				continue
			}
			c := turn.Response.Classification
			return int(turn.Sequence) >= bound || c != nil && c.Class == "gave_up"
		}
	case execution.TriggerMasonDone:
		for _, turn := range mason.Turns {
			if turn.Response != nil && route.Cause == turn.Response.ID && turn.Response.Result.Outcome != nil && turn.Response.Result.Outcome.Status == execution.MasonDone {
				return true
			}
		}
	case execution.TriggerOwnerRuling:
		return route.From == intake.UnitContested && route.Default == intake.UnitImplementing && route.Authority == router.AuthorityOwner
	case execution.TriggerChecksPassed:
		return route.From == intake.UnitChecking && route.Default == intake.UnitReviewing
	}
	return false
}

package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/climb"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/trace"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	diagnosticWait  = 5 * time.Second
	diagnosticLines = 24
)

func (c *climbFixture) diagnosticTrace(cfg *config.Config) (repository *trace.Repository, live bool, closeTrace func(), err error) {
	select {
	case <-c.serviceDone:
		repository, err = trace.Open(cfg.Root, cfg.Project)
		if err != nil {
			return nil, false, nil, err
		}
		return repository, false, func() { _ = repository.Close() }, nil
	default:
	}
	project := c.s.sole()
	if project == nil || project.repository == nil {
		return nil, true, nil, errors.New("the running service holds no project trace")
	}
	return project.repository, true, func() {}, nil
}

type deliveryState struct {
	t     *testing.T
	lines int
}

func (d *deliveryState) log(format string, args ...any) {
	if d.lines++; d.lines <= diagnosticLines {
		d.t.Logf("delivery state: "+format, args...)
	}
}

func (d *deliveryState) unavailable(what string, err error) bool {
	if err != nil {
		d.log("%s unavailable: %v", what, err)
	}
	return err != nil
}

func (c *climbFixture) logDelivery(t *testing.T, repository *trace.Repository, stream config.WorkstreamID, live bool) {
	ctx, cancel := context.WithTimeout(context.Background(), diagnosticWait)
	defer cancel()
	d := &deliveryState{t: t}
	if feature, err := repository.Workflow(stream, trace.FeatureSubject); !d.unavailable("feature", err) {
		review, err := repository.Workflow(stream, delivery.FinalReviewSubject)
		d.log("feature=%s/%d final-review=%s/%d error=%v", feature.Value, feature.Version, review.Value, review.Version, err)
	}
	if rec, found, err := climb.ReadConclusion(repository, stream); !d.unavailable("conclusion", err) {
		d.log("conclusion found=%v phase=%s attempts=%d kept-none=%v rebased=%s", found, rec.Phase, rec.Attempts, found && rec.KeptNone(), rec.Rebased)
	}
	report, found, err := delivery.LatestFinalReport(repository, stream)
	if !d.unavailable("final report", err) {
		d.log("final report found=%v review=%d outcome=%s commit=%s seal=%d spec=%d plan=%d charter=%d turn=%s", found, report.Review, report.Outcome, report.Commit, report.Seal, report.Spec, report.Plan, report.Charter, report.Turn)
	}
	if review, _, approval, err := delivery.DeliveryDocuments(repository, stream); !d.unavailable("delivery documents", err) {
		_, briefed, err := delivery.BriefForReport(repository, stream, report, review.Revision)
		d.log("review revision=%d approved=%v brief recorded=%v error=%v", review.Revision, approval != nil, briefed, err)
	}
	if push, found, err := delivery.CurrentPush(repository, stream); !d.unavailable("publication", err) {
		d.log("publication found=%v %+v", found, push)
	}
	if checks, err := delivery.PresentChecks(repository, stream, report.Review, report.Commit); !d.unavailable("checks", err) {
		d.log("checks %+v", checks)
	}
	c.logDeliveryGate(ctx, d, repository, stream, live)
	transition, _ := delivery.FinalReviewIDs(report.Review)
	source := transition + "-" + report.Outcome
	if entries, err := repository.Outbox(stream); !d.unavailable("events", err) {
		for _, e := range entries {
			if e.TransitionID != source || e.Event.Operation != nil {
				continue
			}
			d.log("event %s kind=%s acknowledged=%v claim=%+v history=%+v", e.Event.ID, e.Event.Kind, e.Acknowledged, e.Claim, e.History)
			if live {
				task, observed := c.s.notificationTask(ctx, repository, stream, e)
				identity := "none"
				if task.Decision != "" {
					identity = task.Identity()
				}
				d.log("event %s decision=%q delivery=%s admission=%s complete=%v %q", e.Event.ID, task.Decision, identity, observed.Disposition, observed.Complete, observed.Explanation)
			}
		}
	}
	if deliveries, err := repository.TaskDeliveries(stream); !d.unavailable("task deliveries", err) {
		for _, v := range deliveries {
			if v.Task.Family == notificationFamily {
				d.log("reserved %s decision=%q turn=%s continuations=%d", v.Reference.Delivery, v.Task.Decision, v.Request.TurnID, len(v.Continuations))
			}
		}
	}
	if manager, err := repository.ManagerThread(stream); !d.unavailable("manager", err) {
		d.log("manager status=%s active=%q turns=%d", manager.Status, manager.Active, len(manager.Turns))
		for _, q := range manager.Turns[max(0, len(manager.Turns)-8):] {
			admitted, failure := "none", ""
			if q.Admission != nil {
				admitted = fmt.Sprintf("%s %q", q.Admission.Assessment.Disposition, q.Admission.Assessment.Explanation)
			}
			if q.Response != nil {
				failure = q.Response.Failure
			}
			d.log("manager turn %s task=%s status=%s claimed=%v attempts=%d captured=%v completed=%v admission=%s failure=%q", q.Request.TurnID, q.Request.Task.Delivery, q.Status(), q.Claim != nil, len(q.Attempts), q.Response != nil, !q.CompletedAt.IsZero(), admitted, failure)
		}
	}
}

func (c *climbFixture) logDeliveryGate(ctx context.Context, d *deliveryState, repository *trace.Repository, stream config.WorkstreamID, live bool) {
	if !live {
		d.log("delivery gate and inbox unavailable: the service has stopped")
		return
	}
	needed, err := c.s.delivery().ManagerBriefNeeded(ctx, repository, stream)
	if !d.unavailable("brief gate", err) {
		d.log("brief needed=%v", needed)
	}
	if p, apiFault := c.s.delivery().PresentDelivery(ctx, repository.Project(), stream, repository); apiFault != nil {
		d.log("presentation unavailable: %s %s", apiFault.Code, apiFault.Message)
	} else {
		state := ""
		if p.Brief != nil {
			state = p.Brief.State
		}
		d.log("presentation review=%d revision=%d commit=%s brief=%q approval=%v delivered=%v", p.Report.Review, p.ReviewRevision, p.Report.Commit, state, p.Approval != nil, p.Delivered)
	}
	if entry, open, err := c.s.deliveryEntry(ctx, repository, stream); !d.unavailable("delivery card", err) {
		d.log("delivery card open=%v options=%v", open, entry.Options)
	}
	if inbox, err := c.c.Inbox(ctx); !d.unavailable("inbox", err) {
		var kinds []string
		for _, e := range inbox.Entries {
			kinds = append(kinds, fmt.Sprintf("%s/%s", e.Kind, e.Workstream))
		}
		d.log("inbox %v", kinds)
	}
}

type briefTurns struct {
	mu     sync.Mutex
	starts []string
}

func (b *briefTurns) started() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.starts...)
}

func (j *climbJourney) scriptBriefTurns(script func(ctx context.Context, first bool) error) *briefTurns {
	b := &briefTurns{}
	engine := j.shedFixture.engine
	engine.Mu.Lock()
	defer engine.Mu.Unlock()
	fallback := engine.Turns["*"]
	engine.Turns["*"] = func(ctx context.Context, req agent.Request, verified *agent.Turn, tools *mcp.ClientSession) (*agent.Result, error) {
		briefs, err := j.briefRequests()
		if err != nil {
			return nil, err
		}
		if !briefs[req.Name] {
			return fallback(ctx, req, verified, tools)
		}
		b.mu.Lock()
		b.starts = append(b.starts, req.Name)
		first := b.starts[0] == req.Name
		b.mu.Unlock()
		if err := script(ctx, first); err != nil {
			return nil, err
		}
		return fallback(ctx, req, verified, tools)
	}
	return b
}

func (j *climbJourney) briefDeliveries() ([]trace.TaskDelivery, error) {
	deliveries, err := j.repository().TaskDeliveries(j.workstream())
	if err != nil {
		return nil, err
	}
	var out []trace.TaskDelivery
	for _, d := range deliveries {
		if d.Task.Family == notificationFamily && d.Task.Key == delivery.FinalReviewSubject && d.Request.AgentID == trace.Manager {
			out = append(out, d)
		}
	}
	return out, nil
}

func (j *climbJourney) briefRequests() (map[string]bool, error) {
	out := map[string]bool{}
	if j.workstream() == "" {
		return out, nil
	}
	if feature, err := j.repository().Workflow(j.workstream(), trace.FeatureSubject); err != nil || feature.Value != intake.AssembledState {
		return out, err
	}
	deliveries, err := j.briefDeliveries()
	for _, d := range deliveries {
		for _, req := range d.Requests() {
			out[req.TurnID] = true
		}
	}
	return out, err
}

package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

const ProjectSpecDraftInputDocument = "project-spec-draft-input"

// ProjectSpecDraftInput pins the documents shown to one architect turn. It is
// recorded atomically with the drafting transition and reused after a restart.
// Problems is why the previous draft was refused, and Note what the manager
// or the owner asked the architect to change; the turn's prompt carries
// both.
type ProjectSpecDraftInput struct {
	Turn     string                           `json:"turn"`
	Members  map[config.WorkstreamID]shed.Pin `json:"members"`
	Guarded  map[config.WorkstreamID]shed.Pin `json:"guarded,omitempty"`
	Problems string                           `json:"problems,omitempty"`
	Note     string                           `json:"note,omitempty"`
}

// ProjectSpecDraftAttempts is how many drafts of a workgroup's project spec,
// its first draft or a guarded contract redraft, the service asks for on its
// own. Once that many are refused in a row, the manager is told and the
// next draft waits for its request.
const ProjectSpecDraftAttempts = 3

// ProjectSpecDraftRequestCause is the cause of a drafting transition the manager
// or the owner asked for. It starts a new run of attempts.
const ProjectSpecDraftRequestCause = "project-spec-draft-request"

// ProjectSpecDraftFailures returns how many drafts have been refused since the
// latest requested draft or the latest recorded one, and the latest refusal.
func ProjectSpecDraftFailures(wt *trace.Repository, host config.WorkstreamID) (int, trace.Transition, error) {
	transitions, err := trace.Read[trace.Transition](wt, host)
	if err != nil {
		return 0, trace.Transition{}, err
	}
	failures, last := 0, trace.Transition{}
	for _, tr := range transitions {
		if tr.Subject != ProjectSpecDraftSubject {
			continue
		}
		switch {
		case tr.To == "drafting" && tr.Cause == ProjectSpecDraftRequestCause, tr.To == "drafted":
			failures, last = 0, trace.Transition{}
		case tr.To == "failed":
			failures, last = failures+1, tr
		}
	}
	return failures, last, nil
}

func ChangedContractCriterion(slice trace.Slice, content string) int {
	before, after := plan.ParseSpec(slice.Spec), plan.ParseSpec(content)
	for _, n := range slice.ContractCriteria {
		old, had := before.Criterion(n)
		next, has := after.Criterion(n)
		if !had || !has || old.Text != next.Text {
			return n
		}
	}
	return 0
}
func MemberSliceRefreshAllowed(slice trace.Slice, spec, _ string) bool {
	return ChangedContractCriterion(slice, spec) == 0
}
func ReadProjectSpecDraftInput(wt *trace.Repository, host config.WorkstreamID) (ProjectSpecDraftInput, int, error) {
	docs, err := trace.DocumentsByID(wt, host, ProjectSpecDraftInputDocument)
	if err != nil {
		return ProjectSpecDraftInput{}, 0, err
	}
	var latest trace.Document
	for _, d := range docs {
		if d.ID == ProjectSpecDraftInputDocument && d.Revision > latest.Revision {
			latest = d
		}
	}
	var input ProjectSpecDraftInput
	if latest.Revision != 0 {
		err = json.Unmarshal([]byte(latest.Content), &input)
	}
	return input, latest.Revision, err
}
func PinnedMemberSpecAndPlan(repo *trace.Repository, member config.WorkstreamID, pin shed.Pin) (string, string, error) {
	spec, err := trace.Get[trace.Document](repo, member, plan.SpecDocument, pin.Spec)
	if err != nil {
		return "", "", err
	}
	graph, err := trace.Get[trace.Document](repo, member, plan.PlanDocument, pin.Plan)
	return spec.Content, graph.Content, err
}
func (s *Controller) ContractGuardRefusal(wt *trace.Repository, g trace.Workgroup, spec trace.ProjectSpec) (string, error) {
	for _, member := range g.Members[1:] {
		_, _, repo, api := s.ConversationTrace(string(member))
		if api != nil {
			return "", fmt.Errorf("workstream %s: %s", member, api.Message)
		}
		content, _, err := MemberSpecAndPlan(repo, member)
		if err != nil {
			return "", err
		}
		slice, ok := trace.SliceFor(spec, member)
		if !ok {
			continue
		}
		if n := ChangedContractCriterion(slice, content); n != 0 {
			message := fmt.Sprintf("workgroup %s, member %s, criterion %d: the project spec's contracts are being redrafted; read the packet again", g.ID, member, n)
			state, err := wt.Workflow(g.Members[0], ProjectSpecDraftSubject)
			if err != nil {
				return "", err
			}
			if state.Value == "failed" {
				transitions, err := trace.Read[trace.Transition](wt, g.Members[0])
				if err != nil {
					return "", err
				}
				for i := len(transitions) - 1; i >= 0; i-- {
					tr := transitions[i]
					if tr.Subject == ProjectSpecDraftSubject && tr.To == "failed" {
						message += "; redraft failed: " + tr.Reason
						break
					}
				}
			}
			return message, nil
		}
	}
	return "", nil
}
func (s *Controller) SnapshotProjectSpecDraft(members []trace.CrossRepoMember, spec trace.ProjectSpec) (ProjectSpecDraftInput, error) {
	input := ProjectSpecDraftInput{Members: map[config.WorkstreamID]shed.Pin{}, Guarded: map[config.WorkstreamID]shed.Pin{}}
	for _, m := range members {
		pin, err := latestPin(m.Project, m.Workstream)
		if err != nil {
			return input, err
		}
		input.Members[m.Workstream] = pin
		content, _, err := PinnedMemberSpecAndPlan(m.Project, m.Workstream, pin)
		if err != nil {
			return input, err
		}
		if slice, ok := trace.SliceFor(spec, m.Workstream); ok && ChangedContractCriterion(slice, content) != 0 {
			input.Guarded[m.Workstream] = pin
		}
	}
	return input, nil
}
func ProjectSpecDraftRecorded(wt *trace.Repository, turn string) (bool, error) {
	docs, err := trace.DocumentsByID(wt, "", trace.ProjectSpecsDocument)
	if err != nil {
		return false, err
	}
	for _, d := range docs {
		if d.ID == trace.ProjectSpecsDocument && d.Cause == turn {
			return true, nil
		}
	}
	return false, nil
}

// SupersedeUnpinnedProjectSpecDraft settles an unpinned turn without recording
// its output, so its replacement can run with an explicit member snapshot.
func (s *Controller) SupersedeUnpinnedProjectSpecDraft(ctx context.Context, wt *trace.Repository, host config.WorkstreamID, turn string) error {
	t, err := wt.Thread(host, architectAgent)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, q := range t.Turns {
		if q.Request.TurnID != turn || !q.CompletedAt.IsZero() {
			continue
		}
		switch {
		case q.Response != nil:
			op, err := thread.TurnOperation(wt.Project(), "project-spec-draft", thread.TurnInput{Workstream: host, Agent: architectAgent, Turn: turn})
			if err != nil {
				return err
			}
			dispatcher := thread.Dispatcher{Runner: s.ThreadRunner(s.Current(), wt, nil, s.Now)}
			_, err = dispatcher.Apply(ctx, op)
			return err
		case q.Claim != nil:
			return wt.AbandonTurn(ctx, host, architectAgent, turn, s.Now())
		default:
			_, err := wt.SettleTurnAdmission(ctx, host, architectAgent, turn, "", workgroupObservation(admission.Obsolete, "the project spec draft has no current task authority; a pinned turn supersedes it"), s.Now())
			return workgroupReadError(err)
		}
	}
	return nil
}
func (s *Controller) FinishProjectSpecDraft(ctx context.Context, wt *trace.Repository, host config.WorkstreamID, turn string) error {
	state, err := wt.Workflow(host, ProjectSpecDraftSubject)
	if err != nil {
		return err
	}
	_, err = wt.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: turn + "-drafted", Revision: 1, Project: wt.Project(), Workstream: host, At: s.Now(), Actor: ProjectSpecDraftActor, Cause: turn}, Subject: ProjectSpecDraftSubject, From: state.Value, To: "drafted", Reason: "the project spec is recorded, covering every member"}})
	return err
}

package lifecycle

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/amendment"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

// WorkgroupTaskFamily identifies tasks authorized by a shared specification or change journal.
const WorkgroupTaskFamily = "workgroup"

// ProjectSpecTask pins a shared architect task to its recorded input and workflow.
func ProjectSpecTask(wt *trace.Repository, g trace.Workgroup, input ProjectSpecDraftInput) (admission.Task, error) {
	if len(g.Members) < 2 || !ChangeSharedRepository(g, wt) {
		return admission.Task{}, fmt.Errorf("shared draft has no workgroup authority")
	}
	host := g.Members[0]
	current, revision, err := ReadProjectSpecDraftInput(wt, host)
	if err != nil {
		return admission.Task{}, err
	}
	if revision == 0 || current.Turn != input.Turn || taskHash(current) != taskHash(input) {
		return admission.Task{}, fmt.Errorf("shared draft has no matching recorded input")
	}
	state, err := wt.Workflow(host, ProjectSpecDraftSubject)
	if err != nil {
		return admission.Task{}, err
	}
	spec, _, err := trace.ProjectSpecFor(wt, g.ID)
	if err != nil {
		return admission.Task{}, err
	}
	return admission.Task{
		Family: WorkgroupTaskFamily, Key: input.Turn,
		Target: admission.Target{Project: string(wt.Project()), Workstream: string(host), ID: string(g.ID), Kind: ProjectSpecDraftSubject, Member: architectAgent},
		Cause:  ProjectSpecDraftInputDocument, Decision: ProjectSpecDraftTool,
		Evidence: []admission.Evidence{
			{Ref: ProjectSpecDraftInputDocument, Version: fmt.Sprint(revision)},
			{Ref: ProjectSpecDraftSubject, Version: fmt.Sprint(state.Version)},
			{Ref: "selected-members", Version: taskHash(g)},
			{Ref: "project-spec", Version: taskHash(spec)},
			{Ref: "draft-input", Version: taskHash(input)},
		},
	}, nil
}

// DeltaTask pins a contribution to its phase input rather than sibling contributions.
func DeltaTask(wt *trace.Repository, c WorkgroupChange, agent, tool string) (admission.Task, error) {
	docs, err := trace.Read[trace.Document](wt, c.Host)
	if err != nil {
		return admission.Task{}, err
	}
	basis := deltaTaskBasis(c)
	revision := 0
	for _, doc := range docs {
		if doc.ID != WorkgroupChangeDocument(c.ID) {
			continue
		}
		var recorded WorkgroupChange
		if err := json.Unmarshal([]byte(doc.Content), &recorded); err != nil {
			continue
		}
		if deltaTaskBasis(recorded) == basis && (revision == 0 || doc.Revision < revision) {
			revision = doc.Revision
		}
	}
	if revision == 0 {
		return admission.Task{}, fmt.Errorf("delta phase has no recorded input")
	}
	return admission.Task{
		Family: WorkgroupTaskFamily, Key: DeltaTurnID(c, agent, tool),
		Target: admission.Target{Project: string(wt.Project()), Workstream: string(c.Host), ID: string(c.Workgroup), Kind: DeltaTurnAction, Unit: c.ID, Member: agent},
		Cause:  WorkgroupChangeDocument(c.ID), Decision: tool,
		Evidence: []admission.Evidence{
			{Ref: WorkgroupChangeDocument(c.ID) + "/phase", Version: fmt.Sprint(revision)},
			{Ref: "delta-input", Version: basis},
		},
	}, nil
}

func deltaTaskBasis(c WorkgroupChange) string {
	c.Revision = 0
	c.Failure, c.FailureSettled = "", false
	if c.State != "answering" {
		c.Debate = nil
	}
	return taskHash(c)
}

func taskHash(value any) string {
	data, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func workgroupObservation(disposition admission.Disposition, explanation string) admission.Assessment {
	return admission.Assessment{Disposition: disposition, Complete: disposition != admission.Unknown, Explanation: explanation}
}

// AssessWorkgroupTask reads the original owning trace independently of its dispatch controller.
// It never advances a change, opens retired member history or supplies additional permission.
func (s *Controller) AssessWorkgroupTask(ctx context.Context, wt *trace.Repository, task admission.Task) admission.Assessment {
	if err := ctx.Err(); err != nil {
		return workgroupObservation(admission.Unknown, err.Error())
	}
	if task.Family != WorkgroupTaskFamily || task.Target.Project != string(wt.Project()) {
		return workgroupObservation(admission.Unknown, "workgroup task belongs to another authority")
	}
	groups, _, err := trace.Workgroups(wt)
	if err != nil {
		return workgroupObservation(admission.Unknown, err.Error())
	}
	index := slices.IndexFunc(groups, func(g trace.Workgroup) bool { return string(g.ID) == task.Target.ID })
	if index < 0 {
		return workgroupObservation(admission.Unknown, "workgroup authority is unavailable")
	}
	g := groups[index]
	if len(g.Members) == 0 || string(g.Members[0]) != task.Target.Workstream {
		return workgroupObservation(admission.Unknown, "workgroup task host differs from its authority")
	}
	switch task.Target.Kind {
	case ProjectSpecDraftSubject:
		return s.assessProjectSpecTask(ctx, wt, g, task)
	case DeltaTurnAction:
		return s.assessDeltaTask(ctx, wt, g, task)
	default:
		return workgroupObservation(admission.Unknown, "unsupported workgroup task")
	}
}

func (s *Controller) assessProjectSpecTask(ctx context.Context, wt *trace.Repository, g trace.Workgroup, task admission.Task) admission.Assessment {
	if !ChangeSharedRepository(g, wt) || task.Target.Member != architectAgent || task.Decision != ProjectSpecDraftTool {
		return workgroupObservation(admission.Obsolete, "shared draft has a different agent or delivery tool")
	}
	host := g.Members[0]
	if _, _, approved, err := trace.ReadGroupApproval(wt, host); err != nil {
		return workgroupObservation(admission.Unknown, err.Error())
	} else if approved {
		return workgroupObservation(admission.Obsolete, "group approval already owns the shared specification")
	}
	state, err := wt.Workflow(host, ProjectSpecDraftSubject)
	if err != nil {
		return workgroupObservation(admission.Unknown, err.Error())
	}
	input, revision, err := ReadProjectSpecDraftInput(wt, host)
	if err != nil {
		return workgroupObservation(admission.Unknown, err.Error())
	}
	if state.Value != "drafting" || revision == 0 || input.Turn != task.Key {
		return workgroupObservation(admission.Obsolete, "shared draft is superseded or has no pinned member input")
	}
	if recorded, err := ProjectSpecDraftRecorded(wt, input.Turn); err != nil {
		return workgroupObservation(admission.Unknown, err.Error())
	} else if recorded {
		return workgroupObservation(admission.Obsolete, "shared draft contribution is already recorded")
	}
	if _, err := os.Stat(filepath.Join(s.ProjectSpecTurnDirectoryFor(host), task.Key, "output", "project-spec.json")); err == nil {
		return workgroupObservation(admission.Pending, "captured shared draft output awaits reconciliation")
	} else if !errors.Is(err, os.ErrNotExist) {
		return workgroupObservation(admission.Unknown, err.Error())
	}
	live, err := s.LiveWorkgroupMembers(g)
	if err != nil {
		return workgroupObservation(admission.Unknown, err.Error())
	}
	if len(live) != len(g.Members)-1 {
		return workgroupObservation(admission.Obsolete, "shared draft requires every selected member to remain live")
	}
	members, err := s.CrossRepoMemberRepos(ctx, g)
	if err != nil {
		return workgroupObservation(admission.Unknown, err.Error())
	}
	spec, _, err := trace.ProjectSpecFor(wt, g.ID)
	if err != nil {
		return workgroupObservation(admission.Unknown, err.Error())
	}
	current, err := s.SnapshotProjectSpecDraft(members, spec)
	if err != nil {
		return workgroupObservation(admission.Unknown, err.Error())
	}
	if !maps.Equal(input.Members, current.Members) || !maps.Equal(input.Guarded, current.Guarded) {
		return workgroupObservation(admission.Obsolete, "selected member or guarded contract revisions changed")
	}
	expected, err := ProjectSpecTask(wt, g, input)
	if err != nil {
		return workgroupObservation(admission.Unknown, err.Error())
	}
	return admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: expected.Evidence, Explanation: "shared architect contribution remains outstanding"}.ForTask(task, s.Now())
}

func (s *Controller) assessDeltaTask(ctx context.Context, wt *trace.Repository, g trace.Workgroup, task admission.Task) admission.Assessment {
	changes, err := ReadChanges(wt, g.Members[0])
	if err != nil {
		return workgroupObservation(admission.Unknown, err.Error())
	}
	index := slices.IndexFunc(changes, func(c WorkgroupChange) bool { return c.ID == task.Target.Unit })
	if index < 0 {
		return workgroupObservation(admission.Unknown, "delta journal is unavailable")
	}
	c := changes[index]
	if c.Host != g.Members[0] || c.Workgroup != g.ID {
		return workgroupObservation(admission.Unknown, "delta journal differs from its owning authority")
	}
	agent, tool := task.Target.Member, task.Decision
	if task.Key != DeltaTurnID(c, agent, tool) || !missingDeltaContribution(c, agent, tool) {
		return workgroupObservation(admission.Obsolete, "delta phase, attempt or expected contribution is superseded")
	}
	if ChangeSharedRepository(g, wt) {
		approval, _, found, err := trace.ReadGroupApproval(wt, c.Host)
		if err != nil {
			return workgroupObservation(admission.Unknown, err.Error())
		}
		if !found || !approval.Complete {
			return workgroupObservation(admission.Pending, "delta waits for completed group approval")
		}
		if _, approved, err := s.WorkgroupMembers(ctx, g); err != nil {
			return workgroupObservation(admission.Unknown, err.Error())
		} else if !approved {
			return workgroupObservation(admission.Unknown, "approved member identities are unavailable")
		}
	}
	members := s.ChangeMembers(g, wt)
	if len(members) != len(c.Members) || slices.ContainsFunc(members, func(id config.WorkstreamID) bool {
		return !slices.ContainsFunc(c.Members, func(m amendment.Member) bool { return m.Workstream == id })
	}) {
		return workgroupObservation(admission.Obsolete, "selected delta membership changed")
	}
	before, found, err := ChangeProjectSpec(g, wt)
	if err != nil {
		return workgroupObservation(admission.Unknown, err.Error())
	}
	live := 0
	for _, member := range members {
		if a, retired := s.ArchivedWorkstream(string(member)); retired {
			if ChangeSharedRepository(g, wt) && a.Workgroup != g.ID {
				return workgroupObservation(admission.Unknown, "retired member differs from the shared authority")
			}
			continue
		}
		repo, err := s.ChangeMemberRepository(wt, member)
		if err != nil {
			return workgroupObservation(admission.Unknown, err.Error())
		}
		if _, err := repo.Workflow(member, trace.FeatureSubject); err != nil {
			return workgroupObservation(admission.Unknown, err.Error())
		}
		if !found {
			text, graph, err := MemberSpecAndPlan(repo, member)
			if err != nil {
				return workgroupObservation(admission.Unknown, err.Error())
			}
			slice, ok := trace.SliceFor(c.Before, member)
			if !ok || slice.Spec != text || slice.Plan != graph {
				return workgroupObservation(admission.Obsolete, "delta member input differs from its before snapshot")
			}
		}
		live++
	}
	if live == 0 {
		return workgroupObservation(admission.Pending, "delta has no live member to supply context")
	}
	if found && !SameProjectSpec(before, c.Before) {
		return workgroupObservation(admission.Obsolete, "delta before snapshot differs from current approved text")
	}
	expected, err := DeltaTask(wt, c, agent, tool)
	if err != nil {
		return workgroupObservation(admission.Unknown, err.Error())
	}
	return admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: expected.Evidence, Explanation: "delta contribution remains outstanding"}.ForTask(task, s.Now())
}

func missingDeltaContribution(c WorkgroupChange, agent, tool string) bool {
	switch tool {
	case DeltaDraftTool:
		return agent == architectAgent && c.State == "drafting"
	case DeltaReplyTool:
		return agent == architectAgent && c.State == "answering" && c.Reply == ""
	case DeltaReviewTool:
		for n := 1; n <= c.Reviewers; n++ {
			if agent == committeeAgent(n) {
				return c.State == "debating" && !NameRecorded(c, agent, tool)
			}
		}
	}
	return false
}

func (s *Controller) workgroupTurn(ctx context.Context, wt *trace.Repository, request trace.TurnRequest) (string, error) {
	th, err := wt.Thread(request.Workstream, request.AgentID)
	if err != nil {
		return "", err
	}
	current := sharedTurn(th, request).TurnID
	for _, q := range th.Turns {
		if q.Request.TurnID != current {
			continue
		}
		if q.Claim != nil && q.Response == nil && q.Admission == nil && q.CompletedAt.IsZero() {
			live, err := wt.CurrentTurnClaim(request.Workstream, q.Claim)
			if err != nil || live {
				return current, err
			}
			if err := s.RecoverThread(ctx, s.Current(), wt, request.Workstream, th); err != nil {
				return "", err
			}
			return s.workgroupTurn(ctx, wt, request)
		}
		if q.Response != nil && q.CompletedAt.IsZero() {
			op, err := thread.TurnOperation(wt.Project(), current, thread.TurnInput{Workstream: request.Workstream, Agent: request.AgentID, Turn: current})
			if err != nil {
				return "", err
			}
			d := thread.Dispatcher{Runner: s.ThreadRunner(s.Current(), wt, nil, s.Now)}
			if _, err := d.Apply(ctx, op); err != nil {
				return "", err
			}
		}
		if q.Response != nil && q.Response.Stop == nil && q.Status() == "interrupted" {
			next, err := s.RecoverWorkgroup(ctx, wt, request.Workstream, request.AgentID, current, request.Profile)
			if err != nil {
				return "", err
			}
			if next != "" {
				return next, nil
			}
		}
		return current, nil
	}
	return "", &admission.Blocked{Assessment: workgroupObservation(admission.Unknown, "shared turn history is unavailable")}
}

func deltaAdmissionResult(err error) (coreadapter.OperationResult, error) {
	var blocked *admission.Blocked
	if errors.As(err, &blocked) && blocked.Assessment.Disposition == admission.Obsolete {
		return coreadapter.OperationResult{Outcome: admission.SuppressedOutcome, Evidence: blocked.Assessment.Explanation}, nil
	}
	return coreadapter.OperationResult{}, err
}

func sharedTurn(th trace.Thread, root trace.TurnRequest) trace.TurnRequest {
	current := root
	for range len(th.Turns) {
		advanced := false
		for _, q := range th.Turns {
			if q.Request.ParentTurn == current.TurnID && q.Request.Task == root.Task && root.Task != (admission.Reference{}) {
				current, advanced = q.Request, true
				break
			}
		}
		if !advanced {
			break
		}
	}
	return current
}

func workgroupReadError(err error) error {
	if err == nil {
		return nil
	}
	var blocked *admission.Blocked
	if errors.As(err, &blocked) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &admission.Blocked{Assessment: workgroupObservation(admission.Unknown, err.Error())}
}

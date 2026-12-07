package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kinds"
	"github.com/kpenfound/osmia/internal/trace"
)

const DesignStartSubject = "design-production-start"

// DesignWorkgroupStream is the stable workgroup address separate from a design session.
func DesignWorkgroupStream(project config.ProjectID, session config.WorkstreamID) config.WorkstreamID {
	return HandInWorkstream(project, "workgroup-from-design-"+string(session))
}

const DesignSelectionDocument = "design-selection"

const DesignSelectionPath = "owner/projects.json"

const DesignStartIntentDocument = "design-start-intent"

// NewProjectHandedLine is the fixed line that opens the handed input of the
// member for a project the start created.
const NewProjectHandedLine = "This project's repository is new and holds only a README. Its first unit must set up `dagger check`."

// DesignHandoffTitleSubject is the workflow subject of the one request that
// asks the manager to title the work a design start began. Its
// transition is recorded with the request's outbox notice, so a repeated
// start records neither again.
const DesignHandoffTitleSubject = "design-handoff-title"

// DesignHandoffTitleTransition identifies the transition that records the
// hand-off title request of a workstream.
const DesignHandoffTitleTransition = "design-handoff-title"

// HandoffTitleOpening opens the body of every hand-off title request.
const HandoffTitleOpening = "The owner started work from the design brief handed in at " + DesignBriefPath + "."

// HandoffTitleBody is the body of the notice that asks the manager to
// title the started work: a single workstream when workgroup is false,
// otherwise the workgroup the brief was handed to every member of. The title
// is the status goal, set with the status tool under its usual rules. handed
// is the brief with the design transcript attached, which the new thread of the
// manager opens from.
func HandoffTitleBody(workgroup bool, handed string) string {
	subject := "this workstream"
	if workgroup {
		subject = "this workgroup, handed to every member"
	}
	return HandoffTitleOpening + " Title the started work for " + subject + ": call set_status now with a goal that is its title, one sentence written for the owner from the brief, and the rest of the status as its rules require." +
		"\n\nThis is the start of your own conversation: the design conversation ran on the design agent's thread and none of it is continued here. The brief and the design transcript it was handed in with follow.\n\n" + handed
}

// RequestHandoffTitle records, in the trace of stream, the notice that asks
// the manager for the started work's title, once. The transition
// carries the handed brief's timestamp, so a retry of the start repeats the
// committed transition and records nothing more. stream is the workstream
// whose manager thread opens from the brief.
func (s *Controller) RequestHandoffTitle(ctx context.Context, r *trace.Repository, stream config.WorkstreamID, handed trace.Document, workgroup bool) error {
	h := OwnerHeader(DesignHandoffTitleTransition, r.Project(), stream, DesignStartTransition, handed.At)
	_, err := r.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: h, Subject: DesignHandoffTitleSubject, To: "requested",
		Reason: "the owner started work from the design brief; the manager titles it through its status"},
		Events: []trace.Event{trace.Notice(h.ID, "title", HandoffTitleBody(workgroup, handed.Content))}})
	return err
}

// DesignStartIntent binds the owner-started text, revision, workstream kind
// and ordered list before any handed input, owner decision or member
// allocation is recorded. Kind is empty only in an intent recorded before
// kinds existed, and reads as Feature.
// Projects holds the existing projects of the pinned brief. NewProject is the
// project that brief asks the start to create, and Creation is the identity of
// that creation: the ID the new project will have, recorded before anything is
// written on GitHub.
type DesignStartIntent struct {
	Comparison    string             `json:"comparison,omitempty"`
	BriefRevision int                `json:"brief_revision"`
	Kind          string             `json:"kind,omitempty"`
	Projects      []config.ProjectID `json:"projects"`
	NewProject    *api.NewProject    `json:"new_project,omitempty"`
	Creation      config.ProjectID   `json:"creation,omitempty"`
	Handed        trace.Document     `json:"handed"`
}

// Selected is the ordered project list the start allocates: the brief's
// existing projects, then the project the start created.
func (i DesignStartIntent) Selected() []config.ProjectID {
	selected := slices.Clone(i.Projects)
	if i.NewProject != nil {
		selected = append(selected, i.Creation)
	}
	return selected
}

// MemberHanded is the handed input of one member: the pinned input, opened by
// the fixed line for the member that is the new project.
func (i DesignStartIntent) MemberHanded(handed trace.Document, member config.ProjectID) trace.Document {
	if i.NewProject != nil && member == i.Creation {
		handed.Content = NewProjectHandedLine + "\n\n" + handed.Content
	}
	return handed
}

// StartKind is the workstream kind the start records on every member: the
// kind the intent pinned, Feature for an intent that pinned none.
func (i DesignStartIntent) StartKind() string {
	if i.Kind == "" {
		return kinds.Feature
	}
	return i.Kind
}

func DesignStartIntentOf(r *trace.Repository, stream config.WorkstreamID) (DesignStartIntent, bool, error) {
	docs, err := trace.DocumentsByID(r, stream, DesignStartIntentDocument)
	if err != nil {
		return DesignStartIntent{}, false, err
	}
	for _, d := range docs {
		if d.ID == DesignStartIntentDocument {
			var intent DesignStartIntent
			err := json.Unmarshal([]byte(d.Content), &intent)
			return intent, true, err
		}
	}
	return DesignStartIntent{}, false, nil
}

func (s *Controller) PreparePinnedDesignStart(ctx context.Context, r *trace.Repository, stream config.WorkstreamID, intent DesignStartIntent) error {
	if intent.Comparison != "" {
		if err := RecordComparisonHold(ctx, r, stream, intent.Comparison, intent.Handed.At); err != nil {
			return err
		}
	}
	docs, err := trace.DocumentsByID(r, stream, HandedDocument)
	if err != nil {
		return err
	}
	found := false
	for _, d := range docs {
		if d.ID != HandedDocument {
			continue
		}
		if d.Content != intent.Handed.Content || d.Source != intent.Handed.Source || d.Path != intent.Handed.Path {
			return trace.ErrConflict
		}
		found = true
	}
	kind := intent.StartKind()
	if !found {
		if err := r.AppendWithKind(ctx, intent.Handed, kind); err != nil {
			return err
		}
		if err := s.Step("design-brief-handed"); err != nil {
			return err
		}
	}
	if intent.NewProject != nil {
		return nil
	}
	if refusal := s.RecordOwnerProjects(ctx, r, stream, intent.Projects, ""); refusal != nil {
		return fmt.Errorf("%s", refusal.Message)
	}
	return nil
}

type DesignMember struct {
	Repo       config.ProjectID    `json:"repo"`
	Workstream config.WorkstreamID `json:"workstream"`
}

type DesignSelection struct {
	Group       config.WorkgroupID  `json:"group"`
	Members     []DesignMember      `json:"members"`
	Base        config.WorkstreamID `json:"base,omitempty"`
	BaseProject config.ProjectID    `json:"base_project,omitempty"`
}

func DesignSelectionOf(r *trace.Repository, stream config.WorkstreamID) (DesignSelection, bool, error) {
	docs, err := trace.DocumentsByID(r, stream, DesignSelectionDocument)
	if err != nil {
		return DesignSelection{}, false, err
	}
	for _, d := range docs {
		if d.ID == DesignSelectionDocument {
			var selected DesignSelection
			err := json.Unmarshal([]byte(d.Content), &selected)
			return selected, true, err
		}
	}
	return DesignSelection{}, false, nil
}

// DesignStartPending holds an allocation until its durable join is complete.
// A pinned design start without a selection is still allocating it.
func (s *Controller) DesignStartPending(r *trace.Repository, stream config.WorkstreamID) (bool, error) {
	selected, found, err := DesignSelectionOf(r, stream)
	if err != nil {
		return false, err
	}
	if found {
		state, err := r.Workflow(stream, DesignStartSubject)
		if err != nil {
			return false, err
		}
		if len(selected.Members) == 1 && selected.Members[0].Workstream == stream {
			return state.Value != "single", nil
		}
		return true, nil
	}
	docs, err := trace.DocumentsByID(r, stream, DesignStartIntentDocument)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(docs, func(d trace.Document) bool { return d.ID == DesignStartIntentDocument }), nil
}

// DesignStartPass reconciles the owner's handed design before any member can
// draft or ask. All identities are recorded before allocating the first member.
func (s *Controller) DesignStartPass(ctx context.Context, r *trace.Repository) error {
	streams, err := s.designStartWorkstreams(r)
	if err != nil {
		return err
	}
	for _, stream := range streams {
		if err := ctx.Err(); err != nil {
			return err
		}
		feature, err := r.Workflow(stream, trace.FeatureSubject)
		if err != nil {
			return err
		}
		if feature.Value != HandedState && feature.Value != "" {
			continue
		}
		blocked, err := s.DesignStartPending(r, stream)
		if err != nil {
			return err
		}
		if !blocked {
			continue
		}
		if feature.Value == "" {
			docs, err := trace.DocumentsByID(r, stream, DesignStartIntentDocument)
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(docs, func(d trace.Document) bool { return d.ID == DesignStartIntentDocument }) {
				continue
			}
		}
		state, err := r.Workflow(stream, DesignStartSubject)
		if err != nil {
			return err
		}
		if state.Value == "complete" || state.Value == "invalid" {
			continue
		}
		mu := DesignLock(r, stream)
		if !mu.TryLock() {
			continue
		}
		err = s.ReconcileDesignStart(ctx, r, stream)
		mu.Unlock()
		if err != nil {
			return fmt.Errorf("design start %s: %w", stream, err)
		}
	}
	return nil
}

func (s *Controller) DesignStartState(ctx context.Context, r *trace.Repository, stream config.WorkstreamID, to string) error {
	state, err := r.Workflow(stream, DesignStartSubject)
	if err != nil || state.Value == to {
		return err
	}
	h := OwnerHeader("design-production-"+to, r.Project(), stream, DesignStartTransition, s.Now())
	_, err = r.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{
		Header: h, Subject: DesignStartSubject, From: state.Value, To: to, Reason: "reconcile the owner-started design: " + to}})
	return err
}

// ReconcileDesignStart continues an owner-started design. It begins the manager's
// own conversation unless a refused project creation has already been reported
// on it, so a later pass retires no report of its own.
func (s *Controller) ReconcileDesignStart(ctx context.Context, r *trace.Repository, stream config.WorkstreamID) error {
	intent, hasIntent, err := DesignStartIntentOf(r, stream)
	if err != nil {
		return err
	}
	_, refused, err := DesignCreationRefusal(r, stream)
	if err != nil {
		return err
	}
	if !refused {
		if err := r.BeginFreshManager(ctx, stream); err != nil {
			return err
		}
	}
	if hasIntent {
		if err := s.PreparePinnedDesignStart(ctx, r, stream, intent); err != nil {
			return err
		}
		if intent.NewProject != nil {
			ready, err := s.EnsureDesignProject(ctx, r, stream, intent)
			if err != nil || !ready {
				return err
			}
			if refusal := s.RecordOwnerProjects(ctx, r, stream, intent.Selected(), ""); refusal != nil {
				return fmt.Errorf("%s", refusal.Message)
			}
		}
	}
	selected, found, err := DesignSelectionOf(r, stream)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	kind := intent.StartKind()
	if !hasIntent {
		if kind, err = r.Kind(stream); err != nil {
			return err
		}
	}
	registered, ok := kinds.Lookup(kind)
	if !ok {
		return fmt.Errorf("design start %s: kind %q is not registered by this build", stream, kind)
	}
	if err := registered.CheckBrief(len(selected.Members), hasIntent && intent.NewProject != nil); err != nil {
		return fmt.Errorf("design start %s: %w", stream, err)
	}

	d := &Drafter{S: s.DrafterDependencies(), Repository: r}
	handed, err := d.Handed(stream)
	if err != nil {
		return err
	}
	if strings.HasPrefix(handed.Source, "design:") {
		if err := s.ResumeHandedDesign(ctx, r, stream, handed); err != nil {
			return err
		}
	}
	fromDesign := strings.HasPrefix(handed.Source, "design:")
	if len(selected.Members) == 1 && selected.Members[0].Workstream == stream {
		if _, err := trace.EnsureWorkgroups(ctx, r, []config.WorkstreamID{stream}, handed.At, OwnerActor, DesignStartTransition); err != nil {
			return err
		}
		if _, err := r.EnsureManager(ctx, stream, handed.At, OwnerActor); err != nil {
			return err
		}
		if fromDesign {
			if err := s.RequestHandoffTitle(ctx, r, stream, handed, false); err != nil {
				return err
			}
			if err := s.Step("design-handoff-title-requested"); err != nil {
				return err
			}
		}
		if err := s.DesignStartState(ctx, r, stream, "single"); err != nil {
			return err
		}
		return s.RefreshRuntime()
	}
	skipped, err := SkippedDebate(r, stream)
	if err != nil {
		return err
	}
	base, err := r.WorkstreamBase(stream)
	if err != nil {
		return err
	}
	members := make([]trace.CrossRepoMember, 0, len(selected.Members))
	for _, member := range selected.Members {
		repo, err := s.Repository(member.Repo)
		if err != nil {
			return err
		}
		streams, err := repo.Workstreams()
		if err != nil {
			return err
		}
		if !slices.Contains(streams, member.Workstream) {
			backend, err := s.NewWorkspaces(ctx, s.About(repo))
			if err != nil {
				return err
			}
			if err := repo.CreateWorkstreamOn(ctx, member.Workstream, backend.Backend, handed.At, OwnerActor); err != nil {
				return err
			}
		}
		if err := s.Step("design-member-allocated"); err != nil {
			return err
		}
		docs, err := trace.DocumentsByID(repo, member.Workstream, HandedDocument)
		if err != nil {
			return err
		}
		memberHanded := intent.MemberHanded(handed, member.Repo)
		copied := false
		for _, doc := range docs {
			if doc.ID == HandedDocument {
				if doc.Content != memberHanded.Content || doc.Source != memberHanded.Source || doc.Path != memberHanded.Path {
					return trace.ErrConflict
				}
				copied = true
			}
		}
		if !copied {
			if intent.Comparison != "" {
				if err := RecordComparisonHold(ctx, repo, member.Workstream, intent.Comparison, handed.At); err != nil {
					return err
				}
			}
			doc := memberHanded
			doc.Project, doc.Workstream = member.Repo, member.Workstream
			if err := repo.AppendWithKind(ctx, doc, kind); err != nil {
				return err
			}
		}
		if err := s.Step("design-member-brief-recorded"); err != nil {
			return err
		}
		if skipped {
			tx := trace.Transaction{Transition: trace.Transition{Header: OwnerHeader(SkipTransition, member.Repo, member.Workstream, HandInTransition, handed.At), Subject: OwnerSubject, To: SkippedValue, Reason: HandInSkipReason}}
			if _, err := repo.Transact(ctx, tx); err != nil {
				return err
			}
		}
		memberBase := selected.Base
		baseProject := selected.BaseProject
		if memberBase == "" {
			memberBase, baseProject = base.Base, r.Project()
		}
		if memberBase != "" && member.Repo == baseProject {
			recorded, err := repo.WorkstreamBase(member.Workstream)
			if err != nil {
				return err
			}
			if _, err := repo.SetWorkstreamBase(ctx, member.Workstream, memberBase, recorded.Revision, handed.At); err != nil {
				return err
			}
		}
		members = append(members, trace.CrossRepoMember{Workstream: member.Workstream, Project: repo})
	}
	if err := s.RefreshRuntime(); err != nil {
		return err
	}
	wt, g, err := trace.PrepareDesignWorkgroup(ctx, s.Current().Root, selected.Group, trace.ConversationOrigin{Project: r.Project(), Workstream: stream}, members, handed.At, OwnerActor)
	if wt != nil {
		defer wt.Close()
	}
	if err != nil {
		return err
	}
	if err := s.Step("design-workgroup-prepared"); err != nil {
		return err
	}
	for _, m := range members {
		if err := m.Project.RecordCrossRepoWorkgroup(ctx, m.Workstream, g.ID, handed.At, OwnerActor, DesignStartTransition); err != nil {
			return err
		}
		if err := m.Project.RetractManager(ctx, m.Workstream); err != nil {
			return err
		}
		if err := m.Project.RetractWorkgroup(ctx, m.Workstream, handed.At, OwnerActor, DesignStartTransition); err != nil {
			return err
		}
		if err := s.Step("design-member-joined"); err != nil {
			return err
		}
	}
	if _, err := wt.EnsureManager(ctx, stream, handed.At, OwnerActor); err != nil {
		return err
	}
	if err := wt.BeginFreshManager(ctx, stream); err != nil {
		return err
	}
	if err := s.Step("design-conversation-imported"); err != nil {
		return err
	}
	if err := r.RecordCrossRepoWorkgroup(ctx, stream, g.ID, handed.At, OwnerActor, DesignStartTransition); err != nil {
		return err
	}
	if err := r.RetireDesignConversation(ctx, stream); err != nil {
		return err
	}
	if err := r.RetractWorkgroup(ctx, stream, handed.At, OwnerActor, DesignStartTransition); err != nil {
		return err
	}
	if err := s.Step("design-conversation-adopted"); err != nil {
		return err
	}
	if err := s.DesignStartState(ctx, r, stream, "active"); err != nil {
		return err
	}
	if err := s.Step("design-start-active"); err != nil {
		return err
	}
	for _, m := range members {
		feature, err := m.Project.Workflow(m.Workstream, trace.FeatureSubject)
		if err != nil {
			return err
		}
		if feature.Value != "" {
			continue
		}
		if err := RecordFactoryPolicy(ctx, m.Project, m.Workstream, handed.At, false); err != nil {
			return err
		}
		h := OwnerHeader(DesignStartTransition, m.Project.Project(), m.Workstream, DesignStartTransition, handed.At)
		if _, err := m.Project.SetFeatureState(ctx, h, HandedState, "the owner started work from the immutable design brief"); err != nil {
			return err
		}
		if err := s.Step("design-member-handed"); err != nil {
			return err
		}
	}
	if fromDesign && len(members) > 0 {
		if err := s.RequestHandoffTitle(ctx, members[0].Project, members[0].Workstream, handed, len(members) > 1); err != nil {
			return err
		}
		if err := s.Step("design-handoff-title-requested"); err != nil {
			return err
		}
	}
	if err := s.DesignStartState(ctx, r, stream, "complete"); err != nil {
		return err
	}
	if err := s.Step("design-start-complete"); err != nil {
		return err
	}
	return s.RefreshRuntime()
}

// DesignMemberTrace resolves the continued design address to a real member
// for member-owned drafting and approval documents. Conversation routing keeps
// the original address and authoritative manager thread.
func (s *Controller) DesignMemberTrace(raw string) (config.ProjectID, config.WorkstreamID, *trace.Repository, *APIError) {
	project, stream, repo, api := s.ConversationTrace(raw)
	if api != nil {
		return project, stream, repo, api
	}
	id, err := repo.CrossRepoWorkgroupOf(stream)
	if err != nil {
		return "", "", nil, &APIError{Code: Internal, Message: err.Error()}
	}
	if id == "" {
		return project, stream, repo, nil
	}
	g, _, err := repo.CrossRepoWorkgroup(id)
	if err != nil {
		return "", "", nil, &APIError{Code: Internal, Message: err.Error()}
	}
	if g.Conversation != nil && g.Conversation.Workstream == stream && len(g.Members) > 1 {
		if _, err := s.CrossRepoMemberRepos(context.Background(), g); err != nil {
			return "", "", nil, &APIError{Code: Conflict, Message: "the workgroup is still joining its members"}
		}
		leader, err := s.FirstLiveWorkgroupMember(g)
		if err != nil {
			return "", "", nil, &APIError{Code: Conflict, Message: err.Error()}
		}
		if leader == "" {
			return "", "", nil, &APIError{Code: Conflict, Message: "the workgroup has no live member"}
		}
		return s.ConversationTrace(string(leader))
	}
	return project, stream, repo, nil
}

// ResumeHandedDesign finishes an interrupted handoff using its immutable input.
func (s *Controller) ResumeHandedDesign(ctx context.Context, r *trace.Repository, stream config.WorkstreamID, handed trace.Document) error {
	feature, err := r.Workflow(stream, trace.FeatureSubject)
	if err != nil || feature.Value != "" {
		return err
	}
	if err := RecordFactoryPolicy(ctx, r, stream, handed.At, false); err != nil {
		return err
	}
	if err := s.Step("design-factory-policy-recorded"); err != nil {
		return err
	}
	design, err := r.Workflow(stream, DesignSessionSubject)
	if err != nil {
		return err
	}
	header := OwnerHeader(DesignStartTransition, r.Project(), stream, DesignStartTransition, handed.At)
	if design.Value == "" {
		if _, err := r.SetFeatureState(ctx, header, HandedState, "the owner started a workgroup from the design session's brief"); err != nil {
			return err
		}
		return s.Step("design-session-handed")
	}
	closeHeader := OwnerHeader(DesignStartTransition+"-design-session", r.Project(), stream, DesignStartTransition, handed.At)
	closeTx := trace.Transaction{ExpectedVersion: design.Version, Transition: trace.Transition{Header: closeHeader, Subject: DesignSessionSubject, From: DesignOpenValue, To: DesignClosedValue, Reason: "the owner started a workgroup from the design session's brief"}}
	_, err = r.MoveFeatureStateWith(ctx, header, "", HandedState, "the owner started a workgroup from the design session's brief", closeTx)
	if err != nil {
		return err
	}
	return s.Step("design-session-handed")
}

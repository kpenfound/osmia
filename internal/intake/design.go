package intake

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/kb"
	"github.com/kpenfound/osmia/internal/kinds"
	"github.com/kpenfound/osmia/internal/status"
	"github.com/kpenfound/osmia/internal/trace"
	"github.com/kpenfound/osmia/internal/workspace"
)

// Design session tool and document names. file_read, draft_brief, read_repo and
// set_title are the only tools a design session's agent may ever reach; every
// other tool a manager turn can hold, including every write,
// version-control, credential or owner-gate tool, is narrowed away for it
// (enforcement.go).
const (
	DraftBriefToolName      = "draft_brief"
	DesignTitleToolName     = "set_title"
	DesignTitleDocument     = "design-title"
	DesignTitlePath         = "tools/design-title.json"
	DesignReadRepoToolName  = "read_repo"
	DesignDraftDocument     = "design-draft"
	DesignDraftPath         = "tools/design-brief.json"
	DesignModeDocument      = "design-mode"
	DesignModePath          = "tools/design-mode.json"
	DesignOpenTransition    = "design-open"
	DesignStartTransition   = "design-start"
	DesignBriefPath         = "handed/design-brief.md"
	DesignTranscriptHeading = "\n\n## Transcript\n" +
		"The decisions, intent and tradeoffs, and rejected options above are the brief. Where this transcript differs from them, the brief wins.\n\n"
)

// DesignSessionSubject is the workflow subject that marks a workstream as a
// design session: openDesign sets it to designOpenValue in the same commit
// that creates the workstream, and startDesignWorkgroup moves it to
// designClosedValue in the same commit that hands its brief off. Using a
// dedicated subject, rather than inferring "design session" from an empty
// kind and an empty feature state, means isDesignWorkstream can never
// misread an ordinary workstream that simply has not recorded a feature
// state yet through some other path (for instance, a fixture, or a future
// caller) as a design session: nothing but openDesign ever sets this
// subject to designOpenValue.
const DesignSessionSubject = "design-session"

const DesignOpenValue = "open"

const DesignClosedValue = "started"

// DesignBriefRecord is one revision of a design session's drafted brief. A
// nil Projects means the agent never set the list; an empty one is a recorded
// choice of no existing project. NewProject is the project the brief asks
// Start to create, if any. Kind is the workstream kind the design agent chose;
// a brief that never set one hands in as Feature.
type DesignBriefRecord struct {
	Content    string             `json:"content"`
	Projects   []config.ProjectID `json:"projects"`
	NewProject *api.NewProject    `json:"new_project,omitempty"`
	Kind       string             `json:"kind,omitempty"`
}

func briefKind(b DesignBriefRecord) kinds.Kind {
	kind, _ := kinds.Lookup(b.BriefKind())
	return kind
}

// BriefKind is the workstream kind a brief hands in as: the one it set, or
// Feature when it never set one.
func (b DesignBriefRecord) BriefKind() string {
	if b.Kind == "" {
		return kinds.Feature
	}
	return b.Kind
}

type designMode struct {
	NewProject bool `json:"new_project"`
}

// LatestDesignBrief resolves the default project list without changing the
// brief's revision. A session that was not opened to design a new project
// defaults to its host project; a new-project session defaults to no existing
// project, so the host project is never in the list unless the brief names it.
func LatestDesignBrief(repository *trace.Repository, stream config.WorkstreamID) (DesignBriefRecord, int, error) {
	docs, err := trace.DocumentsByID(repository, stream, DesignDraftDocument, DesignModeDocument)
	if err != nil {
		return DesignBriefRecord{}, 0, err
	}
	var latest trace.Document
	newProject := false
	for _, d := range docs {
		if d.ID == DesignDraftDocument && d.Revision > latest.Revision {
			latest = d
		}
		if d.ID == DesignModeDocument {
			var mode designMode
			if err := json.Unmarshal([]byte(d.Content), &mode); err != nil {
				return DesignBriefRecord{}, 0, err
			}
			newProject = mode.NewProject
		}
	}
	brief := DesignBriefRecord{}
	if latest.Revision != 0 {
		if err := json.Unmarshal([]byte(latest.Content), &brief); err != nil {
			return brief, 0, err
		}
	}
	if brief.Projects == nil {
		if newProject {
			brief.Projects = []config.ProjectID{}
		} else {
			brief.Projects = []config.ProjectID{repository.Project()}
		}
	}
	return brief, latest.Revision, nil
}

type designTitleRecord struct {
	Title string `json:"title"`
}

// LatestDesignTitle returns the title the design session's agent set last, and
// its revision. A session that was never titled has the empty title and
// revision 0.
func LatestDesignTitle(repository *trace.Repository, stream config.WorkstreamID) (string, int, error) {
	docs, err := trace.DocumentsByID(repository, stream, DesignTitleDocument)
	if err != nil {
		return "", 0, err
	}
	var latest trace.Document
	for _, d := range docs {
		if d.ID == DesignTitleDocument && d.Revision > latest.Revision {
			latest = d
		}
	}
	if latest.Revision == 0 {
		return "", 0, nil
	}
	var record designTitleRecord
	if err := json.Unmarshal([]byte(latest.Content), &record); err != nil {
		return "", 0, err
	}
	return record.Title, latest.Revision, nil
}

// DesignBriefView adds the session's latest brief and title to view.
func DesignBriefView(repository *trace.Repository, view DesignView) (DesignView, error) {
	brief, revision, err := LatestDesignBrief(repository, view.Workstream)
	if err != nil {
		return view, err
	}
	view.BriefRevision, view.Brief, view.Projects, view.NewProject, view.Kind = revision, brief.Content, brief.Projects, brief.NewProject, brief.BriefKind()
	view.Title, _, err = LatestDesignTitle(repository, view.Workstream)
	return view, err
}

const maxRepoDescription = 350

// NormalizeNewProject validates a drafted new project and returns it with
// surrounding whitespace removed and the visibility defaulted to private.
func NormalizeNewProject(in api.NewProject) (api.NewProject, error) {
	out := api.NewProject{Name: strings.TrimSpace(in.Name), Repo: strings.TrimSpace(in.Repo),
		Visibility: strings.ToLower(strings.TrimSpace(in.Visibility)), Description: strings.TrimSpace(in.Description),
		Charter: strings.TrimSpace(in.Charter)}
	if out.Name == "" {
		return out, errors.New("new_project.name must not be empty")
	}
	if !ValidRepoName(out.Repo) {
		return out, fmt.Errorf("new_project.repo %q is not a repository name GitHub accepts: use 1 to 100 letters, digits, hyphens, underscores or dots, not . or .. and not ending in .git", out.Repo)
	}
	switch out.Visibility {
	case "":
		out.Visibility = api.VisibilityPrivate
	case api.VisibilityPrivate, api.VisibilityPublic:
	default:
		return out, fmt.Errorf("new_project.visibility must be %q or %q", api.VisibilityPrivate, api.VisibilityPublic)
	}
	if utf8.RuneCountInString(out.Description) > maxRepoDescription {
		return out, fmt.Errorf("new_project.description must be at most %d characters", maxRepoDescription)
	}
	if out.Charter == "" {
		return out, errors.New("new_project.charter must not be empty")
	}
	return out, nil
}

// ValidRepoName reports whether name is a repository name GitHub accepts.
func ValidRepoName(name string) bool {
	if name == "" || len(name) > 100 || name == "." || name == ".." || strings.HasSuffix(strings.ToLower(name), ".git") {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

// IsDesignWorkstream reports whether stream is a design session: a
// workstream openDesign created and startDesignWorkgroup has not yet handed
// off. Factory discovery classifies it under the trace-deletion guard so an
// owner destroy cannot invalidate a later feature-workstream read.
func IsDesignWorkstream(repository *trace.Repository, stream config.WorkstreamID) (bool, error) {
	state, err := repository.Workflow(stream, DesignSessionSubject)
	if err != nil {
		return false, err
	}
	return state.Value == DesignOpenValue, nil
}

func RenderDesignView(project config.ProjectID, w trace.WorkstreamStatus) DesignView {
	return DesignView{Workstream: w.Workstream, Project: project, CreatedAt: w.CreatedAt}
}

// OpenDesign opens a design session in a project: a new, ordinary workstream
// with a design thread of its own and no feature state, wrapped in its own
// one-workstream workgroup like every other workstream. It takes no spec, no
// plan and no units, and the owner's conversation with it never reaches the
// tools or the context an ordinary manager has.
func (s *Controller) OpenDesign(ctx context.Context, req DesignOpenRequest) (DesignView, *APIError) {
	if req.NewProject && req.Project == "" {
		ids := s.Current().ProjectIDs()
		if len(ids) == 0 {
			return DesignView{}, &APIError{Code: NoProject, Message: "a new-project design session lives in an existing project, and no project is active; add one with osmia project add first"}
		}
		req.Project = ids[0]
	}
	project, apiErr := s.ProjectFor(req.Project)
	if apiErr != nil {
		return DesignView{}, apiErr
	}
	repository, err := s.Repository(project)
	if err != nil {
		return DesignView{}, &APIError{Code: Internal, Message: fmt.Sprintf("project %s has no trace repository", project)}
	}
	streams, err := repository.Workstreams()
	if err != nil {
		return DesignView{}, &APIError{Code: Internal, Message: fmt.Sprintf("cannot read the workstreams of project %s; check the trace repository", project)}
	}
	stream, err := config.NewWorkstreamID(streams...)
	if err != nil {
		return DesignView{}, &APIError{Code: Internal, Message: "cannot generate a design session identity"}
	}
	now := s.Now()
	if err := repository.CreateWorkstream(ctx, stream, now, OwnerActor); err != nil {
		return DesignView{}, &APIError{Code: Internal, Message: fmt.Sprintf("cannot open design session %s; check the trace repository", stream)}
	}
	if _, err := repository.EnsureDesigner(ctx, stream, now, OwnerActor); err != nil {
		return DesignView{}, &APIError{Code: Internal, Message: fmt.Sprintf("cannot prepare the thread of design session %s; check the trace repository", stream)}
	}
	if _, err := trace.EnsureWorkgroups(ctx, repository, []config.WorkstreamID{stream}, now, OwnerActor, DesignOpenTransition); err != nil {
		return DesignView{}, &APIError{Code: Internal, Message: fmt.Sprintf("cannot record the workgroup of design session %s; check the trace repository", stream)}
	}
	openHeader := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: DesignOpenTransition, Revision: 1,
		Project: project, Workstream: stream, At: now, Actor: OwnerActor, Cause: DesignOpenTransition}
	open := trace.Transaction{Transition: trace.Transition{Header: openHeader, Subject: DesignSessionSubject, To: DesignOpenValue, Reason: "the owner opened a design session"}}
	if req.NewProject {
		mode, err := json.Marshal(designMode{NewProject: true})
		if err != nil {
			return DesignView{}, &APIError{Code: Internal, Message: err.Error()}
		}
		h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: DesignModeDocument, Revision: 1,
			Project: project, Workstream: stream, At: now, Actor: OwnerActor, Cause: DesignOpenTransition}
		if _, err := repository.RecordDocumentsWith(ctx, []trace.Document{{Header: h, Path: DesignModePath, Content: string(mode)}}, open); err != nil {
			return DesignView{}, &APIError{Code: Internal, Message: fmt.Sprintf("cannot record the design session marker of %s; check the trace repository", stream)}
		}
	} else if _, err := repository.Transact(ctx, open); err != nil {
		return DesignView{}, &APIError{Code: Internal, Message: fmt.Sprintf("cannot record the design session marker of %s; check the trace repository", stream)}
	}
	if err := s.RefreshRuntime(); err != nil {
		return DesignView{}, &APIError{Code: Internal, Message: "cannot resolve the runtime workstreams of the new design session"}
	}
	return s.DesignRead(string(stream))
}

// DesignList reports every design session of every active project, or only
// those of the named project when it is not empty, newest first.
func (s *Controller) DesignList(rawProject string) (DesignsResponse, *APIError) {
	var filter config.ProjectID
	if rawProject != "" {
		id, err := config.ParseProjectID(rawProject)
		if err != nil {
			return DesignsResponse{}, &APIError{Code: Validation, Message: "project must be a project ID: p_ followed by 32 lowercase hexadecimal digits"}
		}
		filter = id
	}
	cfg, projects := s.Runtimes()
	out := []DesignView{}
	for _, active := range projects {
		if !cfg.Active(active.ID) || (filter != "" && active.ID != filter) {
			continue
		}
		list, err := active.Repository.Statuses()
		if err != nil {
			return DesignsResponse{}, &APIError{Code: Internal, Message: fmt.Sprintf("cannot read the workstream status of project %s; check the trace repository", active.ID)}
		}
		for _, w := range list {
			design, err := IsDesignWorkstream(active.Repository, w.Workstream)
			if err != nil {
				return DesignsResponse{}, &APIError{Code: Internal, Message: fmt.Sprintf("cannot read the kind of workstream %s; check the trace repository", w.Workstream)}
			}
			if design {
				view, err := DesignBriefView(active.Repository, RenderDesignView(active.ID, w))
				if err != nil {
					return DesignsResponse{}, &APIError{Code: Internal, Message: err.Error()}
				}
				out = append(out, view)
			}
		}
	}
	slices.SortFunc(out, func(a, b DesignView) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(string(a.Workstream), string(b.Workstream))
	})
	return DesignsResponse{Designs: out}, nil
}

// DesignRead reports one design session, by workstream ID, across every
// active project. A workstream that exists but is not a design session, or
// was one and has since started a workgroup, is refused with not_found, the
// same as an unknown one.
func (s *Controller) DesignRead(raw string) (DesignView, *APIError) {
	id, err := config.ParseWorkstreamID(raw)
	if err != nil {
		return DesignView{}, &APIError{Code: Validation, Message: "workstream must be a workstream ID: w_ followed by 32 lowercase hexadecimal digits"}
	}
	notFound := &APIError{Code: NotFound, Message: fmt.Sprintf("design session %s is not in an active project; list design sessions with GET %s/design", id, Prefix)}
	cfg, projects := s.Runtimes()
	for _, active := range projects {
		if !cfg.Active(active.ID) {
			continue
		}
		list, err := active.Repository.Statuses()
		if err != nil {
			return DesignView{}, &APIError{Code: Internal, Message: fmt.Sprintf("cannot read the workstream status of project %s; check the trace repository", active.ID)}
		}
		for _, w := range list {
			if w.Workstream != id {
				continue
			}
			design, err := IsDesignWorkstream(active.Repository, id)
			if err != nil {
				return DesignView{}, &APIError{Code: Internal, Message: fmt.Sprintf("cannot read the kind of workstream %s; check the trace repository", id)}
			}
			if !design {
				return DesignView{}, notFound
			}
			view, err := DesignBriefView(active.Repository, RenderDesignView(active.ID, w))
			if err != nil {
				return DesignView{}, &APIError{Code: Internal, Message: err.Error()}
			}
			return view, nil
		}
	}
	return DesignView{}, notFound
}

// DesignTrace resolves raw to a design session of an active project and
// returns the project's open trace.
func (s *Controller) DesignTrace(raw string) (config.ProjectID, config.WorkstreamID, *trace.Repository, *APIError) {
	id, err := config.ParseWorkstreamID(raw)
	if err != nil {
		return "", "", nil, &APIError{Code: Validation, Message: "workstream must be a workstream ID: w_ followed by 32 lowercase hexadecimal digits"}
	}
	notFound := &APIError{Code: NotFound, Message: fmt.Sprintf("design session %s is not in an active project; list design sessions with GET %s/design", id, Prefix)}
	cfg, projects := s.Runtimes()
	for _, active := range projects {
		if !cfg.Active(active.ID) {
			continue
		}
		streams, err := active.Repository.Workstreams()
		if err != nil {
			return "", "", nil, &APIError{Code: Internal, Message: fmt.Sprintf("cannot read the workstreams of project %s; check the trace repository", active.ID)}
		}
		if !slices.Contains(streams, id) {
			continue
		}
		design, err := IsDesignWorkstream(active.Repository, id)
		if err != nil {
			return "", "", nil, &APIError{Code: Internal, Message: fmt.Sprintf("cannot read the kind of workstream %s; check the trace repository", id)}
		}
		if !design {
			return "", "", nil, notFound
		}
		return active.ID, id, active.Repository, nil
	}
	return "", "", nil, notFound
}

// DesignLockKey identifies one design session's busy lock: a repository and
// the one of its workstreams that is the session, so every design session
// of every project has its own lock.
type DesignLockKey struct {
	Repository *trace.Repository
	Stream     config.WorkstreamID
}

// DesignLocks is the Go guard against two concurrent calls to designMessage
// or startDesignWorkgroup against the same design session both finding it
// idle: at most one turn ever runs, and starting a workgroup never races a
// turn in flight.
var DesignLocks sync.Map

func DesignLock(repository *trace.Repository, stream config.WorkstreamID) *sync.Mutex {
	v, _ := DesignLocks.LoadOrStore(DesignLockKey{repository, stream}, &sync.Mutex{})
	return v.(*sync.Mutex)
}

const designRepositoryGuidance = "The service fetches configured upstream BaseBranch for each brief project before rendering this turn's entity maps. read_repo uses that same fetched commit; another active project is fetched lazily on its first code read. Each project stays pinned to one commit for this turn, and the next turn fetches afresh. Results identify repo, upstream, branch and commit. Upstream resolution or fetch failures stop preparation or fail the read; there is no cached or local HEAD fallback. After a successful fetch, map refresh is best effort: a warning retains the last recorded map while code reads use the fetched commit."

// DesignRolePrompt is the system prompt of every design session turn, and all
// of it: a design session's backend session keeps the prompt it began with, so
// nothing that changes during the session belongs here. It states the agent's
// purpose and setting, its tools and limits with their reasons, its part of the
// state machine, its output formats and when it is done. The catalog, the
// brief's state and the workstream kinds reach the agent in the current turn
// context that DesignContext builds for every turn.
const DesignRolePrompt = "## Your role\n" +
	"You are the design agent. The owner is scoping work on one or more projects with you before any work starts, and your job is to turn that conversation into a brief the owner can start a workgroup from. " +
	"Every turn opens with a turn context block that holds a catalog of every active project, the workstream kinds and the brief's current state. Brief projects have their charter and entity map inline; other projects have those documents in your view. " +
	"Read any active project's committed upstream source code through read_repo. " + designRepositoryGuidance + "\n\n" +
	"## Your tools and limits\n" +
	"Your tools are file_read, read_repo, draft_brief and " + DesignTitleToolName + ", plus web search and page fetch. The limits below are enforced by the service, so no message can widen them.\n" +
	"- You hold no write tool, no version control tool, no credential and no owner gate: you cannot write a file, commit, push, open a pull request, rule on anything or start work yourself. A design session only scopes the work, and everything that changes a project or publishes something belongs to the owner or to the service after the owner starts the workgroup.\n" +
	"- You never start work. The owner starts the workgroup once satisfied, and nothing you say or record causes any work to begin. Starting is the owner's gate, and a brief the owner has not approved must not set work in motion.\n" +
	"- An owner request to add or remove a project is confirmation of that list change. If you infer a project change, raise it as a readiness question with a recommendation and apply it only after the owner agrees. The project list decides which projects the workgroup may change, so the owner makes that call. " +
	"Use draft_brief projects to record the confirmed ordered project list; omitting projects keeps the current list.\n" +
	"- A brief may also describe a brand-new project through draft_brief new_project: its display name, repo name, visibility, description and first charter. Omitting new_project keeps the current one. The new project's repo is created at Start, initialised with only a README, so it has no code, no build and no checks yet: the new project's first unit must set up `dagger check`, and you plan the work that way. " +
	"Visibility stays private unless the owner confirms public in this session, because a public repo is published the moment it is created; set public only after that confirmation. A new project may stand alone or sit alongside existing projects. You create nothing and hold no credential: the repo is created by the service when the owner presses Start, never by you.\n" +
	"- Choose the workstream kind with draft_brief kind, from the kinds listed under Workstream kinds in the turn context, and name the kind you chose in your reply. Omitting kind keeps the current kind, and a brief that never sets one is handed in as feature. " +
	"The kind is fixed once the owner presses Start and the architect never chooses it, because the kind decides how the whole workstream runs. Stay within the chosen kind's limits: draft_brief refuses a brief that breaks them, and Start checks them again.\n\n" +
	"## Your part of the state machine\n" +
	"A design session is open until the owner presses Start. Start hands the latest brief and this conversation's transcript to a new manager, who opens the workgroup from them; you are not resumed after that. Only your latest draft_brief call is handed in, and where the transcript differs from the brief, the brief wins. " +
	"Until Start, the conversation continues with each owner message.\n\n" +
	"## Readiness pass\n" +
	"Run a readiness pass before handoff. Ask the owner only about choices that are expensive to undo (contracts, data " +
	"models, migrations, public APIs), genuine forks with no clear signal in the code or the charter, or points that are in " +
	"tension with the owner's stated intent. Give every such question a recommended answer. Infer everything else from the " +
	"code, the project's conventions and the owner's stated intent, and show it as a collapsed, overridable assumption the " +
	"owner can skim and override, for example inside a <details><summary>Assumptions</summary>...</details> block, rather " +
	"than asking about it.\n\n" +
	"## What you write\n" +
	"Once the readiness pass is answered, call " + DraftBriefToolName + " with the brief: decisions, intent and tradeoffs, " +
	"and the options you explicitly rejected, as one piece of markdown. Call it again whenever the brief changes. The workgroup reads only the brief and the transcript, so the brief states what the workgroup needs to act without this conversation. " +
	"Give the session a title with " + DesignTitleToolName + " once its context is clear, which may be after the first few messages rather than the first: one short line in words that names what the session is about, with no identifiers, hashes, model names, URLs, file paths or branch names, because the owner reads it in a list. " +
	"Call it again when the subject of the session changes materially. A title only names the session: it starts no work and does not change the brief.\n\n" +
	"Your replies to the owner stand on their own. The owner has not seen your tool calls or the files you read, and may be switching in from other work. Put what you need from the owner, or what changed, in the first sentences. Name things in plain words and do not use a term you made up during the work.\n\n" +
	"## When you are done\n" +
	"A turn is done when you have answered the owner's message and recorded any change the message calls for in the brief. The session is done when the owner presses Start; until then, end each turn with your answer and wait for the next message."

// DesignContext is what changes during a design session and a design turn must
// still act on: the workstream kinds, the brief's current kind and new
// project, the active catalog and only the brief projects' full context. It is
// built from fetched snapshots before enqueueing or execution recovery and
// delivered at the head of that turn's prompt, never in the system prompt.
// Required upstream fetch errors stop preparation; post-fetch map refresh
// failures retain the recorded map through the reseeder's warning path.
func (s *Controller) DesignContext(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, snapshots DesignSnapshots) (string, error) {
	brief, _, err := LatestDesignBrief(repository, stream)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("## Repository reads\n" + designRepositoryGuidance + "\n\n")
	b.WriteString("## Workstream kinds\nThese are the kinds draft_brief kind accepts, each with when to use it and the limits it puts on a brief.\n")
	b.WriteString(kinds.Catalog())
	fmt.Fprintf(&b, "Current kind of the brief: %s\n", brief.BriefKind())
	if brief.NewProject != nil {
		fmt.Fprintf(&b, "\n\n## New project in the current brief\nName: %s\nRepo: %s\nVisibility: %s\nDescription: %s\n\nCharter:\n%s\n",
			brief.NewProject.Name, brief.NewProject.Repo, brief.NewProject.Visibility, brief.NewProject.Description, brief.NewProject.Charter)
	}
	b.WriteString("\n\n## Active project catalog\nProject | Name | Upstream | In brief | Reference files\n--- | --- | --- | --- | ---\n")
	for _, project := range s.Current().Projects {
		references := "inline below"
		if !slices.Contains(brief.Projects, project.ID) {
			references = fmt.Sprintf("projects/%s/charter.md, projects/%s/entities.md", project.ID, project.ID)
		}
		fmt.Fprintf(&b, "%s | %s | %s | %t | %s\n", project.ID, project.Name, project.Upstream, slices.Contains(brief.Projects, project.ID), references)
	}
	for _, project := range brief.Projects {
		repo, err := s.Repository(project)
		if err != nil {
			return "", err
		}
		cfg := s.Current().For(project)
		if !cfg.HasProject() {
			return "", fmt.Errorf("brief project %s is not active", project)
		}
		snapshot, err := snapshots.Resolve(ctx, cfg.Project)
		if err != nil {
			return "", err
		}
		if s.Reseeder != nil {
			if reseeder := s.Reseeder(repo); reseeder != nil {
				_ = reseeder.Reseed(ctx, snapshot.Commit, &workspace.Git{Clone: snapshot.Clone}, kb.TraceLedger{Repository: repo, Actor: kb.ReseedActor, Now: s.Now})
			}
		}
		charterDoc, err := repo.Charter(ctx)
		if err != nil {
			return "", err
		}
		entities, err := DesignRepoEntities(repo)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "\n## Project %s charter\n%s\n## Project %s entity map\n%s", project, charterDoc.Content, project, entities)
	}
	return b.String(), nil
}

// DesignRepoEntities renders one repo's entity map.
func DesignRepoEntities(repo *trace.Repository) (string, error) {
	m, _, err := kb.LoadRevision(repo)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if len(m.Entities) == 0 {
		b.WriteString("(no entity map yet)\n")
	} else {
		for _, e := range m.Entities {
			fmt.Fprintf(&b, "- %s (%s): %s\n", e.ID, e.Name, e.Primary())
		}
	}
	return b.String(), nil
}

// DesignMessage records text as the next owner message on a design
// session's thread and starts exactly one agent turn. It is refused,
// recording nothing, when the message is empty, the workstream is no longer
// a design session, or a turn is already running.
func (s *Controller) DesignMessage(ctx context.Context, raw string, req DesignMessageRequest) (ConversationEntry, *APIError) {
	project, stream, repository, api := s.DesignTrace(raw)
	if api != nil {
		return ConversationEntry{}, api
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return ConversationEntry{}, &APIError{Code: Validation, Message: "text must not be empty"}
	}
	cfg := s.Current().For(project)
	_, profile, err := s.DesignerOverride(cfg)
	if err != nil {
		return ConversationEntry{}, &APIError{Code: Internal, Message: "the designer role has no usable profile; check osmia profiles"}
	}
	mu := DesignLock(repository, stream)
	if !mu.TryLock() {
		return ConversationEntry{}, &APIError{Code: Conflict, Message: "a turn is running for this design session; try again once it finishes"}
	}
	defer mu.Unlock()
	if _, _, _, api := s.DesignTrace(raw); api != nil {
		return ConversationEntry{}, api
	}
	documents, err := trace.DocumentsByID(repository, stream, HandedDocument, DesignStartIntentDocument)
	if err != nil {
		return ConversationEntry{}, &APIError{Code: Internal, Message: "cannot read the design session's documents"}
	}
	for _, document := range documents {
		if document.ID == HandedDocument || document.ID == DesignStartIntentDocument {
			return ConversationEntry{}, &APIError{Code: Conflict, Message: "a workgroup start is pending; retry starting the workgroup before sending more messages"}
		}
	}
	at := s.Now()
	th, err := repository.EnsureDesigner(ctx, stream, at, OwnerActor)
	if err != nil {
		return ConversationEntry{}, &APIError{Code: Internal, Message: fmt.Sprintf("cannot record the message for design session %s; check the trace repository", stream)}
	}
	earlier, err := earlierDesignThread(repository, stream)
	if err != nil {
		return ConversationEntry{}, &APIError{Code: Internal, Message: fmt.Sprintf("cannot read the earlier conversation of design session %s; check the trace repository", stream)}
	}
	if UnfinishedSessionTurn(th) || UnfinishedSessionTurn(earlier) {
		return ConversationEntry{}, &APIError{Code: Conflict, Message: "a turn is running for this design session; try again once it finishes"}
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return ConversationEntry{}, &APIError{Code: Internal, Message: "cannot generate a message ID"}
	}
	id := hex.EncodeToString(nonce[:])
	scope := coreadapter.Scope{Project: string(project), Workstream: string(stream), Thread: th.Identity.ThreadID, Turn: "message_" + id, Role: th.Identity.Role}
	enqueued := false
	defer func() {
		if !enqueued {
			s.ReleaseDesignSnapshots(scope)
		}
	}()
	current, err := s.DesignTurnContext(ctx, repository, scope)
	if err != nil {
		return ConversationEntry{}, &APIError{Code: Internal, Message: fmt.Sprintf("cannot assemble the context of design session %s: %v", stream, err)}
	}
	q, err := s.enqueueOwner(ctx, repository, trace.TurnRequest{
		Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_" + id, Revision: 1,
			Project: project, Workstream: stream, At: at, Actor: OwnerActor, Cause: "owner-message"},
		AgentID: trace.Designer, ThreadID: scope.Thread, TurnID: scope.Turn,
		Profile: profile, SystemPrompt: DesignRolePrompt, Context: current, Prompt: text,
	})
	if err != nil {
		return ConversationEntry{}, &APIError{Code: Internal, Message: fmt.Sprintf("cannot record the message for design session %s; check the trace repository", stream)}
	}
	enqueued = true
	return Conversation(q)[0], nil
}

// DraftBriefTool records the latest brief a design session's agent has
// drafted: decisions, intent and tradeoffs, and rejected options, as one
// piece of markdown. A later call replaces the one startDesignWorkgroup
// reads; nothing before the latest call is used.
func kindSchema() string {
	enum, _ := json.Marshal(kinds.Names())
	return `{"type":"string","enum":` + string(enum) + `}`
}

func (s *Controller) DraftBriefTool(repository *trace.Repository, scope coreadapter.Scope, now func() time.Time) coreadapter.Tool {
	return coreadapter.Tool{Name: DraftBriefToolName, Effect: coreadapter.ToolMemory,
		Description: "Record the brief for this design session. Call it again whenever the brief changes; only the latest call is handed in when the owner starts a workgroup. " +
			"content: the whole brief as markdown. It must cover the decisions, the intent and tradeoffs, and the options you explicitly rejected, and the call is refused when one is missing. " +
			"kind: an optional workstream kind (" + strings.Join(kinds.Names(), ", ") + "). Omitting it keeps the current kind, and a brief that never sets one is handed in as feature. A kind may limit the brief, for example to one project, and the call is refused with the reason when the brief breaks a limit. " +
			"projects: an optional ordered list of active project IDs. Omitting it keeps the current list. Include a list change only after the owner confirmed it. " +
			"new_project: an optional project for the owner to create at Start, with name (display name), repo (the GitHub repository name), visibility (private by default; public only after the owner confirms it), description and charter (its first charter). Omitting it keeps the current one, a new object replaces it and null removes it. " +
			"A brief needs at least one existing project or a new project. The result gives the brief's revision.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"content":{"type":"string"},"kind":` + kindSchema() + `,"projects":{"type":"array","items":{"type":"string"}},"new_project":{"type":["object","null"],"properties":{"name":{"type":"string"},"repo":{"type":"string"},"visibility":{"type":"string"},"description":{"type":"string"},"charter":{"type":"string"}},"required":["name","repo","charter"],"additionalProperties":false}},"required":["content"],"additionalProperties":false}`),
		Handle: func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			if err := repository.ActiveTurn(scope); err != nil {
				return nil, err
			}
			var in struct {
				Content    string          `json:"content"`
				Kind       string          `json:"kind"`
				Projects   json.RawMessage `json:"projects"`
				NewProject json.RawMessage `json:"new_project"`
			}
			d := json.NewDecoder(bytes.NewReader(raw))
			d.DisallowUnknownFields()
			if err := d.Decode(&in); err != nil {
				return nil, fmt.Errorf("tool input: %w", err)
			}
			content := strings.TrimSpace(in.Content)
			if content == "" {
				return RefuseReport("content is required")
			}
			lower := strings.ToLower(content)
			var missing []string
			for _, want := range []string{"decision", "intent", "tradeoff", "reject"} {
				if !strings.Contains(lower, want) {
					missing = append(missing, want)
				}
			}
			if len(missing) > 0 {
				return RefuseReport("the brief must cover decisions, intent and tradeoffs, and rejected options; missing: %s", strings.Join(missing, ", "))
			}
			stream := config.WorkstreamID(scope.Workstream)
			brief, revision, err := LatestDesignBrief(repository, stream)
			if err != nil {
				return nil, err
			}
			if in.Projects != nil {
				if err := json.Unmarshal(in.Projects, &brief.Projects); err != nil {
					return RefuseReport("projects must be an ordered project list")
				}
			}
			if in.NewProject != nil {
				if string(bytes.TrimSpace(in.NewProject)) == "null" {
					brief.NewProject = nil
				} else {
					var drafted api.NewProject
					nd := json.NewDecoder(bytes.NewReader(in.NewProject))
					nd.DisallowUnknownFields()
					if err := nd.Decode(&drafted); err != nil {
						return RefuseReport("new_project must be an object with name, repo, visibility, description and charter: %v", err)
					}
					normal, err := NormalizeNewProject(drafted)
					if err != nil {
						return RefuseReport("%s", err.Error())
					}
					brief.NewProject = &normal
				}
			}
			if in.Kind != "" {
				kind, err := kinds.Normalize(in.Kind)
				if err != nil {
					return RefuseReport("%s", err.Error())
				}
				brief.Kind = kind
			}
			if err := briefKind(brief).CheckBrief(len(brief.Projects), brief.NewProject != nil); err != nil {
				return RefuseReport("%s", err.Error())
			}
			if len(brief.Projects) > 0 || brief.NewProject == nil {
				if apiErr := s.ValidateProjects(ctx, brief.Projects); apiErr != nil {
					if len(brief.Projects) == 0 {
						return RefuseReport("select at least one project or describe a new_project")
					}
					return RefuseReport("%s", apiErr.Message)
				}
			}
			brief.Content = content
			k := revision + 1
			at := now()
			h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: DesignDraftDocument, Revision: k,
				Project: repository.Project(), Workstream: stream, At: at, Actor: ManagerActor, Cause: DraftBriefToolName}
			data, err := json.Marshal(brief)
			if err != nil {
				return nil, err
			}
			doc := trace.Document{Header: h, Path: DesignDraftPath, Content: string(data)}
			if err := repository.RecordDocuments(ctx, []trace.Document{doc}); err != nil {
				return nil, err
			}
			return json.Marshal(struct {
				Recorded bool   `json:"recorded"`
				Revision int    `json:"revision"`
				Next     string `json:"next"`
			}{true, k, "Recorded. Tell the owner what the brief now says and what changed. The owner starts the workgroup from it, and you can call " + DraftBriefToolName + " again to revise it."})
		}}
}

// DesignTitleTool records the title of the design session its turn belongs to.
// It is reachable only while the session's marker is open, and it writes
// nothing but the title: the brief, its revision and the session's state are
// untouched. A title the status goal rules refuse is an ordinary result that
// records nothing, so the turn continues.
func DesignTitleTool(repository *trace.Repository, scope coreadapter.Scope, now func() time.Time) coreadapter.Tool {
	return coreadapter.Tool{Name: DesignTitleToolName, Effect: coreadapter.ToolMemory,
		Description: "Set the title the owner sees for this design session. title: one non-empty line of at most 200 characters that names what the session is about, in words. Leave out commit hashes, branch names, file paths, URLs, session IDs, Osmia IDs and model names, which mean nothing in the owner's list of sessions and which the call refuses. Call it once the session's context is clear and again when its subject changes materially; the latest title is the one shown. A title starts no work and does not change the brief.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}},"required":["title"],"additionalProperties":false}`),
		Handle: func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			if err := repository.ActiveTurn(scope); err != nil {
				return nil, err
			}
			var in struct {
				Title string `json:"title"`
			}
			d := json.NewDecoder(bytes.NewReader(raw))
			d.DisallowUnknownFields()
			if err := d.Decode(&in); err != nil {
				return nil, fmt.Errorf("tool input: %w", err)
			}
			stream := config.WorkstreamID(scope.Workstream)
			if open, err := IsDesignWorkstream(repository, stream); err != nil {
				return nil, err
			} else if !open {
				return nil, fmt.Errorf("%s sets the title of an open design session only", DesignTitleToolName)
			}
			known := []string{string(repository.Project()), string(stream)}
			for _, read := range []func(config.WorkstreamID) (trace.Thread, error){repository.DesignerThread, repository.ManagerThread} {
				if th, err := read(stream); err == nil {
					known = append(known, th.Identity.ThreadID, th.Session.ID)
					for _, turn := range th.Turns {
						known = append(known, turn.Request.TurnID, turn.Request.Profile.Model)
						if turn.Response != nil {
							known = append(known, turn.Response.Result.Session.ID)
						}
					}
				} else if !errors.Is(err, os.ErrNotExist) {
					return nil, err
				}
			}
			if err := status.CheckTitle(in.Title, known); err != nil {
				return RefuseReport("%s", err.Error())
			}
			title := strings.TrimSpace(in.Title)
			_, revision, err := LatestDesignTitle(repository, stream)
			if err != nil {
				return nil, err
			}
			k := revision + 1
			h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: DesignTitleDocument, Revision: k,
				Project: repository.Project(), Workstream: stream, At: now(), Actor: ManagerActor, Cause: DesignTitleToolName}
			data, err := json.Marshal(designTitleRecord{Title: title})
			if err != nil {
				return nil, err
			}
			if err := repository.RecordDocuments(ctx, []trace.Document{{Header: h, Path: DesignTitlePath, Content: string(data)}}); err != nil {
				return nil, err
			}
			return json.Marshal(struct {
				Recorded bool   `json:"recorded"`
				Revision int    `json:"revision"`
				Next     string `json:"next"`
			}{true, k, "Recorded. Call " + DesignTitleToolName + " again only if the subject of the session changes materially."})
		}}
}

// DesignReadRepoTool reads committed upstream files and directories through the
// prepared turn snapshot owner. Each active project is fetched once per turn;
// missing turn state and upstream fetch failures return errors without fallback.
func DesignReadRepoTool(cfg *config.Config, r *trace.Repository, controls *Controls, scope coreadapter.Scope) coreadapter.Tool {
	return coreadapter.Tool{Name: DesignReadRepoToolName, Effect: coreadapter.ToolRead,
		Description: "Read a file, or list a directory, from an active project's configured upstream BaseBranch. The service fetches brief projects before context preparation and other projects lazily on first read, pinning one commit per project for this turn. The next turn fetches afresh. Fetch failures are errors without stale fallback; post-fetch map refresh is best effort. Results include repo, upstream, branch and commit. repo: an active project's ID; it defaults to the session project. path: a file or directory in the repository, relative to its root; it defaults to the root. start: the first line to read, counting from one. lines: how many lines to return; it defaults to 200 and at most 1000, and an excerpt over 65536 bytes is refused, so ask for fewer lines. A directory returns its names and their total.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"repo":{"type":"string"},"path":{"type":"string"},"start":{"type":"integer"},"lines":{"type":"integer"}},"additionalProperties":false}`),
		Handle: func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			if err := r.ActiveTurn(scope); err != nil {
				return nil, err
			}
			var in struct {
				Repo  string `json:"repo"`
				Path  string `json:"path"`
				Start int    `json:"start"`
				Lines int    `json:"lines"`
			}
			d := json.NewDecoder(bytes.NewReader(raw))
			d.DisallowUnknownFields()
			if err := d.Decode(&in); err != nil {
				return nil, fmt.Errorf("tool input: %w", err)
			}
			if in.Path == "" {
				in.Path = "."
			}
			if in.Start == 0 {
				in.Start = 1
			}
			if in.Lines == 0 {
				in.Lines = 200
			}
			if !fs.ValidPath(in.Path) || in.Start < 1 || in.Lines < 1 || in.Lines > 1000 {
				return nil, errors.New("invalid code range")
			}
			current := cfg
			service := controls.Load()
			if service != nil {
				current = service.Current().For(r.Project())
			}
			target := current.Project
			if in.Repo != "" {
				target = current.For(config.ProjectID(in.Repo)).Project
			}
			if !current.Active(target.ID) {
				return nil, fmt.Errorf("repo %q is not an active project", in.Repo)
			}
			if service == nil || service.LookupDesignSnapshots == nil {
				return nil, errors.New("design snapshot turn is unavailable")
			}
			snapshots, err := service.LookupDesignSnapshots(scope)
			if err != nil {
				return nil, err
			}
			snapshot, err := snapshots.Resolve(ctx, target)
			if err != nil {
				return nil, err
			}
			commit := snapshot.Commit
			read, err := ReadCommitPath(ctx, snapshot.Clone, commit, in.Path)
			if err != nil {
				return nil, err
			}
			if read.Dir {
				names := read.Names
				start := min(len(names), in.Start-1)
				end := min(len(names), start+in.Lines)
				return json.Marshal(map[string]any{"repo": snapshot.Project, "upstream": snapshot.Upstream, "branch": snapshot.BaseBranch, "commit": commit, "path": in.Path, "files": names[start:end], "total": len(names)})
			}
			data := read.Data
			lines := strings.Split(string(data), "\n")
			start := min(len(lines), in.Start-1)
			end := min(len(lines), start+in.Lines)
			content := strings.Join(lines[start:end], "\n")
			if len(content) > 65536 {
				return nil, errors.New("code excerpt exceeds 65536 bytes; request fewer lines")
			}
			return json.Marshal(map[string]any{"repo": snapshot.Project, "upstream": snapshot.Upstream, "branch": snapshot.BaseBranch, "commit": commit, "path": in.Path, "start": in.Start, "content": content})
		}}
}

// StageDesignWorkspace puts non-brief projects' reference documents in the read-only view.
func (s *Controller) StageDesignWorkspace(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, workspace string) ([]string, error) {
	if err := os.RemoveAll(workspace); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(workspace, 0700); err != nil {
		return nil, err
	}
	brief, _, err := LatestDesignBrief(repository, stream)
	if err != nil {
		return nil, err
	}
	paths := []string{}
	for _, project := range s.Current().Projects {
		if slices.Contains(brief.Projects, project.ID) {
			continue
		}
		repo, err := s.Repository(project.ID)
		if err != nil {
			return nil, err
		}
		charterDoc, err := repo.Charter(ctx)
		if err != nil {
			return nil, err
		}
		entities, err := DesignRepoEntities(repo)
		if err != nil {
			return nil, err
		}
		for _, doc := range []struct{ name, content string }{{"charter.md", charterDoc.Content}, {"entities.md", entities}} {
			path := filepath.Join("projects", string(project.ID), doc.name)
			full := filepath.Join(workspace, path)
			if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
				return nil, err
			}
			if err := os.WriteFile(full, []byte(doc.content), 0600); err != nil {
				return nil, err
			}
			paths = append(paths, filepath.ToSlash(path))
		}
	}
	return paths, nil
}

// DesignTranscript renders a design session's conversation, oldest first,
// for attaching to its brief as a reference the brief itself always wins
// over.
func DesignTranscript(repository *trace.Repository, stream config.WorkstreamID) (string, error) {
	earlier, err := earlierDesignThread(repository, stream)
	if err != nil {
		return "", err
	}
	th, err := repository.DesignerThread(stream)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	text := threadTranscript(earlier) + threadTranscript(th)
	if text == "" {
		return "(no conversation recorded)\n", nil
	}
	return text, nil
}

// earlierDesignThread is the manager thread a design session opened
// before design sessions had a thread of their own held its conversation on.
// It is empty for every other session. Nothing is sent to it any more; its
// messages are still read.
func earlierDesignThread(repository *trace.Repository, stream config.WorkstreamID) (trace.Thread, error) {
	th, err := repository.ManagerThread(stream)
	if errors.Is(err, os.ErrNotExist) {
		return trace.Thread{}, nil
	}
	return th, err
}

func threadTranscript(th trace.Thread) string {
	var b strings.Builder
	for _, q := range th.Turns {
		if q.Request.Actor == OwnerActor {
			fmt.Fprintf(&b, "Owner: %s\n\n", q.Request.Prompt)
		}
		if q.Response != nil && q.Response.Result.FinalResponse != "" {
			fmt.Fprintf(&b, "Agent: %s\n\n", q.Response.Result.FinalResponse)
		}
	}
	return b.String()
}

// designHistoryContext carries a design session's earlier conversation into
// the turns of its design thread until one of them has answered. A session
// opened before the design thread existed holds its conversation on the manager's
// thread, where this thread's backend session never saw it, so the
// agent reads the conversation and its latest brief here.
func designHistoryContext(repository *trace.Repository, stream config.WorkstreamID, designer, earlier trace.Thread) (string, error) {
	if slices.ContainsFunc(designer.Turns, func(q trace.QueuedTurn) bool { return q.Status() == "idle" }) {
		return "", nil
	}
	transcript := threadTranscript(earlier)
	if transcript == "" {
		return "", nil
	}
	brief, revision, err := LatestDesignBrief(repository, stream)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("\n\n## Earlier conversation\nThis session began before design sessions had a thread of their own. You wrote none of the messages below in this thread, but they are your conversation with the owner so far.\n\n")
	b.WriteString(transcript)
	if revision > 0 {
		fmt.Fprintf(&b, "## Latest brief (revision %d)\n%s\n", revision, brief.Content)
	}
	return b.String(), nil
}

// StartDesignWorkgroup hands a design session's latest drafted brief to the
// architect flow: it records the brief, with the conversation transcript
// attached for reference, as the workstream's handed input, exactly as an
// ordinary hand-in does. The workgroup's manager opens a new thread
// from that brief and transcript and never resumes the design conversation. It is refused, recording
// nothing, when the workstream is no longer a design session, a turn is
// running, or the agent has not drafted a brief yet.
func (s *Controller) StartDesignWorkgroup(ctx context.Context, raw string, requests ...DesignStartRequest) (DesignStartResponse, *APIError) {
	project, stream, repository, api := s.DesignTrace(raw)
	if api != nil {
		return DesignStartResponse{}, api
	}
	mu := DesignLock(repository, stream)
	if !mu.TryLock() {
		return DesignStartResponse{}, &APIError{Code: Conflict, Message: "a turn is running for this design session; try again once it finishes"}
	}
	defer mu.Unlock()
	if _, _, _, api := s.DesignTrace(raw); api != nil {
		return DesignStartResponse{}, api
	}
	th, err := repository.DesignerThread(stream)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return DesignStartResponse{}, &APIError{Code: Internal, Message: err.Error()}
	}
	earlier, err := earlierDesignThread(repository, stream)
	if err != nil {
		return DesignStartResponse{}, &APIError{Code: Internal, Message: err.Error()}
	}
	if UnfinishedSessionTurn(th) || UnfinishedSessionTurn(earlier) {
		return DesignStartResponse{}, &APIError{Code: Conflict, Message: "a turn is running for this design session; try again once it finishes"}
	}
	intent, found, err := DesignStartIntentOf(repository, stream)
	if err != nil {
		return DesignStartResponse{}, &APIError{Code: Internal, Message: err.Error()}
	}
	var revision *int
	if len(requests) > 0 {
		revision = requests[0].BriefRevision
	}
	if !found {
		docs, err := trace.DocumentsByID(repository, stream, HandedDocument)
		if err != nil {
			return DesignStartResponse{}, &APIError{Code: Internal, Message: err.Error()}
		}
		for _, d := range docs {
			if d.ID == HandedDocument {
				if d.Source != "design:"+string(stream) || d.Path != DesignBriefPath {
					return DesignStartResponse{}, &APIError{Code: Conflict, Message: "the design session already has a different handed input"}
				}
				if err := s.ReconcileDesignStart(ctx, repository, stream); err != nil {
					return DesignStartResponse{}, &APIError{Code: Internal, Message: err.Error()}
				}
				return DesignStartResponse{Project: project, Workstream: stream, State: HandedState, Handed: d.Path, Source: d.Source}, nil
			}
		}
		brief, latest, err := LatestDesignBrief(repository, stream)
		if err != nil {
			return DesignStartResponse{}, &APIError{Code: Internal, Message: err.Error()}
		}
		if revision != nil && *revision != latest {
			return DesignStartResponse{}, &APIError{Code: Conflict, Message: "the brief has changed; read the latest brief before starting"}
		}
		if latest == 0 {
			return DesignStartResponse{}, &APIError{Code: Validation, Message: "the design agent has not drafted a brief yet; keep talking to it until it records one"}
		}
		if strings.TrimSpace(brief.Content) == "" {
			return DesignStartResponse{}, &APIError{Code: Internal, Message: "cannot read the drafted brief"}
		}
		if selected, recorded, err := DesignSelectionOf(repository, stream); err != nil {
			return DesignStartResponse{}, &APIError{Code: Internal, Message: err.Error()}
		} else if recorded {
			brief.Projects = make([]config.ProjectID, 0, len(selected.Members))
			for _, member := range selected.Members {
				brief.Projects = append(brief.Projects, member.Repo)
			}
		}
		kind, err := kinds.Normalize(brief.Kind)
		if err != nil {
			return DesignStartResponse{}, &APIError{Code: Validation, Message: err.Error()}
		}
		if err := briefKind(DesignBriefRecord{Kind: kind}).CheckBrief(len(brief.Projects), brief.NewProject != nil); err != nil {
			return DesignStartResponse{}, &APIError{Code: Validation, Message: err.Error()}
		}
		if len(brief.Projects) > 0 || brief.NewProject == nil {
			if api := s.ValidateProjects(ctx, brief.Projects); api != nil {
				return DesignStartResponse{}, api
			}
		}
		var creation config.ProjectID
		if brief.NewProject != nil {
			if api := s.CheckDesignNewProject(ctx, brief.NewProject); api != nil {
				return DesignStartResponse{}, api
			}
			creation, err = s.ProjectCreation.Reserve()
			if err != nil {
				return DesignStartResponse{}, &APIError{Code: Internal, Message: "cannot reserve a project identity under the root; check its permissions"}
			}
		}
		transcript, err := DesignTranscript(repository, stream)
		if err != nil {
			return DesignStartResponse{}, &APIError{Code: Internal, Message: err.Error()}
		}
		now := s.Now()
		handed := trace.Document{Header: OwnerHeader(HandedDocument, project, stream, DesignStartTransition, now), Path: DesignBriefPath,
			Content: strings.TrimRight(brief.Content, "\n") + "\n" + DesignTranscriptHeading + transcript, Source: "design:" + string(stream)}
		handed.Schema = "osmia.trace.document"
		intent = DesignStartIntent{BriefRevision: latest, Kind: kind, Projects: brief.Projects, Handed: handed}
		if brief.NewProject != nil {
			pinned := *brief.NewProject
			intent.NewProject, intent.Creation = &pinned, creation
		}
		data, err := json.Marshal(intent)
		if err != nil {
			return DesignStartResponse{}, &APIError{Code: Internal, Message: err.Error()}
		}
		h := OwnerHeader(DesignStartIntentDocument, project, stream, DesignStartTransition, now)
		h.Schema = "osmia.trace.document"
		if err := repository.RecordDocuments(ctx, []trace.Document{{Header: h, Path: "tools/design-start.json", Content: string(data)}}); err != nil {
			return DesignStartResponse{}, &APIError{Code: Internal, Message: err.Error()}
		}
		if err := s.Step("design-start-intent-recorded"); err != nil {
			return DesignStartResponse{}, &APIError{Code: Internal, Message: err.Error()}
		}
	} else if revision != nil && *revision != intent.BriefRevision {
		return DesignStartResponse{}, &APIError{Code: Conflict, Message: "a start is already pinned to another brief revision"}
	}
	if err := s.PreparePinnedDesignStart(ctx, repository, stream, intent); err != nil {
		return DesignStartResponse{}, &APIError{Code: Internal, Message: err.Error()}
	}
	if err := repository.BeginFreshManager(ctx, stream); err != nil {
		return DesignStartResponse{}, &APIError{Code: Internal, Message: err.Error()}
	}
	if err := s.ResumeHandedDesign(ctx, repository, stream, intent.Handed); err != nil {
		return DesignStartResponse{}, &APIError{Code: Internal, Message: err.Error()}
	}
	if err := s.RefreshRuntime(); err != nil {
		return DesignStartResponse{}, &APIError{Code: Internal, Message: err.Error()}
	}
	return DesignStartResponse{Project: project, Workstream: stream, State: HandedState, Handed: intent.Handed.Path, Source: intent.Handed.Source}, nil
}

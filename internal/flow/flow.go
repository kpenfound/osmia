// Package flow is the spine: what the service does as a workstream moves
// from hand-in to deletion. It registers the entry effects of the spine's
// moves with internal/core and reacts to the results of turns and
// operations. It calls a workstream's kind through the Kind interface and
// never names one.
package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/issues"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

// ProjectData is what a project subject holds: one repository.
type ProjectData struct {
	Storage ProjectStorage `json:"storage,omitzero" openapi:"readonly"`
	// Upstream and Fork are owner/repository names on GitHub and
	// namespace/project paths on GitLab, where groups may nest. Fork is empty
	// for a project that delivers through its own upstream.
	Upstream   string `json:"upstream"`
	Fork       string `json:"fork,omitempty"`
	BaseBranch string `json:"base_branch"`
	// Delivery is "jev" for a project that may land on its base branch.
	Delivery string `json:"delivery,omitempty"`
	// Host names the repository host the project lives on: GitHubHost,
	// GitLabHost, or empty for GitHub.
	Host string `json:"host,omitempty"`
	// CI names the service whose statuses on the pushed commit the final
	// review waits for: NoCI, or a status reader the service has for the
	// project's host.
	CI           string              `json:"ci,omitempty"`
	BuilderHosts []store.BuilderHost `json:"builder_hosts,omitzero"`
	// TelemetryServices lists the service.name values this project may read.
	TelemetryServices []string `json:"telemetry_services,omitzero"`
}

const (
	// NoCI is the CI of a project nothing checks after the push.
	NoCI = "none"
	// GitHubHost and GitLabHost name the repository hosts a project may select.
	// An empty host selection means GitHubHost, so it is always a valid choice.
	GitHubHost = "github"
	GitLabHost = "gitlab"
)

// WorkgroupData is what a workgroup subject holds.
type WorkgroupData struct {
	Projects   []string `json:"projects"`
	Kind       string   `json:"kind"`
	SkipDebate bool     `json:"skip_debate,omitempty"`
	// References are the projects the work reads and does not change.
	References []string `json:"references,omitempty"`
	// Round is the debate round in progress or last finished.
	Round int `json:"round,omitempty"`
}

// Seal pins what a ratification approved. References holds, for each
// project the work reads and does not change, the commit its turns read it
// at from then on.
type Seal struct {
	Base             string                     `json:"base"`
	Pins             map[string]int             `json:"pins"`
	Draft            string                     `json:"draft,omitempty"`
	References       map[string]string          `json:"references,omitempty"`
	ReferenceSources map[string]ReferenceSource `json:"reference_sources,omitempty"`
}

// PullRequest is what the service knows of a workstream's pull request.
type PullRequest struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	// Pushed is the signed commit on the remote branch, and Reviewed the
	// unsigned commit it was made from.
	Pushed   string `json:"pushed"`
	Reviewed string `json:"reviewed"`
	Base     string `json:"base"`
	Ready    bool   `json:"ready,omitempty"`
	Title    string `json:"title,omitempty"`
	Body     string `json:"body,omitempty"`
	// Described is true once a final review wrote the title and body.
	Described bool `json:"described,omitempty"`
}

// CheckResult is the result of one run of a project's checks.
type CheckResult struct {
	// State is passed, failed, pending or none.
	State  string   `json:"state"`
	Failed []string `json:"failed,omitempty"`
	Flaky  []string `json:"flaky,omitempty"`
	URL    string   `json:"url,omitempty"`
	// Output references the stored check output, if any.
	Output string `json:"output,omitempty"`
	// Selection says which checks ran and why, when fewer than all did.
	Selection string `json:"selection,omitempty"`
	// SelectionDetails explains fallbacks and context omitted to fit.
	SelectionDetails string `json:"selection_details,omitempty"`
	// Reported is true when an agent session ran the checks and reported
	// the result. The service read no exit status of its own.
	Reported bool `json:"reported,omitempty"`
}

// Objection is one objection a committee member raised in debate. Brief
// marks an objection to a revision on the brief's grounds: a spec change
// contradicts the brief or goes beyond it.
type Objection struct {
	By     string `json:"by,omitempty"`
	What   string `json:"what"`
	Cites  string `json:"cites,omitempty"`
	Change string `json:"change,omitempty"`
	Brief  bool   `json:"brief,omitempty"`
}

// Finding is one finding of a review.
type Finding struct {
	Blocking bool   `json:"blocking,omitempty"`
	What     string `json:"what"`
	Where    string `json:"where,omitempty"`
	Action   string `json:"action"`
	Criteria []int  `json:"criteria,omitempty"`
	// Earlier is the number of the finding of the last review this one
	// continues, on a follow-up review of a unit.
	Earlier int `json:"earlier,omitempty"`
}

// DirectApproval describes the evidence for landing a direct candidate.
type DirectApproval string

// The basis for direct approval can be unknown in records without a candidate.
const (
	Satisfactory        DirectApproval = "satisfactory"
	ReviewLimit         DirectApproval = "review-limit"
	OwnerOverFindings   DirectApproval = "owner-over-findings"
	OwnerWithoutReview  DirectApproval = "owner-without-review"
	FindingsRecorded    DirectApproval = "findings"
	ApprovalUnspecified DirectApproval = "unspecified"
)

// FinalReview records a branch review or the approval of a direct candidate.
type FinalReview struct {
	Design      int               `json:"design,omitempty"`
	Peers       map[string]string `json:"peers,omitempty"`
	Integration string            `json:"integration,omitempty"`
	Approval    DirectApproval    `json:"approval,omitempty"`
	Candidate   string            `json:"candidate,omitempty"`
	Number      int               `json:"number"`
	Commit      string            `json:"commit"`
	Summary     string            `json:"summary"`
	Findings    []Finding         `json:"findings,omitempty"`
	Checks      *CheckResult      `json:"checks,omitempty"`
	// Unchecked is true when the owner chose to continue without check
	// results.
	Unchecked bool `json:"unchecked,omitempty"`
}

// WorkstreamData is what a workstream subject holds beyond its state.
type WorkstreamData struct {
	IntentRevision string                       `json:"intent_revision,omitempty"`
	BuilderHosts   map[string]store.BuilderHost `json:"builder_hosts,omitempty"`
	Design         int                          `json:"design,omitempty"`
	Kind           string                       `json:"kind"`
	Status         string                       `json:"status,omitempty"`
	Branch         string                       `json:"branch,omitempty"`
	// Epoch numbers the debate, Round is its round in progress or last
	// finished, Debated is true once it ended, and Objections are those
	// that stood then.
	Epoch      int         `json:"epoch,omitempty"`
	Round      int         `json:"round,omitempty"`
	Debated    bool        `json:"debated,omitempty"`
	Objections []Objection `json:"objections,omitempty"`
	Reply      string      `json:"reply,omitempty"`
	Seal       *Seal       `json:"seal,omitempty"`
	// Head is the feature branch's commit as the service last moved it.
	Head        string       `json:"head,omitempty"`
	PullRequest *PullRequest `json:"pull_request,omitempty"`
	Review      *FinalReview `json:"review,omitempty"`
	Reviews     int          `json:"reviews,omitempty"`
	// UnattributedReview preserves a delivery record that did not identify its candidate.
	UnattributedReview *FinalReview `json:"unattributed_review,omitempty"`
	// DeliveryRounds counts outcomes across plan revisions, including reuse of a direct approval.
	DeliveryRounds int `json:"delivery_rounds,omitempty"`
	// Outcome is how the workstream ended, once it has: merged, closed,
	// abandoned or the word its kind gave.
	Outcome string  `json:"outcome,omitempty"`
	CostUSD float64 `json:"cost_usd,omitempty"`
	// Direct is true for a workstream built straight from its brief: one
	// unit, no architect or debate and no separate branch review.
	Direct bool `json:"direct,omitempty"`
	// BudgetUSD and BudgetHours are the owner's limits. Before building,
	// a zero inherits the configured default unless explicitly removed.
	BudgetUSD      float64 `json:"budget_usd,omitempty"`
	BudgetHours    float64 `json:"budget_hours,omitempty"`
	UnlimitedUSD   bool    `json:"unlimited_usd,omitempty"`
	UnlimitedHours bool    `json:"unlimited_hours,omitempty"`
	// Started is when building began. RanHours counts each session and
	// operation since then, excluding waits.
	Started  time.Time `json:"started,omitzero"`
	RanHours float64   `json:"ran_hours,omitempty"`
	// Base is the workstream this one was handed in on top of.
	Base string `json:"base,omitempty"`
	// Rebased is when the feature branch was last rebased onto upstream.
	Rebased time.Time `json:"rebased,omitzero"`
}

// DirectReview gives the landed candidate's approval and any reviewer-written PR text.
type DirectReview struct {
	FinalReview
	Title string
	Body  string
}

// BuildSummary keeps the record for reviewers and revision authors separate
// from public results and check attribution.
type BuildSummary struct {
	Internal string
	Results  string
	Notice   string
}

// GitWorkspace identifies a build workspace. Required workspaces must be
// present. For an optional workspace, a linked worktree or an exact branch
// tip in this subject's Commits establishes ownership. A shared ancestor
// does not. Started means acquisition was attempted, so an unverified
// branch needs repair instead of being ignored.
type GitWorkspace struct {
	Name, Branch string
	Required     bool
	Started      bool
	Commits      []string
}

// GitMove describes a branch move an active operation may have started.
// Untouched means the operation still appears to be awaiting its first run.
// OutcomeRecorded means a retry can return the original decision.
type GitMove struct {
	Workspace, Operation string
	From, To             string
	Untouched            bool
	OutcomeRecorded      bool
}

// GitState lists the commits, workspaces and pending moves of a build.
type GitState struct {
	Commits    []string
	Workspaces []GitWorkspace
	Moves      []GitMove
}

// Kind is the code that runs a workstream while it is building.
type Kind interface {
	GitState(r *store.Reader, workstream, branch string) (GitState, error)
	Name() string
	// Documents lists the documents the architect drafts and the owner
	// ratifies for this kind.
	Documents() []string
	// Validate checks drafted documents, by path.
	Validate(documents map[string]string) error
	// Direct returns the documents of a workstream built straight from
	// its brief, with no architect and no debate; nil when the kind is
	// always planned.
	Direct(title, brief string) map[string]string
	// Reviewed returns the approval of a direct workstream's landed candidate.
	Reviewed(r *store.Reader, workstream store.Subject) (DirectReview, error)
	// Grown says what a redraft adds to the documents it answers a debate
	// about, such as criteria; empty when it adds nothing. A debate may
	// cut and sharpen a draft, and may not enlarge it.
	Grown(before, after map[string]string) string
	// Guidance is what the architect is told about this kind's documents.
	Guidance() string
	// Step advances the building state of a workstream. The spine calls
	// it when the workstream enters building and after every result that
	// could let it continue. It returns true when the build is complete.
	Step(tx *store.Tx, workstream store.Subject) (complete bool, err error)
	// Settled reports whether nothing of the build is in flight.
	Settled(r *store.Reader, workstream store.Subject) (bool, string, error)
	// Summary describes what landed and what the pull request should show.
	Summary(r *store.Reader, workstream store.Subject) (BuildSummary, error)
	// Notes supplies the title and body of any build notes for final review.
	Notes(r *store.Reader, workstream store.Subject) (title, body string, err error)
	// PlanPath is the path of the document a revision may change without
	// changing what the owner approved; empty when the kind has none.
	PlanPath() string
	// Revised brings the build in line with the workstream's documents
	// after a revision changed them.
	Revised(tx *store.Tx, workstream store.Subject) error
	// After names the projects whose member of the workgroup must merge
	// before this workstream is delivered, read from its documents.
	After(r *store.Reader, workstream store.Subject) ([]string, error)
}

// PushedCommit is a delivered commit whose checks are read. Repository is
// where it was pushed, the project's fork when it has one, and Upstream is the
// repository its pull request targets. They are equal without a fork.
type PushedCommit struct {
	Repository string
	Upstream   string
	Commit     string
}

// Statuses reads the check statuses a repository host holds for a pushed
// commit. A host may run a fork's checks in either repository.
type Statuses interface {
	// Host names the repository host the statuses are read from. Only a
	// project on that host may choose the reader.
	Host() string
	Statuses(ctx context.Context, pushed PushedCommit) (CheckResult, error)
}

// Issues is a repository host's issue boundary: Fetch renders an issue to
// Markdown for hand-in, and the Discovery methods search a repository's issues
// and read one by number for the advocate. Both the GitHub and GitLab issue
// clients satisfy it, so the factory resolves it per project.
type Issues interface {
	issues.Client
	issues.Discovery
}

// Signer makes the owner-signed commit of a reviewed history.
type Signer func(ctx context.Context, git *workspace.Git, operation, base, head string, messages []workspace.DeliveryMessage) (string, error)

// Action carries out one operation. It may run more than once for the same
// operation and must find what an earlier attempt already did.
type Action func(ctx context.Context, op store.Operation) (result any, err error)

// Later is returned by an Action whose result is not available yet. The
// operation stays pending and runs again after the delay. It is not a
// failure and spends no retry.
type Later struct {
	After time.Duration
	Why   string
}

func (l *Later) Error() string { return l.Why }

// Factory holds what the spine needs.
type Factory struct {
	Workers func() any
	Root    string
	Store   *store.Store
	Core    *core.Core
	// GitHosts, Pulls and Issues are the repository-host boundaries a project
	// resolves by its Host: the git push/fetch host, the pull/merge-request
	// client and the issue boundary. An empty host resolves to GitHubHost, and
	// an entry is absent when its host is not configured.
	GitHosts map[string]workspace.Host
	Pulls    map[string]pulls.Client
	Issues   map[string]Issues
	Config   *config.Config
	Turns    *turns.Runner
	// Statuses lists CI providers by project setting.
	Statuses map[string]Statuses
	Sign     Signer
	Rerun    Rerunner
	// Memory supplies the tools planning roles read project memory with;
	// nil gives them none.
	Memory interface {
		Tools(project, scope string) []turns.Tool
	}
	Now func() time.Time

	kinds     map[string]Kind
	actions   map[string]Action
	finished  map[string]func(tx *store.Tx, op store.Operation) error
	turnEnded map[string]func(tx *store.Tx, turn store.Turn) error

	requirements map[machine.Requirement]core.Check
}

// New wires the spine onto a core: its effects, requirement checks, turn
// types and operations.
func New(f *Factory) *Factory {
	f.kinds, f.actions = map[string]Kind{}, map[string]Action{}
	f.requirements = map[machine.Requirement]core.Check{}
	f.finished, f.turnEnded = map[string]func(*store.Tx, store.Operation) error{}, map[string]func(*store.Tx, store.Turn) error{}
	if f.Now == nil {
		f.Now = time.Now
	}
	if f.Sign == nil {
		f.Sign = func(ctx context.Context, git *workspace.Git, operation, base, head string, messages []workspace.DeliveryMessage) (string, error) {
			return git.SignDelivery(ctx, operation, base, head, messages, false)
		}
	}
	f.Turns.Ended = f.turnEnd
	f.Turns.Extend = f.teamContext
	f.registerConsultation()
	f.registerInvestigation()
	f.Turns.Ran = func(tx *store.Tx, turn store.Turn, ran time.Duration) error { return f.Ran(tx, turn.Workstream, ran) }
	f.Core.Moved = f.moved
	f.Core.Waiting = f.waiting
	f.Core.Answered = func(tx *store.Tx, d store.Decision) error { f.decided(tx, d); return nil }
	f.registerIntake()
	f.registerDelivery()
	f.registerManager()
	f.registerDesign()
	f.registerQueue()
	f.registerRevision()
	f.registerEdges()
	f.registerRebase()
	f.registerEffects()
	f.registerStuck()
	return f
}

// AddKind registers a workstream kind.
func (f *Factory) AddKind(k Kind) { f.kinds[k.Name()] = k }

// Kinds lists the registered kind names.
func (f *Factory) Kinds() []string {
	var out []string
	for name := range f.kinds {
		out = append(out, name)
	}
	return out
}

// Act registers the action of an operation and what the spine does when it
// succeeded.
func (f *Factory) Act(name string, action Action, finished func(tx *store.Tx, op store.Operation) error) {
	f.actions[name] = action
	f.finished[name] = finished
}

// Action returns the action of an operation.
func (f *Factory) Action(name string) (Action, bool) { a, ok := f.actions[name]; return a, ok }

// OperationEnded runs what the spine does when an operation succeeded.
func (f *Factory) OperationEnded(tx *store.Tx, op store.Operation) error {
	if fn := f.finished[op.Action]; fn != nil {
		return fn(tx, op)
	}
	return nil
}

// WhenTurnEnds registers what happens when a turn of a type ends done.
func (f *Factory) WhenTurnEnds(turnType string, fn func(tx *store.Tx, turn store.Turn) error) {
	f.turnEnded[turnType] = fn
}

func (f *Factory) turnEnd(tx *store.Tx, turn store.Turn) error {
	if err := f.spend(tx, turn); err != nil {
		return err
	}
	if turn.State != store.TurnDone {
		return nil
	}
	if opened, err := f.opened(tx, turn); opened || err != nil {
		return err
	}
	if stale, err := f.reconcileResult(tx, turn); err != nil || stale {
		return err
	}
	if fn := f.turnEnded[turn.Type]; fn != nil {
		return fn(tx, turn)
	}
	return nil
}

func decode[T any](s store.Subject) (T, error) {
	var v T
	err := s.Decode(&v)
	return v, err
}

// Workstream reads a workstream subject's data.
func Workstream(s store.Subject) (WorkstreamData, error) { return decode[WorkstreamData](s) }

// FindProject resolves an exact project ID before considering a project name.
func FindProject(reader *store.Reader, ref string) (store.Subject, error) {
	projects, err := reader.ByKind(string(machine.Project))
	if err != nil {
		return store.Subject{}, err
	}
	for _, project := range projects {
		if project.ID == ref {
			return project, nil
		}
	}
	for _, project := range projects {
		if project.Name == ref {
			return project, nil
		}
	}
	return store.Subject{}, store.ErrNotFound
}

// Project reads the project subject a subject belongs to.
func (f *Factory) Project(r *store.Reader, id string) (store.Subject, ProjectData, error) {
	s, err := r.Subject(id)
	if err != nil {
		return s, ProjectData{}, err
	}
	p, err := decode[ProjectData](s)
	return s, p, err
}

// Settle validates project settings and defaults the repository host to
// GitHub and CI to none. CI must be none or a reader of the project's host,
// unless it equals storedCI, the setting the project already has, which is kept
// as it is. storedCI is empty for a project being registered.
func (f *Factory) Settle(p ProjectData, storedCI string) (ProjectData, error) {
	if p.Delivery != "" && p.Delivery != "jev" {
		return p, &core.Refused{Reason: "delivery must be empty for a pull request or jev"}
	}
	if p.Host == "" {
		p.Host = GitHubHost
	}
	if p.CI == "" {
		p.CI = NoCI
	}
	if _, ok := f.GitHosts[p.Host]; !ok && p.Host != GitHubHost {
		return p, &core.Refused{Reason: "host is " + hostChoices(f.GitHosts)}
	}
	if valid := f.ciChoices(p.Host); p.CI != storedCI && !slices.Contains(valid, p.CI) {
		return p, &core.Refused{Reason: fmt.Sprintf("ci is %s for a project on %s", strings.Join(valid, " or "), p.Host)}
	}
	seen := make(map[string]bool)
	for _, name := range p.TelemetryServices {
		if strings.TrimSpace(name) == "" || strings.ContainsAny(name, "\r\n\v\f\u0085\u2028\u2029") || seen[name] {
			return p, &core.Refused{Reason: "telemetry_services must be distinct, non-blank, single-line names"}
		}
		seen[name] = true
	}
	return p, nil
}

func (f *Factory) ciChoices(host string) []string {
	names := []string{NoCI}
	for _, name := range slices.Sorted(maps.Keys(f.Statuses)) {
		if f.Statuses[name].Host() == host {
			names = append(names, name)
		}
	}
	return names
}

// hostChoices names the repository hosts a project may select: GitHubHost,
// always valid as the default, together with every configured host.
func hostChoices(hosts map[string]workspace.Host) string {
	names := map[string]struct{}{GitHubHost: {}}
	for name := range hosts {
		names[name] = struct{}{}
	}
	return strings.Join(slices.Sorted(maps.Keys(names)), " or ")
}

// SaveSettings preserves private fields in the stored record and returns
// the project with only its public data.
func (p ProjectData) SaveSettings(tx *store.Tx, project store.Subject) (store.Subject, error) {
	var record map[string]json.RawMessage
	if err := project.Decode(&record); err != nil {
		return store.Subject{}, err
	}
	public, err := json.Marshal(p)
	if err != nil {
		return store.Subject{}, err
	}
	delete(record, "fork")
	delete(record, "delivery")
	if err := json.Unmarshal(public, &record); err != nil {
		return store.Subject{}, err
	}
	updated, err := tx.SetData(project, record)
	if err != nil {
		return store.Subject{}, err
	}
	updated.Data = public
	return updated, nil
}

// Adopt assigns GitHub to projects without a recorded repository host, and the
// named CI provider to projects without a recorded choice, or none when that
// provider does not read the project's host.
func (f *Factory) Adopt(ctx context.Context, ci string) error {
	return f.Store.Update(ctx, func(tx *store.Tx) error {
		projects, err := tx.Reader().ByKind(string(machine.Project))
		if err != nil {
			return err
		}
		for _, s := range projects {
			p, err := decode[ProjectData](s)
			if err != nil {
				return err
			}
			if p.CI != "" && p.Host != "" {
				continue
			}
			p.Host = host(p)
			if p.CI == "" {
				p.CI = NoCI
				if slices.Contains(f.ciChoices(p.Host), ci) {
					p.CI = ci
				}
			}
			if _, err := p.SaveSettings(tx, s); err != nil {
				return err
			}
		}
		return nil
	})
}

// host returns a project's repository host, defaulting an empty selection to
// GitHub so projects registered before the host selector existed resolve to it.
func host(p ProjectData) string {
	if p.Host == "" {
		return GitHubHost
	}
	return p.Host
}

// HostUnavailable reports a project whose repository host this service has no
// configuration for.
type HostUnavailable struct{ Host string }

func (e *HostUnavailable) Error() string {
	return fmt.Sprintf("the repository host %s is not configured", e.Host)
}

// GitHostOf resolves the git push/fetch host for a project's repository host.
// GitHub is always available. Any other host without an entry is refused with
// a HostUnavailable.
func (f *Factory) GitHostOf(p ProjectData) (workspace.Host, error) {
	name := host(p)
	h, ok := f.GitHosts[name]
	if !ok && name != GitHubHost {
		return h, &HostUnavailable{Host: name}
	}
	return h, nil
}

// RepositoryUnavailable is why a project's repository may not be used now, or
// nil: its storage is being upgraded or needs repair, or its repository host is
// not configured. Work that needs the repository waits until it is nil.
func (f *Factory) RepositoryUnavailable(p ProjectData) error {
	if p.Storage.Held() {
		return errors.New("project storage is being upgraded")
	}
	_, err := f.GitHostOf(p)
	return err
}

// PullsOf resolves the pull/merge-request client for a project's repository
// host, or nil when its host has none.
func (f *Factory) PullsOf(p ProjectData) pulls.Client { return f.Pulls[host(p)] }

// IssuesOf resolves the issue boundary for a project's repository host.
func (f *Factory) IssuesOf(p ProjectData) (Issues, bool) {
	client, ok := f.Issues[host(p)]
	return client, ok
}

// Git returns the workspace provider of a project. It refuses every command
// while the project's repository is unavailable.
func (f *Factory) Git(projectID string, p ProjectData) *workspace.Git {
	h, _ := f.GitHostOf(p)
	git := h.Project(f.Root, projectID, p.Upstream, p.Fork)
	git.Unavailable = f.RepositoryUnavailable(p)
	return git
}

// KindOf returns the kind of a workstream.
func (f *Factory) KindOf(s store.Subject) (Kind, error) {
	data, err := Workstream(s)
	if err != nil {
		return nil, err
	}
	k, ok := f.kinds[data.Kind]
	if !ok {
		return nil, fmt.Errorf("workstream %s has kind %q, which this build does not run", s.ID, data.Kind)
	}
	return k, nil
}

// Queue queues a turn on a subject.
func (f *Factory) Queue(tx *store.Tx, s store.Subject, turnType, role, thread, note, cause string) (store.Turn, error) {
	return tx.QueueTurn(store.Turn{ID: core.NewID("t"), Subject: s.ID, Project: s.Project, Workgroup: s.Workgroup, Workstream: s.Workstream, Type: turnType, Role: role, Thread: thread, Note: note, Cause: cause})
}

// Start starts an operation on a subject.
func (f *Factory) Start(tx *store.Tx, s store.Subject, action string, input any) (store.Operation, error) {
	data, err := json.Marshal(input)
	if err != nil {
		return store.Operation{}, err
	}
	return tx.StartOperation(store.Operation{ID: core.NewID("o"), Subject: s.ID, Project: s.Project, Workgroup: s.Workgroup, Workstream: s.Workstream, Action: action, Input: data})
}

func (f *Factory) moved(tx *store.Tx, s store.Subject) error {
	r := tx.Reader()
	active, err := r.ActiveTurnsOn(s.ID)
	if err != nil {
		return err
	}
	for _, turn := range active {
		from := turn.State
		turn.State, turn.Ended, turn.Error = store.TurnCancelled, tx.Now(), "the "+s.Kind+" moved to "+s.State
		if err := tx.SaveTurn(turn, from); err != nil {
			return err
		}
	}
	operations, err := r.OperationsOn(s.ID)
	if err != nil {
		return err
	}
	for _, op := range operations {
		if !op.Active() {
			continue
		}
		from := op.State
		op.State, op.Ended, op.Error = store.OperationFailed, tx.Now(), "superseded: the "+s.Kind+" moved to "+s.State
		if err := tx.SaveOperation(op, from); err != nil {
			return err
		}
	}
	if s.Kind == string(machine.Design) && s.State == string(machine.Ready) {
		return tx.AdvanceSuggestion(s.Project, s.ID, store.SuggestionChange{Status: s.State, Design: s.ID})
	}
	return nil
}

// Budget returns what a workstream may cost and how long it may build, from
// the configuration: the direct limits for a workstream built straight from
// its brief and the planned ones otherwise.
func (f *Factory) Budget(direct bool) (usd, hours float64) {
	if direct {
		return f.Config.Budget.DirectUSD, f.Config.Budget.DirectHours
	}
	return f.Config.Budget.PerWorkstreamUSD, f.Config.Budget.PerWorkstreamHours
}

func (f *Factory) spend(tx *store.Tx, turn store.Turn) error {
	if turn.Workstream == "" {
		return nil
	}
	w, err := tx.Reader().Subject(turn.Workstream)
	if err != nil {
		return nil
	}
	if w.Kind != string(machine.Workstream) {
		return nil
	}
	data, err := Workstream(w)
	if err != nil {
		return err
	}
	if turn.CostUSD != 0 {
		data.CostUSD += turn.CostUSD
		if _, err := tx.SetData(w, data); err != nil {
			return err
		}
	}
	return f.budget(tx, w, data)
}

// Ran counts how long a session or an operation of a workstream ran against
// the workstream's budget of hours, once its building has begun.
func (f *Factory) Ran(tx *store.Tx, workstream string, ran time.Duration) error {
	if workstream == "" {
		return nil
	}
	w, err := tx.Reader().Subject(workstream)
	if err != nil || w.Kind != string(machine.Workstream) {
		return nil
	}
	data, err := Workstream(w)
	if err != nil {
		return err
	}
	if data.Started.IsZero() {
		return nil
	}
	data.RanHours += ran.Hours()
	if w, err = tx.SetData(w, data); err != nil {
		return err
	}
	return f.budget(tx, w, data)
}

func (f *Factory) budget(tx *store.Tx, w store.Subject, data WorkstreamData) error {
	limits := f.effectiveBudget(data)
	var over []string
	if limits.usd > 0 && data.CostUSD >= limits.usd {
		cost := dollars(data.CostUSD)
		if data.Started.IsZero() {
			cost += " in planning"
		}
		over = append(over, fmt.Sprintf("it has cost %s of its %s", cost, dollars(limits.usd)))
	}
	if limits.hours > 0 && data.RanHours >= limits.hours {
		over = append(over, fmt.Sprintf("its sessions and operations have run for %g hours of its %g", data.RanHours, limits.hours))
	}
	if len(over) == 0 {
		return nil
	}
	_, err := f.Core.Open(tx, core.Ask{Kind: machine.Budget, Subject: w.ID,
		Question: fmt.Sprintf("%q has reached its budget: %s.", w.Name, strings.Join(over, ", and ")),
		Detail:   "Raise the budget with dollars, such as 40, or hours, such as 6h, or both, such as 40 6h. The work holds until you answer."})
	return err
}

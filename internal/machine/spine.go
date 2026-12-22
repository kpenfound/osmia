package machine

// The subject kinds every workstream has, whatever its kind.
const (
	Workstream Kind = "workstream"
	Revision   Kind = "revision"
	Rebase     Kind = "rebase"
	Edge       Kind = "edge"
	Design     Kind = "design"
	// Workgroup and Project hold decisions and have no moves of their own.
	Workgroup Kind = "workgroup"
	Project   Kind = "project"
)

// Workstream states.
const (
	Handed    State = "handed"
	Sketched  State = "sketched"
	InShed    State = "in-shed"
	Ratified  State = "ratified"
	Building  State = "building"
	Assembled State = "assembled"
	Delivered State = "delivered"
	Gone      State = "gone"
)

// Revision states.
const (
	Drafting  State = "drafting"
	Debating  State = "debating"
	Proposed  State = "proposed"
	Applied   State = "applied"
	Rejected  State = "rejected"
	Withdrawn State = "withdrawn"
)

// Rebase states.
const (
	Rebasing        State = "rebasing"
	Conflicted      State = "conflicted"
	ReviewingRebase State = "reviewing"
	Rebased         State = "done"
	Skipped         State = "skipped"
)

// Edge states.
const (
	Waiting   State = "waiting"
	Satisfied State = "satisfied"
	Dropped   State = "dropped"
)

// Design session states. A design waiting in the factory queue is
// Proposed, when it was accepted from outside, or Ready, when the owner
// queued it or marked it ready; Proposed is shared with revisions.
const (
	Open    State = "open"
	Ready   State = "ready"
	Started State = "started"
)

// Requirements of spine moves.
const (
	// Idle holds when no operation of the subject's workstream is running.
	Idle Requirement = "idle"
	// MembersSealed holds when every member of the workgroup has a
	// succeeded seal operation.
	MembersSealed Requirement = "members-sealed"
	// BuildSettled holds when the workstream's kind reports nothing in
	// flight.
	BuildSettled Requirement = "build-settled"
	// WorkLeft holds when the workstream's kind reports something still to
	// build. A workstream with nothing left would leave building at once
	// and publish the same branch again.
	WorkLeft Requirement = "work-left"
	// PullRequestOpen holds while the workstream's pull request is open.
	PullRequestOpen Requirement = "pull-request-open"
	// ReviewCurrent holds when a recorded final review or direct approval
	// covers the commit the service prepared for delivery.
	ReviewCurrent Requirement = "review-current"
	// EdgesSettled holds when no dependency edge of the workstream is
	// waiting.
	EdgesSettled Requirement = "edges-settled"
	// BaseMerged holds when the workstream this one was built on top of,
	// if any, has merged. Until then its own pull request also shows that
	// workstream's changes.
	BaseMerged Requirement = "base-merged"
	// PlanOnly holds for a revision that changes no spec and no charter.
	PlanOnly Requirement = "plan-only"
	// BriefNamed holds for a design whose brief revision the move's own
	// operation checked against the revision the starter saw.
	BriefNamed Requirement = "brief-named"
	// HandInFits holds for a design whose kind and projects a hand-in
	// accepts.
	HandInFits Requirement = "hand-in-fits"
)

// Entry effects of spine moves and decision options.
const (
	EnterDraft        Entry = "draft"
	EnterShed         Entry = "start-shed"
	EnterDebate       Entry = "debate"
	EnterSeal         Entry = "seal"
	EnterBuild        Entry = "build"
	EnterAssemble     Entry = "assemble"
	EnterMarkReady    Entry = "mark-ready"
	EnterDelete       Entry = "delete"
	EnterReviseDraft  Entry = "draft-revision"
	EnterReviseDebate Entry = "debate-revision"
	EnterPropose      Entry = "propose-revision"
	EnterApply        Entry = "apply-revision"
	EnterWithdraw     Entry = "withdraw-revision"
	EnterRebase       Entry = "rebase"
	EnterResolve      Entry = "resolve-conflict"
	EnterReviewRebase Entry = "review-conflict"
	EnterRebased      Entry = "finish-rebase"
	EnterSkipRebase   Entry = "skip-rebase"
	EnterSatisfied    Entry = "satisfy-edge"
	EnterStart        Entry = "start-workgroup"
	EnterQueue        Entry = "queue-design"

	RunAnswerAsker Entry = "answer-asker"
	RunRatify      Entry = "ratify-members"
	RunRedraft     Entry = "redraft-members"
	RunDebate      Entry = "debate-members"
	RetryStorage   Entry = "retry-storage"
	RunRetry       Entry = "retry-work"
	RunKeepWaiting Entry = "keep-waiting"
	RunRerunChecks Entry = "rerun-checks"
	RunSkipChecks  Entry = "continue-without-checks"
	RunRaiseBudget Entry = "raise-budget"
	RunRevise      Entry = "revise"
	RunPause       Entry = "pause"
	RunLand        Entry = "land"
)

// Decision kinds of the spine.
const (
	Question       DecisionKind = "question"
	OwnerQuestion  DecisionKind = "owner-question"
	ShedOutcome    DecisionKind = "shed-outcome"
	Ratify         DecisionKind = "ratify"
	PlanRevision   DecisionKind = "revision"
	IntentRevision DecisionKind = "intent-revision"
	StorageRepair  DecisionKind = "storage-repair"
	WorkStuck      DecisionKind = "work-stuck"
	Stalled        DecisionKind = "stalled"
	FinalOutcome   DecisionKind = "final-outcome"
	Deliver        DecisionKind = "deliver"
	ChecksMissing  DecisionKind = "checks-missing"
	Budget         DecisionKind = "budget"
	EdgeEnded      DecisionKind = "edge-ended"
	QueueBlocked   DecisionKind = "queue-blocked"
)

func states(s ...State) []State { return s }

func needs(r ...Requirement) []Requirement { return r }

// Spine returns the table of the subjects every workstream has: the
// workstream itself, revisions, rebases, edges and design sessions, with the
// spine's decisions. A kind adds its own rows and decisions to it.
func Spine() *Table {
	t := &Table{}
	live := states(Handed, Sketched, InShed, Ratified, Building, Assembled, Delivered)

	t.Add(Workstream,
		Row{From: states(None), To: Handed, Who: Owner, Entry: EnterDraft},
		Row{From: states(None), To: Ratified, Who: Owner, Entry: EnterSeal},
		Row{From: states(Handed), To: Sketched, Who: Service, Entry: EnterShed},
		Row{From: states(Handed, Sketched, InShed), To: Handed, Who: Manager, Requires: needs(Idle), Entry: EnterDraft},
		Row{From: states(Sketched, InShed), To: InShed, Who: Service, Entry: EnterDebate},
		Row{From: states(Sketched, InShed), To: InShed, Who: Manager, Requires: needs(Idle), Entry: EnterDebate},
		Row{From: states(Sketched, InShed), To: Ratified, Who: Owner, Requires: needs(Idle), Entry: EnterSeal},
		Row{From: states(Ratified), To: Ratified, Who: Manager, Requires: needs(Idle), Entry: EnterSeal},
		Row{From: states(Ratified), To: Building, Who: Service, Requires: needs(MembersSealed), Entry: EnterBuild},
		Row{From: states(Building), To: Building, Who: Manager, Requires: needs(Idle), Entry: EnterBuild},
		Row{From: states(Building), To: Assembled, Who: Service, Entry: EnterAssemble},
		Row{From: states(Building), To: Assembled, Who: Manager, Requires: needs(Idle, BuildSettled), Entry: EnterAssemble},
		Row{From: states(Assembled), To: Assembled, Who: Manager, Requires: needs(Idle), Entry: EnterAssemble},
		Row{From: states(Assembled), To: Assembled, Who: Service, Entry: EnterAssemble},
		Row{From: states(Assembled, Delivered), To: Building, Who: Service, Entry: EnterBuild},
		Row{From: states(Assembled, Delivered), To: Building, Who: Manager, Requires: needs(Idle, PullRequestOpen, WorkLeft), Entry: EnterBuild},
		Row{From: states(Assembled), To: Delivered, Who: Owner, Requires: needs(Idle, ReviewCurrent, BaseMerged), Entry: EnterMarkReady},
		Row{From: states(Delivered), To: Assembled, Who: Manager, Requires: needs(Idle, PullRequestOpen), Entry: EnterAssemble},
		Row{From: states(Building, Assembled, Delivered), To: Gone, Who: Service, Entry: EnterDelete},
		Row{From: live, To: Gone, Who: Owner, Entry: EnterDelete},
	)
	t.Terminal(Workstream, Gone)
	t.Describe(Workstream, None, Handed, "Draft again: the architect redrafts the spec and plan from the brief")
	t.Describe(Workstream, None, InShed, "Debate: the committee reviews the current draft")
	t.Describe(Workstream, InShed, InShed, "Debate again: the committee reviews the current draft from the first round")
	t.Describe(Workstream, None, Ratified, "Ratify this workstream alone, apart from the rest of its workgroup")
	t.Describe(Workstream, Ratified, Ratified, "Seal again: fetch upstream and create the branch again")
	t.Describe(Workstream, None, Building, "Build: return to building the plan's units")
	t.Describe(Workstream, Building, Building, "Build again: start whatever the plan says is ready")
	const afterPublish = "Direct work reuses its approval. Other work goes to final review."
	t.Describe(Workstream, None, Assembled, "Publish the branch. "+afterPublish)
	t.Describe(Workstream, Assembled, Assembled, "Republish the branch. "+afterPublish)
	t.Describe(Workstream, None, Delivered, "Mark the pull request ready for review")
	t.Describe(Workstream, None, Gone, "Abandon: delete this workstream and everything recorded for it")

	t.Add(Revision,
		Row{From: states(None), To: Drafting, Who: Service, Entry: EnterReviseDraft},
		Row{From: states(Drafting, Debating), To: Drafting, Who: Service, Entry: EnterReviseDraft},
		Row{From: states(None), To: Drafting, Who: Manager, Entry: EnterReviseDraft},
		Row{From: states(Drafting), To: Applied, Who: Service, Requires: needs(PlanOnly), Entry: EnterApply},
		Row{From: states(Drafting), To: Debating, Who: Service, Entry: EnterReviseDebate},
		Row{From: states(Drafting, Debating), To: Proposed, Who: Service, Entry: EnterPropose},
		Row{From: states(Drafting, Debating), To: Drafting, Who: Manager, Entry: EnterReviseDraft},
		Row{From: states(Proposed), To: Drafting, Who: Owner, Entry: EnterReviseDraft},
		Row{From: states(Proposed), To: Applied, Who: Manager, Requires: needs(PlanOnly), Entry: EnterApply},
		Row{From: states(Proposed), To: Applied, Who: Owner, Entry: EnterApply},
		Row{From: states(Proposed), To: Rejected, Who: Manager, Requires: needs(PlanOnly)},
		Row{From: states(Proposed), To: Rejected, Who: Owner},
		Row{From: states(Drafting, Debating, Proposed), To: Withdrawn, Who: Manager, Entry: EnterWithdraw},
	)
	t.Terminal(Revision, Applied, Rejected, Withdrawn)

	t.Add(Rebase,
		Row{From: states(None), To: Rebasing, Who: Service, Entry: EnterRebase},
		Row{From: states(None), To: Rebasing, Who: Manager, Entry: EnterRebase},
		Row{From: states(Rebasing), To: Rebased, Who: Service, Entry: EnterRebased},
		Row{From: states(Rebasing), To: Conflicted, Who: Service, Entry: EnterResolve},
		Row{From: states(Conflicted), To: ReviewingRebase, Who: Service, Entry: EnterReviewRebase},
		Row{From: states(ReviewingRebase), To: Rebased, Who: Service, Entry: EnterRebased},
		Row{From: states(ReviewingRebase), To: Conflicted, Who: Service, Entry: EnterResolve},
		Row{From: states(ReviewingRebase), To: Rebased, Who: Owner, Entry: EnterRebased},
		Row{From: states(Conflicted, ReviewingRebase), To: Conflicted, Who: Manager, Entry: EnterResolve},
		Row{From: states(Conflicted), To: Conflicted, Who: Service, Entry: EnterResolve},
		Row{From: states(Rebasing), To: Rebasing, Who: Manager, Entry: EnterRebase},
		Row{From: states(Rebasing, Conflicted, ReviewingRebase), To: Skipped, Who: Manager, Entry: EnterSkipRebase},
	)
	t.Terminal(Rebase, Rebased, Skipped)
	t.Describe(Rebase, ReviewingRebase, Rebased, "Accept the resolution: move the branch to the resolved commit over the reviewer's findings")

	t.Add(Edge,
		Row{From: states(None), To: Waiting, Who: Service},
		Row{From: states(Waiting), To: Satisfied, Who: Service, Entry: EnterSatisfied},
		Row{From: states(Waiting), To: Dropped, Who: Manager, Entry: EnterSatisfied},
	)
	t.Terminal(Edge, Satisfied, Dropped)

	t.Add(Design,
		Row{From: states(None), To: Open, Who: Owner},
		Row{From: states(None), To: Proposed, Who: Service, Entry: EnterQueue},
		Row{From: states(Open), To: Ready, Who: Owner, Requires: needs(BriefNamed, HandInFits), Entry: EnterQueue},
		Row{From: states(Proposed), To: Ready, Who: Owner, Requires: needs(HandInFits)},
		Row{From: states(Open), To: Started, Who: Owner, Entry: EnterStart},
		Row{From: states(Ready), To: Started, Who: Owner, Requires: needs(BriefNamed), Entry: EnterStart},
		Row{From: states(Ready), To: Started, Who: Service, Requires: needs(BriefNamed), Entry: EnterStart},
		Row{From: states(Open, Proposed, Ready, Started), To: Gone, Who: Owner, Entry: EnterDelete},
		Row{From: states(Started), To: Gone, Who: Service, Entry: EnterDelete},
	)
	t.Terminal(Design, Gone)
	t.OwnerDriven(Design)

	toOwner := []Answerer{AnswerOwner}
	managed := []Answerer{AnswerManager, AnswerOwner}
	judged := []Answerer{AnswerJev, AnswerManager, AnswerOwner}
	owned := []Answerer{AnswerJev, AnswerOwner}

	t.Decide(
		DecisionSpec{Kind: StorageRepair, Subjects: []Kind{Project}, Chain: toOwner, Options: []Option{
			{Name: "retry", Label: "Retry upgrade", Needs: Owner, Effect: Effect{Run: RetryStorage}},
		}},
		DecisionSpec{Kind: Question, Subjects: []Kind{Workstream, Workgroup, Revision, Rebase}, Chain: []Answerer{AnswerArchitect, AnswerManager, AnswerOwner}, Options: []Option{
			{Name: "answer", Label: "Answer", Text: true, Effect: Effect{Run: RunAnswerAsker}},
		}},
		DecisionSpec{Kind: OwnerQuestion, Subjects: []Kind{Workstream, Workgroup}, Chain: toOwner, Survives: true, Options: []Option{
			{Name: "answer", Label: "Answer", Needs: Owner, Text: true, Effect: Effect{Run: RunAnswerAsker}},
		}},
		DecisionSpec{Kind: ShedOutcome, Subjects: []Kind{Workgroup}, Chain: managed, Options: []Option{
			{Name: "recommend", Label: "Recommend ratification", Effect: Effect{Open: Ratify}},
			{Name: "redraft", Label: "Redraft", Text: true, Effect: Effect{Run: RunRedraft}},
			{Name: "debate", Label: "Another round", Effect: Effect{Run: RunDebate}},
		}},
		DecisionSpec{Kind: Ratify, Subjects: []Kind{Workgroup}, Chain: owned, OwnerThreshold: true, Options: []Option{
			{Name: "ratify", Label: "Ratify", Needs: Owner, Effect: Effect{Run: RunRatify}},
			{Name: "redraft", Label: "Redraft", Text: true, Effect: Effect{Run: RunRedraft}},
			{Name: "debate", Label: "Another round", Effect: Effect{Run: RunDebate}},
		}},
		DecisionSpec{Kind: PlanRevision, Subjects: []Kind{Revision}, Chain: judged, Options: []Option{
			{Name: "approve", Label: "Approve", Effect: Effect{Move: Applied}},
			{Name: "reject", Label: "Reject", Effect: Effect{Move: Rejected}},
			{Name: "redraft", Label: "Redraft", Needs: Owner, Text: true, Optional: true, Effect: Effect{Move: Drafting}},
		}},
		DecisionSpec{Kind: IntentRevision, Subjects: []Kind{Revision}, Chain: judged, OwnerThreshold: true, Options: []Option{
			{Name: "approve", Label: "Approve", Needs: Owner, Effect: Effect{Move: Applied}},
			{Name: "reject", Label: "Reject", Needs: Owner, Effect: Effect{Move: Rejected}},
			{Name: "redraft", Label: "Redraft", Needs: Owner, Text: true, Optional: true, Effect: Effect{Move: Drafting}},
		}},
		DecisionSpec{Kind: WorkStuck, Subjects: []Kind{Workstream, Workgroup, Design, Revision, Rebase, Edge}, Chain: managed, Moves: true, Options: []Option{
			{Name: "retry", Label: "Retry", Effect: Effect{Run: RunRetry}},
		}},
		DecisionSpec{Kind: Stalled, Subjects: []Kind{Workstream, Revision, Rebase, Edge}, Chain: managed, Moves: true},
		DecisionSpec{Kind: FinalOutcome, Subjects: []Kind{Workstream}, Chain: judged, Options: []Option{
			{Name: "deliver", Label: "Deliver", Effect: Effect{Open: Deliver}},
			{Name: "revise", Label: "Revise the plan to add work", Text: true, Effect: Effect{Run: RunRevise}},
			{Name: "review", Label: t.MoveLabel(Workstream, Assembled, Assembled), Text: true, Effect: Effect{Move: Assembled}},
		}},
		DecisionSpec{Kind: Deliver, Subjects: []Kind{Workstream}, Chain: owned, OwnerThreshold: true, Options: []Option{
			{Name: "ready", Label: "Mark ready for review", Needs: Owner, Effect: Effect{Move: Delivered}},
			{Name: "land", Label: "Approve and land", Needs: Owner, Effect: Effect{Run: RunLand}},
			{Name: "revise", Label: "Revise the plan to add work", Text: true, Effect: Effect{Run: RunRevise}},
		}},
		DecisionSpec{Kind: ChecksMissing, Subjects: []Kind{Workstream}, Chain: managed, Options: []Option{
			{Name: "wait", Label: "Keep waiting", Effect: Effect{Run: RunKeepWaiting}},
			{Name: "rerun", Label: "Rerun the checks", Effect: Effect{Run: RunRerunChecks}},
			{Name: "continue", Label: "Continue without check results", Needs: Owner, Effect: Effect{Run: RunSkipChecks}},
		}},
		DecisionSpec{Kind: Budget, Subjects: []Kind{Workstream, Project}, Chain: toOwner, Survives: true, Holds: true, Options: []Option{
			{Name: "raise", Label: "Raise the budget", Needs: Owner, Text: true, Effect: Effect{Run: RunRaiseBudget}},
			{Name: "pause", Label: "Pause", Needs: Owner, Effect: Effect{Run: RunPause}},
			{Name: "abandon", Label: "Abandon", Needs: Owner, Effect: Effect{Move: Gone}},
		}},
		DecisionSpec{Kind: EdgeEnded, Subjects: []Kind{Edge}, Chain: judged, Options: []Option{
			{Name: "drop", Label: "Drop the dependency", Effect: Effect{Move: Dropped}},
			{Name: "wait", Label: "Keep waiting", Effect: Effect{Run: RunKeepWaiting}},
		}},
		DecisionSpec{Kind: QueueBlocked, Subjects: []Kind{Design}, Chain: toOwner, Options: []Option{
			{Name: "pause", Label: "Pause the factory", Needs: Owner, Effect: Effect{Run: RunPause}},
		}},
	)
	return t
}

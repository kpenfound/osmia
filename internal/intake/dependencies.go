package intake

import (
	"context"
	"github.com/kpenfound/osmia/internal/admission"
	"log/slog"
	"sync"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/bundle"
	"github.com/kpenfound/osmia/internal/charter"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/isolation"
	"github.com/kpenfound/osmia/internal/issues"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/kb"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/runtime"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
	"github.com/kpenfound/osmia/internal/workspace"
)

type Dependencies struct {
	// AcquireDesignSnapshots creates turn state before preparation. Repeated
	// acquisition of the same complete scope shares its live owner; released
	// identities cannot be acquired again.
	AcquireDesignSnapshots func(coreadapter.Scope) (DesignSnapshots, error)
	// LookupDesignSnapshots returns existing turn state for scoped consumers.
	// A missing or released turn is an error and never creates another owner.
	LookupDesignSnapshots func(coreadapter.Scope) (DesignSnapshots, error)
	// ReleaseDesignSnapshots idempotently closes the turn, cancels pending
	// fetches and discards its pins. Existing handles reject further calls.
	ReleaseDesignSnapshots func(coreadapter.Scope)
	EnqueuePlanning        func(context.Context, *trace.Repository, trace.TurnRequest) (trace.QueuedTurn, error)
	EnqueueAnswer          func(context.Context, *trace.Repository, trace.TurnRequest) (trace.QueuedTurn, error)
	EnqueueExecution       func(context.Context, *trace.Repository, trace.TurnRequest, ...admission.Evidence) (trace.QueuedTurn, error)
	EnqueueRuling          func(context.Context, *trace.Repository, trace.TurnRequest) (trace.QueuedTurn, error)
	EnqueueOwner           func(context.Context, *trace.Repository, trace.TurnRequest) (trace.QueuedTurn, error)
	BuildState             func(*trace.Repository, config.WorkstreamID) (BuildState, bool, error)
	MasonBundle            func(context.Context, *trace.Repository, config.WorkstreamID, string) (bundle.Mason, error)
	BlockMason             func(context.Context, *trace.Repository, config.WorkstreamID, string, string, string) error

	About                func(repository *trace.Repository) *config.Config
	ApprovalTrace        func(ctx context.Context, repo *trace.Repository, id config.WorkgroupID) (*trace.Repository, trace.Workgroup, error)
	ArchivedWorkstream   func(raw string) (runtime.Archive, bool)
	BaseEntry            func(repository *trace.Repository, w trace.WorkstreamStatus) (InboxEntry, bool, error)
	DiscoveryEntries     func(repository *trace.Repository, stream config.WorkstreamID) ([]InboxEntry, error)
	RecoveryEntries      func(repository *trace.Repository, w trace.WorkstreamStatus) ([]InboxEntry, error)
	ChangeHeld           func(repo *trace.Repository, stream config.WorkstreamID) (bool, error)
	ChangeRepositoryHeld func(repo *trace.Repository, stream config.WorkstreamID, op coreadapter.Operation) (bool, error)
	ManagerContext       func(ctx context.Context, provider bundle.Provider, repository *trace.Repository, closeRepository func(), project config.ProjectID, stream config.WorkstreamID) (string, error)
	ManagerOverride      func(cfg *config.Config) (string, coreadapter.Profile, error)
	// DesignerOverride reads the profile a design turn runs on: the designer
	// role's own, never the manager's.
	DesignerOverride  func(cfg *config.Config) (string, coreadapter.Profile, error)
	ManagerRepository func(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID) (target *trace.Repository, host config.WorkstreamID, bundleStream config.WorkstreamID, close func(), err error)
	// ManagerRepositoryForRead is ManagerRepository for reading the manager's
	// thread; it needs no live member to supply context.
	ManagerRepositoryForRead func(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID) (target *trace.Repository, host config.WorkstreamID, bundleStream config.WorkstreamID, close func(), err error)
	ContestedEntry           func(repository *trace.Repository, stream config.WorkstreamID, unit string) (InboxEntry, bool, error)
	// ContestedGate returns the gate of the contested unit's open card when Jev
	// may decide it, or nil. A card whose unit carries a binding Jev judgment
	// the service could not carry out returns that judgment instead.
	ContestedGate        func(repository *trace.Repository, stream config.WorkstreamID, unit string) (*Gate, *jev.Result, error)
	ContextFor           func(repo *trace.Repository) bundle.Provider
	ContinueStopped      func(ctx context.Context, repository *trace.Repository, cfg *config.Config, role string, q trace.QueuedTurn) (string, error)
	ContractGuardRefusal func(wt *trace.Repository, g trace.Workgroup, spec trace.ProjectSpec) (string, error)
	ConversationTrace    func(raw string) (config.ProjectID, config.WorkstreamID, *trace.Repository, *APIError)
	CrossRepoMemberRepos func(ctx context.Context, g trace.Workgroup) ([]trace.CrossRepoMember, error)
	Current              func() *config.Config
	DeliveryDocuments    func(repository *trace.Repository, stream config.WorkstreamID) (trace.Document, trace.Document, *DeliveryApproval, error)
	DeliveryEntry        func(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID) (InboxEntry, bool, error)
	// DeliveryRouteGate returns the gate of the assembled workstream's delivery
	// when Jev may decide how it is delivered, or nil.
	DeliveryRouteGate        func(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID) (*Gate, error)
	DriftEntry               func(repository *trace.Repository, w trace.WorkstreamStatus) (InboxEntry, bool, error)
	Effective                func() (runtime.State, []runtime.Diagnostic)
	FactoryContext           func(r *trace.Repository, scope coreadapter.Scope) coreadapter.Tool
	ChecksChoiceEntry        func(repository *trace.Repository, w trace.WorkstreamStatus) (InboxEntry, bool, error)
	FinalChecksEntry         func(repository *trace.Repository, w trace.WorkstreamStatus) (InboxEntry, bool, error)
	FinalRoundsWithBlocking  func(repository *trace.Repository, stream config.WorkstreamID) (int, error)
	FirstLiveWorkgroupMember func(g trace.Workgroup) (config.WorkstreamID, error)
	GroupApprovalLock        func(id config.WorkgroupID) *sync.Mutex
	Held                     func(repository *trace.Repository, stream config.WorkstreamID) error
	InspectCode              func(cfg *config.Config, repo *trace.Repository, scope coreadapter.Scope, now func() time.Time) coreadapter.Tool
	LatestFinalReport        func(repository *trace.Repository, stream config.WorkstreamID) (FinalReport, bool, error)
	LoadCharter              func(ctx context.Context, id config.ProjectID) (trace.Document, charter.Charter, error)
	Log                      func() *slog.Logger
	MemberArchives           func() []runtime.Archive
	MemoryTurns              func(turns *isolation.Turns, cfg *config.Config, repo *trace.Repository) *isolation.Turns
	NewWorkspaces            func(ctx context.Context, cfg *config.Config) (WorkspacesStatus, error)
	Now                      func() time.Time
	Pausing                  func(project config.ProjectID, stream config.WorkstreamID) (runtime.Pause, bool)
	PrepareGroupApproval     func(ctx context.Context, Decision trace.GroupApproval) error
	ProjectFor               func(id config.ProjectID) (config.ProjectID, *APIError)
	PublicationEntry         func(repository *trace.Repository, w trace.WorkstreamStatus) (InboxEntry, bool, error)
	RefreshRuntime           func() error
	// Reseeder returns the project's entity map re-seeder, or nil when it has none.
	Reseeder              func(repo *trace.Repository) *kb.Reseeder
	RemoteFileTool        func(r *trace.Repository, scope coreadapter.Scope, now func() time.Time) coreadapter.Tool
	Repository            func(id config.ProjectID) (*trace.Repository, error)
	NotifyCreationRefusal func(context.Context, *trace.Repository, trace.TurnRequest) error
	ProjectCreation       ProjectCreation
	ResolveBase           func(ctx context.Context, cfg *config.Config, repo *trace.Repository, stream config.WorkstreamID, g workspace.Provider) (seal.Base, error)
	ResumeGroupApproval   func(ctx context.Context, repo *trace.Repository, stream config.WorkstreamID, id config.WorkgroupID, asked shed.Pin, projectSpecRevision int) (RatifyResponse, bool, *APIError)
	RoleExecution         func(cfg *config.Config, role string) (coreadapter.Profile, coreadapter.ExecutionSettings, error)
	RuntimeOf             func(id config.ProjectID) (*config.Config, *Project)
	Runtimes              func() (*config.Config, []*Project)
	Step                  func(name string) error
	Stoppable             func(ctx context.Context, project config.ProjectID, stream config.WorkstreamID) (context.Context, func())
	StoreGeneration       func() uint64
	ThreadRunner          func(cfg *config.Config, store *trace.Repository, turns coreadapter.Turns, now func() time.Time) thread.Runner
	WorkgroupFullyRetired func(ctx context.Context, g trace.Workgroup) (bool, error)
	Store                 func() *runtime.Store
	HandInMu              *sync.Mutex
	Jev                   *jev.Judge
	TrackTurn             func(config.WorkstreamID, context.CancelFunc) func()
	Options               Execution
	// Router applies the workstream's gate decisions as pinned moves, routes
	// the exits Jev judges and routes the manager's decision on a
	// committee objection. A pass hands its exits to the router's worker.
	Router router.Port

	// DeliveryGate returns the gate of the workstream's open delivery card e,
	// which Jev decides at the owner threshold, or nil.
	DeliveryGate func(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, e InboxEntry) (*Gate, error)
	// CancellationGates returns the gates of the cancellations presented in the
	// workstream's conversation, which Jev decides at the owner threshold.
	CancellationGates func(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID) ([]Gate, error)
}

// ProjectCreation is the service's project creation as a design start uses
// it. GitHub and git work stay in the service; a start only reserves an
// identity, asks for the checks, runs the creation step under that identity
// and reads where it stands.
type ProjectCreation struct {
	// Check refuses, writing nothing, a creation that could not start.
	Check func(ctx context.Context, req api.ProjectCreateRequest) *APIError
	// Reserve returns a creation identity without recording anything.
	Reserve func() (config.ProjectID, error)
	// State reports where the creation under an identity stands.
	State func(id config.ProjectID) (api.ProjectCreationState, *APIError)
	// Create runs the creation under req.ID, or finishes the one begun.
	Create func(ctx context.Context, req api.ProjectCreateRequest) (api.ProjectResponse, *APIError)
	// Stuck reports the creation that waits for the owner, if any.
	Stuck func() (state api.ProjectCreationState, at time.Time, stuck bool, err error)
}

type Execution struct {
	Architect *Architect
	Committee *Committee
	Issues    issues.Client
	Controls  *Controls
}

type Controller struct{ Dependencies }

func New(deps Dependencies) *Controller { return &Controller{Dependencies: deps} }

type Controls struct{ Load func() *Controller }
type Project struct {
	ID         config.ProjectID
	Repository *trace.Repository
}
type BuildState struct {
	States map[string]trace.WorkflowState
	Plan   plan.Plan
}

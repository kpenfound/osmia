package service

import (
	"net/http"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/kitchen/attention"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	kgithub "github.com/kpenfound/osmia/internal/kitchen/github"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	"github.com/kpenfound/osmia/internal/kitchen/retention"
	"github.com/kpenfound/osmia/internal/kitchen/retry"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/trace"
)

// Route describes one endpoint of the local API for its OpenAPI description.
// Path is an OpenAPI path template such as /v1/status/{workstream}. Request
// and Response hold zero values of the JSON body types; Request is nil for an
// endpoint that reads no body. Status is the success status, 200 when zero.
// Stream marks the text/event-stream endpoint, whose Response is one event.
// RequestType and ResponseType name the media type of a body that is not JSON.
type Route struct {
	Method   string
	Path     string
	Summary  string
	Request  any
	Response any
	Status   int
	Stream   bool
	Binary   bool

	RequestType  string
	ResponseType string
}

// Routes lists every endpoint Service.handle serves under api.Prefix.
var Routes = []Route{

	{Method: http.MethodGet, Path: api.Prefix + "/kitchens/orders/{id}/attention", Summary: "Read unread responses and durable alert history independently of delivery and Activity", Response: attention.View{}},
	{Method: http.MethodPost, Path: api.Prefix + "/kitchens/orders/{id}/read", Summary: "Acknowledge only named chef responses and observed turn ends; older unread gaps remain", Request: attention.Read{}, Response: attention.View{}},
	{Method: http.MethodPut, Path: api.Prefix + "/kitchens/orders/{id}/mute", Summary: "Mute future order alerts without acknowledging or removing conversation and repair history", Request: attention.Mute{}, Response: attention.View{}},
	{Method: http.MethodGet, Path: api.Prefix + "/kitchens/{id}/subscriptions", Summary: "Read optional kitchen webhook and PR event subscriptions, both off by default", Response: attention.Subscription{}},
	{Method: http.MethodPut, Path: api.Prefix + "/kitchens/{id}/subscriptions", Summary: "Select future webhook and PR alerts without replaying history through the existing configured channel", Request: attention.Subscription{}, Response: attention.Subscription{}},
	{Method: http.MethodGet, Path: api.Prefix + "/kitchens/orders/{id}/retention", Summary: "Read final-turn retention timing, protected cleanup permission, repair and local loss limits", Response: retention.Status{}},
	{Method: http.MethodPost, Path: api.Prefix + "/kitchens/orders/{id}/retention", Summary: "Dismiss a no-PR order, request cleanup repair or explicitly permit discard of inspected unpublished work", Request: retention.Change{}, Response: retention.Status{}},
	{Method: http.MethodPost, Path: api.Prefix + "/kitchens/orders/{id}/follow-up", Summary: "Explicitly create a linked new order after removal or irrecoverable local loss; unpublished work and native sessions cannot be recovered", Request: retention.FollowUp{}, Response: state.Order{}},
	{Method: http.MethodGet, Path: api.Prefix + "/kitchens/orders/{id}/retry", Summary: "Read durable provider reset evidence, bounded retry counter, next eligible time and owner hold", Response: retry.Status{}},
	{Method: http.MethodPost, Path: api.Prefix + "/kitchens/orders/{id}/retry", Summary: "Wait, cancel automatic retries, request one retry now or restart the six bounded waits; every attempt requires current admission and recovery", Request: retry.Change{}, Response: retry.Status{}},
	{Method: http.MethodGet, Path: api.Prefix + "/kitchens/orders/{id}/pulls", Summary: "Read PR identity, association provenance, uncertainty, current head evidence and resolution facts", Response: kgithub.View{}},
	{Method: http.MethodPost, Path: api.Prefix + "/kitchens/orders/{id}/pulls", Summary: "Explicitly attach, correct or detach a kitchen PR; only the owner resolves remote PRs", Request: kgithub.Change{}, Response: kgithub.View{}},
	{Method: http.MethodPost, Path: api.Prefix + "/kitchens/orders/{id}/pulls/poll", Summary: "Discover suggestions and observe CI, conflicts, reviews and resolution through shared network capacity", Response: kgithub.View{}},
	{Method: http.MethodPost, Path: api.Prefix + "/kitchens/orders/{id}/pulls/forward", Summary: "Explicitly forward visible PR news to the continuing chef through durable ordinary delivery", Request: kgithub.Forward{}, Response: kgithub.View{}},
	{Method: http.MethodGet, Path: api.Prefix + "/kitchens/{id}/controls", Summary: "Read independent kitchen capacity, pauses, active reservations, cost coverage and pending stop evidence", Response: control.KitchenStatus{}},
	{Method: http.MethodPut, Path: api.Prefix + "/kitchens/{id}/controls", Summary: "Adjust active-order capacity or soft/hard pause; reducing capacity does not evict active chefs", Request: control.SettingsChange{}, Response: control.KitchenStatus{}},
	{Method: http.MethodGet, Path: api.Prefix + "/kitchens/orders/{id}/controls", Summary: "Read order interruption, optional cap, retry eligibility, spend provenance and requested versus confirmed stops", Response: control.OrderStatus{}},
	{Method: http.MethodPost, Path: api.Prefix + "/kitchens/orders/{id}/controls", Summary: "Interrupt resumably, clear owner interruption or set an optional cap; caps are off by default and cannot enforce an exact dollar ceiling", Request: control.OrderChange{}, Response: control.OrderStatus{}},
	{Method: http.MethodGet, Path: api.Prefix + "/kitchens/budget", Summary: "Read shared daily spend with local-day boundary, kitchen cost sources and unknown or approximate helper coverage; active work can exceed the limit", Response: api.KitchenBudgetStatus{}},
	{Method: http.MethodPost, Path: api.Prefix + "/clients/{lease}/kitchen/admit", Summary: "Tailnet listener only: reserve an invocation under current capacity, preparation, auth, pause, budget, cap, retry and uncertainty holds; duplicate invocations require reconciliation", Request: control.AdmissionRequest{}, Response: control.Admission{}},
	{Method: http.MethodPost, Path: api.Prefix + "/clients/{lease}/kitchen/reconcile", Summary: "Tailnet listener only: reconcile retained invocation, process and side-effect evidence before admitting new work", Request: control.Reconciliation{}, Response: api.MutationResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/kitchens/orders/{id}/delivery", Summary: "Read accepted, locally received, submitted and uncertain deliveries with their evidence times and safe replacement offers", Response: recovery.Status{}},
	{Method: http.MethodPost, Path: api.Prefix + "/kitchens/orders/{id}/messages", Summary: "Accept an ordinary owner message or wake durably, including while the kitchen is busy or offline", Request: recovery.Input{}, Response: recovery.Result{}},
	{Method: http.MethodPost, Path: api.Prefix + "/kitchens/orders/{id}/recovery", Summary: "Explicitly resend uncertain input as a new delivery or choose an offered labelled replacement retaining original conversation provenance", Request: recovery.Choice{}, Response: recovery.Result{}},
	{Method: http.MethodPost, Path: api.Prefix + "/clients/{lease}/kitchen/outcome", Summary: "Tailnet listener only: retain backend submission evidence for the admitted invocation without assuming cessation", Request: control.Outcome{}, Response: api.MutationResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/kitchens/{id}/orders", Summary: "List retained kitchen orders with pinned requests and timestamped observations independently of connectivity", Response: api.KitchenOrdersResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/kitchens/connections", Summary: "List durable kitchen contact, capability, capacity, execution inventory and receipt observations independently of worker leases; stale contact never confirms a stop", Response: transport.ConnectionsResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/clients/{lease}/kitchen/cleanup", Summary: "Tailnet listener only: full-duplex protected cleanup; server interlock spans local removal and its acknowledgement, with lost acknowledgement requiring repair", Request: retention.CleanupRequest{}, Response: retention.CleanupFrame{}},
	{Method: http.MethodPost, Path: api.Prefix + "/clients/{lease}/kitchen/sync", Summary: "Tailnet listener only: persist kitchen inventory, local receipts and buffered observations; enumerate local state before further dispatch; acknowledgements never establish CLI execution or stopped processes", Request: transport.SyncRequest{}, Response: transport.SyncResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/images/{workstream}/{image}", Summary: "Read a live PNG or JPEG attachment with nosniff", Response: "", Binary: true},
	{Method: http.MethodGet, Path: api.Prefix + "/git/{project}/info/refs", Summary: "Tailnet listener only: advertise a registered project's clone for git fetch and clone over smart HTTP (query service=git-upload-pack); service=git-receive-pack is refused", Response: "", ResponseType: api.GitAdvertisementType},
	{Method: http.MethodPost, Path: api.Prefix + "/git/{project}/git-upload-pack", Summary: "Tailnet listener only: serve a git fetch or clone of a registered project's clone, including any commit it holds that no branch points at; the request is not JSON, it carries Content-Type " + api.GitUploadPackRequestType, Response: "", RequestType: api.GitUploadPackRequestType, ResponseType: api.GitUploadPackResultType},
	{Method: http.MethodPost, Path: api.Prefix + "/git/{project}/git-receive-pack", Summary: "Always refused as forbidden: the git route is read-only and takes no push", Response: api.ErrorResponse{}, Status: http.StatusForbidden},
	{Method: http.MethodGet, Path: api.Prefix + "/turns/{turn}/view", Summary: "Tailnet listener only: download the archive of a turn's view built from trace documents; the request carries the turn's bearer token", Response: "", ResponseType: api.ViewArchiveType},
	{Method: http.MethodPut, Path: api.Prefix + "/turns/{turn}/view", Summary: "Tailnet listener only: upload a turn's finished view as an archive, which is unpacked into a staging directory and handed to the turn; refused when any entry escapes the view root. The request is not JSON, it carries Content-Type " + api.ViewArchiveType + " and the turn's bearer token. The answer is accepted, already_recorded or superseded", Response: api.ViewUploadResponse{}, RequestType: api.ViewArchiveType},
	{Method: http.MethodPost, Path: api.Prefix + "/turns/{turn}/mcp", Summary: "Tailnet listener only: relay a remote turn's MCP request (a client's local listener forwards each tool call its sandbox makes) to the turn's own MCP endpoint on the service, which handles and audits it. Only a request that carries the turn's bearer token is relayed; any other is refused. Paths below /mcp are relayed as they are", Response: "", RequestType: "application/json", ResponseType: "application/json"},
	{Method: http.MethodGet, Path: api.Prefix + "/turns/{turn}/mcp", Summary: "Tailnet listener only: relay a remote turn's MCP event stream to the turn's own MCP endpoint, for the turn's bearer token alone", Response: "", ResponseType: "text/event-stream"},
	{Method: http.MethodDelete, Path: api.Prefix + "/turns/{turn}/mcp", Summary: "Tailnet listener only: relay the end of a remote turn's MCP session to the turn's own MCP endpoint, for the turn's bearer token alone", Response: "", ResponseType: "application/json"},
	{Method: http.MethodPost, Path: api.Prefix + "/clients/connect", Summary: "Tailnet listener only: connect an osmia client by tailnet node in worker (default) or kitchen mode. Workers receive a lease and profile handout and reattach running turns; kitchens persist their local inventory and capabilities and receive a session independent of worker slots, with dispatch held for reconciliation. Protocol versions must match", Request: api.ClientConnectRequest{}, Response: api.ClientConnectResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/clients/{lease}/heartbeat", Summary: "Tailnet listener only: keep a client's lease alive and report each running turn's progress; the lease ends about 2 minutes after the server last hears from the client", Request: api.HeartbeatRequest{}, Response: api.HeartbeatResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/clients/{lease}/capabilities", Summary: "Tailnet listener only: report which profiles of the handout the client can and cannot run, with the fix for each missing item", Request: api.CapabilityReport{}, Response: api.CapabilityResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/clients/{lease}/drain", Summary: "Tailnet listener only: mark the client draining, so it is offered no new turns and keeps its lease while its running turns finish", Request: api.DrainRequest{}, Response: api.DrainResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/clients/{lease}/leave", Summary: "Tailnet listener only: end the client's lease at once", Request: api.LeaveRequest{}, Response: api.LeaveResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/clients/{lease}/poll", Summary: "Tailnet listener only: long-poll for messages from the server (profile handouts, turn offers, cancels and requests to carry out a view or skill operation), acknowledging those already handled; answers with none when the wait ends first", Request: api.PollRequest{}, Response: api.PollResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/clients/{lease}/turns/{turn}/claim", Summary: "Tailnet listener only: take or decline an offered turn, or refresh service admission after preparation using its opaque task reference and current token; only taken permits invocation, and an admission disposition settles an unstarted turn", Request: api.ClaimRequest{}, Response: api.ClaimResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/clients/{lease}/turns/{turn}/result", Summary: "Tailnet listener only: return a turn's result with the session files the server reads after it; the answer is definitive: accepted, already_recorded or superseded", Request: api.TurnResult{}, Response: api.TurnResultResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/clients/{lease}/requests/{request}/reply", Summary: "Tailnet listener only: reply to a request the server made on the client's own connection to carry out a view or skill operation", Request: api.ServerReply{}, Response: api.ServerReplyResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/engine/status", Summary: "Report Dagger engine mode, reachability, versions and cache size", Response: api.EngineStatus{}},
	{Method: http.MethodPost, Path: api.Prefix + "/engine/restart", Summary: "Restart the managed Dagger engine when no checks or Dagger turns are active", Response: api.MutationResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/engine/prune", Summary: "Prune the managed Dagger engine cache when idle", Response: api.MutationResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/health", Summary: "Report API availability, backend readiness, API version and build identity", Response: api.HealthResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/activity", Summary: "List the backend operations the activity record holds", Response: api.ActivityResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/stop", Summary: "Stop the service; refused on the web and tailnet listeners", Response: api.StopResponse{}, Status: http.StatusAccepted},
	{Method: http.MethodPost, Path: api.Prefix + "/transcribe", Summary: "Transcribe one recorded audio clip, sent base64-encoded with its MIME type, through the configured Whisper server; refused when [transcribe] url is empty or the clip is too large", Request: api.TranscribeRequest{}, Response: api.TranscribeResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/events", Summary: "Follow the event stream", Response: api.Event{}, Stream: true},

	{Method: http.MethodGet, Path: api.Prefix + "/config", Summary: "Show the loaded configuration, its disk drift and diagnostics", Response: api.ConfigResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/reload", Summary: "Reload the top-level configuration file; project settings and the project registry are not reloaded", Response: api.ReloadResponse{}},
	{Method: http.MethodPut, Path: api.Prefix + "/config/root", Summary: "Always refused with restart_required: the root changes only on restart", Response: api.ErrorResponse{}, Status: http.StatusConflict},
	{Method: http.MethodPut, Path: api.Prefix + "/config/listen", Summary: "Always refused with restart_required: listeners change only on restart", Response: api.ErrorResponse{}, Status: http.StatusConflict},

	{Method: http.MethodGet, Path: api.Prefix + "/runtime", Summary: "Show pauses, priorities, profiles and provider limits in effect", Response: api.RuntimeResponse{}},
	{Method: http.MethodPut, Path: api.Prefix + "/runtime/pause", Summary: "Pause the factory, a project, a workstream or a role", Request: api.PauseRequest{}, Response: api.MutationResponse{}},
	{Method: http.MethodDelete, Path: api.Prefix + "/runtime/pause", Summary: "Resume a paused target", Request: api.ClearPauseRequest{}, Response: api.MutationResponse{}},
	{Method: http.MethodPut, Path: api.Prefix + "/runtime/priority", Summary: "Set a project's workstream priority order", Request: api.PriorityRequest{}, Response: api.MutationResponse{}},
	{Method: http.MethodDelete, Path: api.Prefix + "/runtime/priority", Summary: "Clear a project's priority order", Request: api.ClearPriorityRequest{}, Response: api.MutationResponse{}},
	{Method: http.MethodPut, Path: api.Prefix + "/runtime/profile", Summary: "Override a role's profile", Request: api.ProfileRequest{}, Response: api.MutationResponse{}},
	{Method: http.MethodDelete, Path: api.Prefix + "/runtime/profile", Summary: "Restore a role's configured profile", Request: api.ClearProfileRequest{}, Response: api.MutationResponse{}},
	{Method: http.MethodDelete, Path: api.Prefix + "/runtime/provider-limit", Summary: "Clear a provider usage limit", Request: api.ClearProviderLimitRequest{}, Response: api.MutationResponse{}},

	{Method: http.MethodPost, Path: api.Prefix + "/projects", Summary: "Register a project", Request: api.ProjectAddRequest{}, Response: api.ProjectResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/projects/create", Summary: "Create a project: create its GitHub repository under projects.repo_owner, clone it into projects.clone_dir, make main its default branch and register it. Repeating a request with the same id finishes the same creation; a request with only the id finishes a creation already planned under it. Refused, before anything is recorded or created, when creation is off, GITHUB_TOKEN is missing or is for another account, the repository name is taken or the clone path exists", Request: api.ProjectCreateRequest{}, Response: api.ProjectResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/projects/create/identity", Summary: "Reserve a project creation identity, the ID the created project will have, to record before the create request is sent", Response: api.ProjectCreationIdentity{}},
	{Method: http.MethodGet, Path: api.Prefix + "/projects/create/{id}", Summary: "Report where the creation under an identity stands: not started, pending with the step reached and why it is stuck, or complete with the registered project", Response: api.ProjectCreationState{}},
	{Method: http.MethodDelete, Path: api.Prefix + "/projects", Summary: "Remove a project from active work", Request: api.ProjectRemoveRequest{}, Response: api.ProjectResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/projects/rebase", Summary: "Ask for a drift rebase of a project's workstreams", Request: api.ProjectRebaseRequest{}, Response: api.ProjectRebaseResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/projects/memory/{project}", Summary: "Export a project's Hearsay setup", Response: api.MemorySetup{}},
	{Method: http.MethodGet, Path: api.Prefix + "/projects/config/{project}", Summary: "Read a project's stored settings: every setting's stored value, whether it is a default, the value in effect and the pin that names the stored revision", Response: api.ProjectConfigResponse{}},
	{Method: http.MethodPut, Path: api.Prefix + "/projects/config/{project}", Summary: "Save changes to a project's stored settings as a new revision, pinned to the revision that was read; refused as a conflict when the stored revision changed, and reported as saved_not_applied when the revision was recorded but could not be applied", Request: api.ProjectConfigEdit{}, Response: api.ProjectConfigSaveResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/projects/charter/{project}", Summary: "Read a project's charter", Response: trace.Document{}},
	{Method: http.MethodPut, Path: api.Prefix + "/projects/charter/{project}", Summary: "Save a project's charter", Request: api.CharterEdit{}, Response: trace.Document{}},

	{Method: http.MethodPost, Path: api.Prefix + "/sessions", Summary: "Open a session", Request: api.SessionOpenRequest{}, Response: api.SessionResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/sessions", Summary: "List sessions, optionally filtered by project", Response: api.SessionsResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/sessions/{workstream}", Summary: "Show one session", Response: api.SessionResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/sessions/{workstream}/message", Summary: "Send a message to a session's agent; refused as busy while a turn is running", Request: api.SessionMessageRequest{}, Response: api.ConversationEntry{}},
	{Method: http.MethodPost, Path: api.Prefix + "/sessions/{workstream}/stop", Summary: "Stop a session's running turn, keeping its worktree changes", Response: api.SessionResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/sessions/{workstream}/changes", Summary: "Read a session's uncommitted worktree changes and its branch's commits since its base", Response: api.SessionChangesResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/sessions/{workstream}/commit", Summary: "Commit every current worktree change onto the session branch under the owner's message", Request: api.SessionCommitRequest{}, Response: api.SessionCommitResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/sessions/{workstream}/check", Summary: "Check the session head commit: smart under JEV, full otherwise; refused while a check is already running", Response: api.SessionCheckRun{}},
	{Method: http.MethodPost, Path: api.Prefix + "/sessions/{workstream}/push", Summary: "Push the session branch to the project's remote; refused when the remote branch has commits not on it", Response: api.SessionPushResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/sessions/{workstream}/end", Summary: "End a session, releasing its worktree and stored model-session state", Response: api.SessionResponse{}},

	{Method: http.MethodPost, Path: api.Prefix + "/sessions/{workstream}/destroy", Summary: "Permanently destroy an exploratory session and its local branch; refused while busy", Response: api.SessionDestroyResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/design/{workstream}/destroy", Summary: "Permanently destroy a design session; refused while busy; accepted kitchen orders and separate workgroups remain", Response: api.SessionDestroyResponse{}},

	{Method: http.MethodPost, Path: api.Prefix + "/design", Summary: "Open a design session in a project", Request: api.DesignOpenRequest{}, Response: api.DesignResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/kitchens/orders", Summary: "Submit direct text and ordered registry projects with a durable retry identity; optionally create a kitchen-only repository", Request: api.KitchenOrderRequest{}, Response: api.KitchenOrderResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/kitchens/orders/{id}", Summary: "Read a kitchen order and its independently retained conversation and observations", Response: state.OrderView{}},
	{Method: http.MethodPost, Path: api.Prefix + "/design/{workstream}/kitchen", Summary: "Pin a reviewed brief revision for a kitchen without its design transcript; retries recover the accepted submission", Request: api.DesignKitchenRequest{}, Response: api.KitchenOrderResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/design/{workstream}/both", Summary: "Pin independent workgroup and kitchen attempts for owner-owned existing repositories with owner review before landing", Request: api.DesignKitchenRequest{}, Response: api.ComparisonResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/comparisons/{id}", Summary: "Read independently observed comparison evidence and explicit owner preference or synthesis", Response: api.ComparisonResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/comparisons", Summary: "List retained comparison pins, including interrupted attempts independently of design sessions", Response: api.ComparisonsResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/comparisons/{id}/retry", Summary: "Recover independently retryable starts from their retained shared pin", Response: api.ComparisonResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/comparisons/{id}/decision", Summary: "Record owner preference and reason or synthesis instructions without selecting or closing pull requests", Request: api.ComparisonDecisionRequest{}, Response: api.ComparisonResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/comparisons/{id}/synthesis", Summary: "Explicitly accept saved owner synthesis instructions in the chosen attempt's conversation, recovering retries without forwarding answers", Request: api.ComparisonSynthesisRequest{}, Response: api.ComparisonResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/design", Summary: "List design sessions, optionally filtered by project", Response: api.DesignsResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/design/{workstream}", Summary: "Show one design session", Response: api.DesignResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/design/{workstream}/conversation", Summary: "List a design session's conversation with its agent", Response: api.ConversationResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/design/{workstream}/message", Summary: "Send a message to a design session's agent; refused as busy while a turn is running", Request: api.DesignMessageRequest{}, Response: api.ConversationEntry{}},
	{Method: http.MethodPost, Path: api.Prefix + "/design/{workstream}/projects", Summary: "Choose projects for an unselected handed design start held after an upgrade", Request: api.ProjectSelectionRequest{}, Response: api.DesignStartResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/design/{workstream}/start", Summary: "Start a workgroup from a design session's drafted brief; the manager opens a new thread from the brief and the design transcript", Request: api.DesignStartRequest{}, Response: api.DesignStartResponse{}},

	{Method: http.MethodPost, Path: api.Prefix + "/handin", Summary: "Hand in work to one project or an ordered list of projects", Request: api.HandInRequest{}, Response: api.HandInResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/status", Summary: "List workstreams with capacity, usage and diagnostics", Response: api.StatusResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/status/{workstream}", Summary: "Show one workstream", Response: api.WorkstreamStatus{}},
	{Method: http.MethodGet, Path: api.Prefix + "/climb/{workstream}/attempts", Summary: "Read a Hill Climb workstream's attempt log: every recorded attempt in order, with its parent, hypothesis, scores, outcome, diff summary and measurement output; refused for a workstream of another kind", Response: ClimbAttemptsResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/climb/{workstream}/progress", Summary: "Read a Hill Climb workstream's progress: goal and metric, baseline and best, target, noise band, budget meters, the attempt in flight, the chart points and the one-line summary; refused for a workstream of another kind", Response: ClimbProgressResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/abandon/{workstream}", Summary: "Abandon an undelivered workstream", Request: api.AbandonRequest{}, Response: api.AbandonResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/rebase/{workstream}", Summary: "Ask for a drift rebase of one workstream", Response: api.WorkstreamRebaseResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/archive/{workstream}", Summary: "Permanently archive a terminal workstream, deleting its trace and retaining its title", Response: api.ArchiveResponse{}},
	{Method: http.MethodDelete, Path: api.Prefix + "/archive/{workstream}", Summary: "Refuse restoration of a permanently archived workstream", Response: api.ArchiveResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/base/{workstream}", Summary: "Show a workstream's base", Response: trace.WorkstreamBase{}},
	{Method: http.MethodPut, Path: api.Prefix + "/base/{workstream}", Summary: "Set a workstream's base before ratification", Request: api.BaseEdit{}, Response: trace.WorkstreamBase{}},
	{Method: http.MethodPost, Path: api.Prefix + "/base/{workstream}/upstream", Summary: "Move a workstream parked on its abandoned base onto upstream", Request: api.BaseUpstreamRequest{}, Response: api.BaseUpstreamResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/documents/{workstream}", Summary: "Read a workstream's handed document, spec and plan", Response: map[string]trace.Document{}},
	{Method: http.MethodPut, Path: api.Prefix + "/documents/{workstream}", Summary: "Save edits to a workstream's spec and plan", Request: api.DraftEdit{}, Response: map[string]trace.Document{}},

	{Method: http.MethodGet, Path: api.Prefix + "/conversation/{workstream}", Summary: "List a workstream's conversation with the manager", Response: api.ConversationResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/conversation/{workstream}", Summary: "Send a message to a workstream's manager", Request: api.SendRequest{}, Response: api.ConversationEntry{}},
	{Method: http.MethodGet, Path: api.Prefix + "/feed/{workstream}", Summary: "List member sessions, state changes, unit, final and session checks and final reviews; shared manager entries and turns are included only for single-member workgroups", Response: api.FeedResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/workgroups/{id}/feed", Summary: "List shared manager conversation, statuses, actions and member summaries for a single-member or multi-member workgroup", Response: api.WorkgroupFeedResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/workgroups/{id}/conversation", Summary: "Durably enqueue an owner message to a single-member or multi-member workgroup without a member-address note", Request: api.SendRequest{}, Response: api.ConversationEntry{}},
	{Method: http.MethodGet, Path: api.Prefix + "/inbox", Summary: "List open owner decisions", Response: api.InboxResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/inbox/{number}", Summary: "Answer an inbox entry", Request: api.AnswerRequest{}, Response: api.AnswerResponse{}},

	{Method: http.MethodPost, Path: api.Prefix + "/shed/object/{workstream}", Summary: "Add an owner objection to the current debate round", Request: api.ShedObjectRequest{}, Response: api.ShedResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/shed/rule/{workstream}", Summary: "Sustain or dismiss an objection", Request: api.ShedRuleRequest{}, Response: api.ShedResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/shed/skip/{workstream}", Summary: "Skip debate and go to ratification", Response: api.ShedResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/shed/overrule/{workstream}", Summary: "Overrule an objection", Request: api.ShedOverruleRequest{}, Response: api.ShedResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/shed/more/{workstream}", Summary: "Ask for more debate rounds", Request: api.ShedMoreRequest{}, Response: api.ShedResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/shed/redraft/{workstream}", Summary: "Ask the architect for a redraft", Request: api.ShedRedraftRequest{}, Response: api.ShedResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/packet/{workstream}", Summary: "Show the ratification packet", Response: api.PacketResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/ratify/{workstream}", Summary: "Ratify the spec and plan", Request: api.RatifyRequest{}, Response: api.RatifyResponse{}},

	{Method: http.MethodPost, Path: api.Prefix + "/contested/{workstream}/{unit}", Summary: "Direct a contested unit", Request: api.ContestedRulingRequest{}, Response: api.ContestedRulingResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/move/{workstream}", Summary: "Move a workstream to another feature state", Request: api.WorkstreamMoveRequest{}, Response: api.WorkstreamMoveResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/move/{workstream}/{unit}", Summary: "Move a unit to another state", Request: api.UnitMoveRequest{}, Response: api.UnitMoveResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/amendment/{workstream}/{amendment}", Summary: "Show an amendment", Response: api.AmendmentResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/amendment/{workstream}/{amendment}", Summary: "Decide an amendment", Request: api.AmendmentDecisionRequest{}, Response: api.AmendmentResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/charter", Summary: "List charter proposals", Response: api.CharterProposalsResponse{}},
	{Method: http.MethodGet, Path: api.Prefix + "/charter/{workstream}/{question}", Summary: "Show a charter proposal", Response: api.CharterProposalView{}},
	{Method: http.MethodPost, Path: api.Prefix + "/charter/{workstream}/{question}", Summary: "Ratify or decline a charter proposal", Request: api.CharterDecisionRequest{}, Response: api.CharterProposalView{}},

	{Method: http.MethodGet, Path: api.Prefix + "/delivery/{workstream}", Summary: "Show the final report and the drafted pull request title and body", Response: api.DeliveryPresentation{}},
	{Method: http.MethodPost, Path: api.Prefix + "/delivery/{workstream}", Summary: "Approve delivery", Request: api.DeliveryDecision{}, Response: api.DeliveryApproval{}},
	{Method: http.MethodPost, Path: api.Prefix + "/delivery/{workstream}/land", Summary: "Approve and land: record the owner's approval and land an assembled workstream of a project whose delivery is \"jev\" by a fast-forward of its base branch to the pushed commit, through the same service entry point as a confident Jev delivery-route pick; it works with Jev unconfigured, and a held move, a refused push (the draft is marked ready, with no further card) and an unknown push outcome are reported in the response and settled without another card; refused as a conflict, with nothing pushed, for a project that delivers by pull request, a stale presentation, unaccepted blocking findings, checks that did not pass on the pushed commit, or a dependency still waiting to merge", Request: api.DeliveryLandDecision{}, Response: api.DeliveryLandResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/checks-choice/{workstream}", Summary: "Answer the question whether a push's final review keeps waiting for check results or continues without them; refused as a conflict when the push it concerns is superseded", Request: api.ChecksChoiceRequest{}, Response: api.ChecksChoiceResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/climb/{workstream}/approval", Summary: "Approve a Hill Climb workstream's calibrated evaluator: the owner's explicit decision on the evaluator approval card snapshots the approved copy of the protected paths and freezes them, and only then may climbing begin; Jev never decides it. Refused as a conflict when the climb is not waiting for the approval or the request pins an evaluator commit or climb spec revision other than the calibrated ones, such as the card an approved amendment retired", Request: api.ClimbApprovalRequest{}, Response: api.ClimbApprovalResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/climb/{workstream}/conclude", Summary: "Conclude a climbing Hill Climb workstream now, as the owner's pinned decision: no attempt starts again, an attempt in flight is discarded, and the branch goes on to its rebase and delivery. Refused as a conflict when the climb is not climbing", Request: api.ClimbConcludeRequest{}, Response: api.ClimbConcludeResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/climb/{workstream}/extend", Summary: "Extend a climbing Hill Climb workstream's budget as a pinned owner move: more attempts, cost or wall-clock time. It is how a climb goes on past a hard stop rule. Refused when the extension adds nothing or the climb is not climbing", Request: api.ClimbExtendRequest{}, Response: api.ClimbExtendResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/recovery/{workstream}", Summary: "Approve a recovery move: the exact move a recovery card pins is applied through the transition router as a pinned owner decision, with the owner recorded as its decider; refused as a conflict when the move's subject has since changed state", Request: api.RecoveryRequest{}, Response: api.RecoveryResponse{}},
	{Method: http.MethodPost, Path: api.Prefix + "/delivery/{workstream}/decline", Summary: "Decline the pull request that holds only the evaluator of a Hill Climb workstream that kept no attempt: the workstream ends as concluded, no improvement, a terminal state that is not an abandonment and that archives like a delivered workstream, and the draft pull request is closed with a comment. The request pins the final review the owner read; refused as a conflict for a workstream that is not an assembled Hill Climb that kept no attempt, or when the final report changed", Request: api.DeliveryDecline{}, Response: api.DeliveryDeclined{}},
	{Method: http.MethodPost, Path: api.Prefix + "/delivery/{workstream}/merged", Summary: "Record an assembled workstream delivered by the owner's own merge into upstream", Response: api.MergeResponse{}},

	{Method: http.MethodGet, Path: api.Prefix + "/trace/{workstream}", Summary: "Summarize a workstream's trace", Response: api.TraceSummary{}},
	{Method: http.MethodGet, Path: api.Prefix + "/trace/{workstream}/unit/{unit}", Summary: "Trace one unit", Response: api.UnitTrace{}},
	{Method: http.MethodGet, Path: api.Prefix + "/trace/{workstream}/criterion/{criterion}", Summary: "Trace one criterion", Response: api.CriterionTrace{}},
	{Method: http.MethodGet, Path: api.Prefix + "/trace/{workstream}/commit/{commit}", Summary: "Trace one commit", Response: api.CommitTrace{}},
}

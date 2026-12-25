package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/initiative"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/openapi"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/web"
)

// APIVersion is the version of the HTTP API, the first segment of every
// route's path and the version the OpenAPI document states.
const APIVersion = "v1"

// Prefix is the path every API route starts with.
const Prefix = "/" + APIVersion

// writeBound is how long a write may take to be accepted or refused.
const writeBound = 10 * time.Second

const maxBody = 4 << 20

// Route is one API endpoint and its contract. The contract's Path is relative
// to Prefix.
type Route struct {
	openapi.Operation
	handle func(*Server, http.ResponseWriter, *http.Request) error
}

type responses = map[int]openapi.Response

// Routes lists every endpoint the service serves.
var Routes = []Route{
	{openapi.Operation{
		Method: http.MethodGet, Path: "/health", Summary: "Report that the API answers, with the age of the board", ID: "getHealth",
		Responses: responses{http.StatusOK: jsonReply[HealthReply]("The API answers.")},
	}, (*Server).health},
	{openapi.Operation{
		Method: http.MethodGet, Path: "/openapi.json", Summary: "Describe the HTTP API as an OpenAPI 3.1 document", ID: "getOpenAPI",
		Responses: responses{http.StatusOK: jsonReply[map[string]any]("The OpenAPI 3.1 document that describes every route the service serves.")},
	}, (*Server).openAPI},
	{openapi.Operation{
		Method: http.MethodGet, Path: "/board", Summary: "Read current state: every subject, open decision, active turn and active operation", ID: "getBoard",
		Responses: responses{http.StatusOK: jsonReply[Board]("The board.")},
	}, (*Server).getBoard},
	{openapi.Operation{
		Method: http.MethodGet, Path: "/inbox", Summary: "List the open decisions that wait on the owner", ID: "getInbox",
		Responses: responses{http.StatusOK: jsonReply[Inbox]("The open decisions the owner answers.")},
	}, (*Server).inbox},
	{openapi.Operation{
		Method: http.MethodGet, Path: "/events", Summary: "Follow board changes as server-sent events", ID: "followEvents",
		Responses: responses{http.StatusOK: {
			Description: "A stream that sends a board event on connecting and again after the board changes. Changes close together may share one event, and each event names the board current when it is sent.",
			ContentType: "text/event-stream",
			Type:        reflect.TypeFor[[]byte](),
			Events:      []openapi.Event{{Name: "board", Description: "The board may have changed. The data names the commit the current board is as of.", Data: reflect.TypeFor[BoardEvent]()}},
		}},
	}, (*Server).follow},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/projects", Summary: "Register a project", ID: "registerProject",
		Request:   jsonBody[ProjectRequest]("The project to register.", "name", "upstream", "base_branch"),
		Responses: responses{http.StatusCreated: jsonReply[ProjectReply]("The registered project.")},
	}, (*Server).addProject},
	{openapi.Operation{
		Method: http.MethodPatch, Path: "/projects/{id}", Summary: "Change project settings and builder permissions", ID: "setProject",
		PathParams: projectParams,
		Request:    jsonBody[ProjectSettings]("A setting left out keeps its value. Set fork or delivery to an empty string to clear it. builder_hosts lists exact environments from the board; an empty list disables native placement. telemetry_services lists distinct, non-blank, single-line service names. An empty list clears the mapping."),
		Responses:  responses{http.StatusOK: jsonReply[ProjectReply]("The project with its settings as they now stand.")},
	}, (*Server).setProject},
	{openapi.Operation{
		Method: http.MethodGet, Path: "/projects/{id}/flakes", Summary: "List a project's flaky check runs", ID: "listProjectFlakes",
		PathParams: projectParams,
		Query: []openapi.QueryParam{
			{Name: "since", Format: "date-time", Description: "Include runs starting at or after this RFC3339 instant. Omit to browse all retained runs."},
			{Name: "after", Description: "Pass next from the preceding page for this project with the same since filter. This resumes after the last run even when start times tie."},
			{Name: "limit", Type: "integer", Default: maxFlakes, Minimum: bound(1), Maximum: bound(maxFlakes), Description: "The most runs to return per page."},
		},
		Responses: responses{http.StatusOK: jsonReply[store.FlakePage]("Runs in start order, oldest first, with ties in recording order. Each output is the full stored text, including historical logs, or an empty string. An empty array means no matches. The final page omits next.")},
		Errors: map[int]string{
			http.StatusBadRequest: "A cutoff, cursor or limit is invalid or repeated.",
			http.StatusNotFound:   "No registered project matches the identifier or name.",
		},
	}, (*Server).listProjectFlakes},
	{openapi.Operation{
		Method: http.MethodDelete, Path: "/projects/{id}/flakes", Summary: "Delete older flaky check runs and their unreferenced project output", ID: "deleteProjectFlakes",
		PathParams: projectParams,
		Query: []openapi.QueryParam{
			{Name: "before", Format: "date-time", Required: true, Description: "Supply exactly one RFC3339 instant. Delete only runs starting strictly before it, keeping runs at that instant and later."},
		},
		Responses: responses{http.StatusOK: jsonReply[DeletedFlakes]("The number of records removed, counting shared and empty outputs separately. Zero when nothing matched, including on retry without new matches.")},
		Errors: map[int]string{
			http.StatusBadRequest: "The before cutoff is missing, empty, repeated or malformed. Nothing changes.",
			http.StatusNotFound:   "No registered project matches the identifier or name.",
		},
	}, (*Server).deleteProjectFlakes},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/initiatives", Summary: "Schedule a recurring project advocate", ID: "createInitiative",
		Request:   jsonBody[InitiativeRequest]("Give a registered project, a unique one-line name, a concern, an interval from 1h to 720h and any of telemetry, issues, reviews and flakes.", "project", "name", "concern", "interval"),
		Responses: responses{http.StatusCreated: jsonReply[store.Initiative]("The initiative, due immediately.")},
	}, (*Server).createInitiative},
	{openapi.Operation{
		Method: http.MethodGet, Path: "/initiatives", Summary: "List initiatives by project and name", ID: "listInitiatives",
		Responses: responses{http.StatusOK: jsonReply[Initiatives]("Definitions with last and next activation times.")},
	}, (*Server).listInitiatives},
	{openapi.Operation{
		Method: http.MethodPatch, Path: "/initiatives/{id}", Summary: "Change a project's initiative", ID: "changeInitiative", PathParams: initiativeParams,
		Request:   jsonBody[initiative.Settings]("Omitted fields keep their values. Intervals from 1h to 720h run from the last activation start. An empty inputs list clears the selection."),
		Responses: responses{http.StatusOK: jsonReply[store.Initiative]("The updated initiative.")},
	}, (*Server).changeInitiative},
	{openapi.Operation{
		Method: http.MethodDelete, Path: "/initiatives/{id}", Summary: "Delete an initiative and its activity feed", ID: "deleteInitiative", PathParams: initiativeParams,
		Responses: responses{http.StatusNoContent: {Description: "The initiative is deleted. Suggestions and proposals remain."}},
	}, (*Server).deleteInitiative},
	{openapi.Operation{
		Method: http.MethodGet, Path: "/initiatives/{id}/activity", Summary: "Read an initiative's activity feed", ID: "initiativeActivity", PathParams: initiativeParams,
		Responses: responses{http.StatusOK: jsonReply[InitiativeActivity]("The latest 500 events, oldest first. Each body names its activation and event. An ended event includes the outcome and any proposed design.")},
	}, (*Server).initiativeActivity},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/handin", Summary: "Hand in work to one project or an ordered list of projects", ID: "handIn",
		Request:   jsonBody[flow.HandIn]("The work to hand in.", "key", "projects", "brief"),
		Responses: responses{http.StatusAccepted: jsonReply[HandInResponse]("The workgroup and workstreams the hand-in created or already had.")},
	}, (*Server).handIn},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/decisions/{id}/answer", Summary: "Answer an open decision as the owner", ID: "answerDecision",
		PathParams: []openapi.PathParam{{Name: "id", Description: "The decision's identifier."}},
		Request:    jsonBody[AnswerRequest]("The owner's answer.", "option"),
		Responses:  responses{http.StatusOK: jsonReply[DecisionAck]("The decision is answered.")},
	}, (*Server).answer},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/transition", Summary: "Move a subject to another state as the owner", ID: "transitionSubject",
		Request:   jsonBody[TransitionRequest]("The subject and the state to move it to. If from is supplied, the subject must still be in that state.", "subject", "to"),
		Responses: responses{http.StatusOK: jsonReply[store.Subject]("The moved subject.")},
	}, (*Server).transition},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/workgroups/{id}/message", Summary: "Send the workgroup's manager a message", ID: "messageWorkgroup",
		PathParams: []openapi.PathParam{{Name: "id", Description: "The workgroup's identifier."}},
		Request:    jsonBody[MessageRequest]("The owner's message.", "text"),
		Responses:  responses{http.StatusAccepted: jsonReply[WorkgroupAck]("The message is queued for the manager.")},
	}, (*Server).message},
	{openapi.Operation{
		Method: http.MethodGet, Path: "/workgroups/{id}/conversation", Summary: "Read the owner's conversation with a workgroup's manager", ID: "getWorkgroupConversation",
		PathParams: []openapi.PathParam{{Name: "id", Description: "The workgroup's identifier."}},
		Responses:  responses{http.StatusOK: jsonReply[Conversation]("Manager turns in queue order followed by Osmia check notices in event order. Use at to display messages chronologically.")},
	}, (*Server).conversation},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/design", Summary: "Open a design session in a project", ID: "openDesign",
		Request:   jsonBody[DesignRequest]("The project to open the session in.", "project"),
		Responses: responses{http.StatusCreated: jsonReply[store.Subject]("The design session.")},
	}, (*Server).openDesign},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/design/{id}/message", Summary: "Send a design session's designer a message", ID: "messageDesign",
		PathParams: []openapi.PathParam{{Name: "id", Description: "The design session's identifier."}},
		Request:    jsonBody[MessageRequest]("The owner's message.", "text"),
		Responses:  responses{http.StatusAccepted: jsonReply[DesignAck]("The message is queued for the designer.")},
	}, (*Server).designMessage},
	{openapi.Operation{
		Method: http.MethodGet, Path: "/design/{id}/conversation", Summary: "Read the owner's conversation with a design session's designer", ID: "getDesignConversation",
		PathParams: []openapi.PathParam{{Name: "id", Description: "The design session's identifier."}},
		Responses:  responses{http.StatusOK: jsonReply[Conversation]("The conversation, grouped by turn in the order the turns were queued, so the messages are not always in time order. A turn lists the owner's message when the owner wrote one, then the reply when one was stored; either can be absent.")},
	}, (*Server).designConversation},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/design/{id}/start", Summary: "Start the work a design session's brief describes", ID: "startDesign",
		PathParams: []openapi.PathParam{{Name: "id", Description: "The design session's identifier."}},
		Request:    jsonBody[StartDesignRequest]("The brief revision to start from.", "revision"),
		Responses:  responses{http.StatusAccepted: jsonReply[DesignAck]("The work is being started.")},
	}, (*Server).startDesign},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/design/{id}/queue", Summary: "Queue a design session's brief at the back of the factory queue, ready to start", ID: "queueDesign",
		PathParams: []openapi.PathParam{{Name: "id", Description: "The design session's identifier."}},
		Request:    jsonBody[QueueDesignRequest]("The brief revision to queue, and the plan choice.", "revision", "plan"),
		Responses:  responses{http.StatusOK: jsonReply[flow.QueueItem]("The queued item, which is the session in the queue.")},
	}, (*Server).queueDesign},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/queue", Summary: "Propose a design: it joins the back of the factory queue as proposed", ID: "proposeDesign",
		Request:   jsonBody[ProposalRequest]("The proposed design. Projects names at least one registered project, the primary project first, and no project twice. Kind and plan are each left out or given, never null: kind left out is an ordinary feature, and plan left out plans the work.", "title", "brief", "projects"),
		Responses: responses{http.StatusCreated: jsonReply[flow.QueueItem]("The proposed item.")},
	}, (*Server).propose},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/queue/{id}/ready", Summary: "Mark a proposed design ready to start, keeping its place in the queue", ID: "markQueuedReady",
		PathParams: []openapi.PathParam{queueParam},
		Responses:  responses{http.StatusOK: jsonReply[flow.QueueItem]("The item, now ready.")},
	}, (*Server).markReady},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/queue/{id}/move", Summary: "Move a queued design to the place between the two designs named; the other designs keep their order, and a move whose named designs are no longer queued next to each other in that order is refused and changes nothing", ID: "moveQueued",
		PathParams: []openapi.PathParam{queueParam},
		Request:    jsonBody[MoveRequest]("The place to move the design to, named by its neighbours there in the current queue with the moved design set aside: after is the design it lands behind, left out at the front, and before is the design it lands in front of, left out at the back. Both are left out only when it is the one queued design. Each neighbour is a design ID: an end is named by leaving it out, never by null or an empty string, and the body is a JSON object, never null."),
		Responses:  responses{http.StatusOK: jsonReply[Queue]("The factory queue in the order the move's own change committed, read inside that change, as of its commit time.")},
	}, (*Server).moveQueued},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/queue/{id}/start", Summary: "Start a ready design: it leaves the queue and its brief is handed in as one workgroup; starting a design that already started is refused, and the refusal's workgroup names the workgroup its start made", ID: "startQueued",
		PathParams: []openapi.PathParam{queueParam},
		Request:    jsonBody[StartQueuedRequest]("The brief revision to start from.", "revision"),
		Responses:  responses{http.StatusAccepted: jsonReply[QueueStartAck]("The design is started.")},
	}, (*Server).startQueued},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/queue/{id}/redesign", Summary: "Take a queued design back into design: it leaves the queue and a new design session opens with its brief as revision 1 and an empty conversation", ID: "redesignQueued",
		PathParams: []openapi.PathParam{queueParam},
		Responses:  responses{http.StatusCreated: jsonReply[store.Subject]("The new design session.")},
	}, (*Server).redesign},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/workstreams/{id}/rebase", Summary: "Rebase a workstream's feature branch onto upstream", ID: "rebaseWorkstream",
		PathParams: []openapi.PathParam{{Name: "id", Description: "The workstream's identifier."}},
		Responses:  responses{http.StatusAccepted: jsonReply[WorkstreamAck]("The rebase is started.")},
	}, (*Server).rebase},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/workstreams/{id}/revise", Summary: "Open a revision of a workstream's plan or spec, or of its project's charter", ID: "reviseWorkstream",
		PathParams: []openapi.PathParam{{Name: "id", Description: "The workstream's identifier."}},
		Request:    jsonBody[ReviseRequest]("Why to revise, and whether the project's charter is revised.", "reason"),
		Responses:  responses{http.StatusAccepted: jsonReply[store.Subject]("The revision.")},
	}, (*Server).revise},
	{openapi.Operation{
		Method: http.MethodGet, Path: "/history/{scope}", Summary: "Read one page of the history of a workstream, a workgroup or one subject such as a design session, of one kind when kind is given", ID: "getHistory",
		PathParams: []openapi.PathParam{{Name: "scope", Description: "The workstream, workgroup or subject whose history to read."}},
		Query: []openapi.QueryParam{
			{Name: "after", Type: "integer", Default: 0, Description: "The history position to read after. A value that does not parse as an integer is read as 0."},
			{Name: "limit", Type: "integer", Default: 200, Minimum: bound(1), Maximum: bound(200), Description: "The most entries to return, 1 to 200. Any other value, or one that does not parse as an integer, gives 200."},
			{Name: "kind", Description: "Filters the page to entries of this one kind when given."},
		},
		Responses: responses{http.StatusOK: jsonReply[History]("The page, oldest entry first.")},
	}, (*Server).history},
	{openapi.Operation{
		Method: http.MethodGet, Path: "/documents/{scope}", Summary: "List a scope's documents", ID: "listDocuments",
		PathParams: []openapi.PathParam{{Name: "scope", Description: "The subject whose documents to list."}},
		Responses:  responses{http.StatusOK: jsonReply[Documents]("The latest revision of each document, without content.")},
	}, (*Server).documents},
	{openapi.Operation{
		Method: http.MethodGet, Path: "/documents/{scope}/{path...}", Summary: "Read a document revision", ID: "getDocument",
		PathParams: documentParams,
		Query: []openapi.QueryParam{
			{Name: "revision", Type: "integer", Default: 0, Description: "The revision to read. 0 or less, absent, or a value that does not parse as an integer means the latest revision."},
		},
		Responses: responses{http.StatusOK: jsonReply[store.Document]("The document revision with its content.")},
	}, (*Server).document},
	{openapi.Operation{
		Method: http.MethodPut, Path: "/documents/{scope}/{path...}", Summary: "Write the next revision of a document as the owner", ID: "putDocument",
		PathParams: documentParams,
		Request:    jsonBody[DocumentRequest]("The content and the revision the writer read."),
		Responses:  responses{http.StatusOK: jsonReply[store.Document]("The written revision, with an empty content.")},
	}, (*Server).putDocument},
	{openapi.Operation{
		Method: http.MethodGet, Path: "/blobs/{scope}/{name}", Summary: "Read a stored body, such as a prompt or check output", ID: "getBlob",
		PathParams: []openapi.PathParam{{Name: "scope", Description: "The scope the body is stored under."}, {Name: "name", Description: "The body's name within its scope."}},
		Responses:  responses{http.StatusOK: {Description: "The stored body.", ContentType: "text/plain", Type: reflect.TypeFor[string]()}},
	}, (*Server).blob},
	{openapi.Operation{
		Method: http.MethodGet, Path: "/clients", Summary: "List the machines that run sessions, with their slots", ID: "listClients",
		Responses: responses{http.StatusOK: jsonReply[Clients]("The local client and every connected client.")},
	}, (*Server).clients},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/clients/connect", Summary: "Connect a machine that runs sessions for the service", ID: "connectClient",
		Request:   jsonBody[fleet.ConnectRequest]("The client's name, capacity, sandbox and support for disposable Git repositories.", "name", "slots", "sandbox"),
		Responses: responses{http.StatusOK: jsonReply[ConnectReply]("The client is connected.")},
	}, (*Server).clientConnect},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/clients/{id}/renew", Summary: "Renew a client's lease without claiming work", ID: "renewClient",
		PathParams: []openapi.PathParam{clientParam},
		Responses:  responses{http.StatusNoContent: {Description: "The lease is renewed."}},
	}, (*Server).clientRenew},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/clients/{id}/claim", Summary: "Wait for a turn placed on a client; the offer's turn names this placement, and the client uses that name in every request about the session", ID: "claimTurn",
		PathParams: []openapi.PathParam{clientParam},
		Query: []openapi.QueryParam{
			{Name: "wait", Default: "25s", Description: "How long to wait for a turn, as a Go duration such as 30s. A value that does not parse, is 0 or less, or is over one minute gives 25 seconds."},
		},
		Responses: responses{
			http.StatusOK:        jsonReply[fleet.Offer]("A turn placed on the client."),
			http.StatusNoContent: {Description: "No turn was placed on the client while it waited."},
		},
	}, (*Server).clientClaim},
	{openapi.Operation{
		Method: http.MethodGet, Path: "/clients/{id}/turns/{turn}/view", Summary: "Download a placed turn's view as an archive", ID: "downloadTurnView",
		PathParams: []openapi.PathParam{clientParam, turnParam},
		Responses:  responses{http.StatusOK: {Description: "The view's files as a gzipped tar archive.", ContentType: "application/gzip", Type: reflect.TypeFor[[]byte]()}},
	}, (*Server).clientView},
	{openapi.Operation{
		Method: http.MethodPut, Path: "/clients/{id}/turns/{turn}/view", Summary: "Return a writable turn's view as an archive", ID: "returnTurnView",
		PathParams: []openapi.PathParam{clientParam, turnParam},
		Request:    &openapi.Request{ContentType: "application/gzip", Type: reflect.TypeFor[[]byte](), Description: "The view's files as a gzipped tar archive.", MaxBytes: fleet.MaxView},
		Responses:  responses{http.StatusNoContent: {Description: "The view is taken back."}},
	}, (*Server).clientReturn},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/clients/{id}/turns/{turn}/tool", Summary: "Run one tool call of a placed turn", ID: "callTurnTool",
		PathParams: []openapi.PathParam{clientParam, turnParam},
		Request:    jsonBody[ToolRequest]("The tool to call and its input.", "name"),
		Responses:  responses{http.StatusOK: jsonReply[ToolReply]("The text the agent reads.")},
	}, (*Server).clientTool},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/clients/{id}/turns/{turn}/result", Summary: "Report the end of a placed turn's session, named as its offer named it: its reply, cost, token usage, and session and unreported counts", ID: "reportTurnResult",
		PathParams: []openapi.PathParam{clientParam, turnParam},
		Request:    jsonBody[fleet.Outcome]("How the session ended."),
		Responses:  responses{http.StatusNoContent: {Description: "The result is recorded."}},
	}, (*Server).clientResult},
	{openapi.Operation{
		Method: http.MethodPost, Path: "/transcribe", Summary: "Transcribe one recorded audio clip, sent as the request body with its content type", ID: "transcribe",
		Request:   &openapi.Request{ContentType: "audio/*", Type: reflect.TypeFor[[]byte](), Description: "One audio clip, sent with its content type.", MaxBytes: maxClip},
		Responses: responses{http.StatusOK: jsonReply[Transcript]("The clip's text.")},
	}, (*Server).transcribe},
	{openapi.Operation{
		Method: http.MethodPut, Path: "/pause", Summary: "Pause the factory", ID: "pause",
		Responses: responses{http.StatusOK: jsonReply[PauseReply]("The factory is paused.")},
	}, (*Server).pause},
	{openapi.Operation{
		Method: http.MethodDelete, Path: "/pause", Summary: "Resume the factory", ID: "resume",
		Responses: responses{http.StatusOK: jsonReply[PauseReply]("The factory runs.")},
	}, (*Server).resume},
}

var (
	projectParams    = []openapi.PathParam{{Name: "id", Description: "The project's identifier or its name. An exact identifier takes precedence."}}
	queueParam       = openapi.PathParam{Name: "id", Description: "The queued design's identifier."}
	clientParam      = openapi.PathParam{Name: "id", Description: "The client's identifier, as connect returned it."}
	turnParam        = openapi.PathParam{Name: "turn", Description: "The placement's identifier, as the claim response's turn field returned it."}
	documentParams   = []openapi.PathParam{{Name: "scope", Description: "The subject the document belongs to."}, {Name: "path", Description: "The document's path within its scope."}}
	initiativeParams = []openapi.PathParam{{Name: "id", Description: "The initiative's identifier."}}
)

func jsonBody[T any](description string, required ...string) *openapi.Request {
	return &openapi.Request{ContentType: "application/json", Type: reflect.TypeFor[T](), Required: required, Description: description, MaxBytes: maxBody}
}

func jsonReply[T any](description string) openapi.Response {
	return openapi.Response{Description: description, ContentType: "application/json", Type: reflect.TypeFor[T]()}
}

func bound(v float64) *float64 { return &v }

// BuildOpenAPI returns the OpenAPI document that describes routes, with
// their paths under Prefix and APIVersion as the document's version. It
// fails, naming the route, when a route's contract is incomplete.
func BuildOpenAPI(routes []Route) ([]byte, error) {
	ops := make([]openapi.Operation, len(routes))
	for i, route := range routes {
		ops[i] = route.Operation
		ops[i].Path = Prefix + route.Path
	}
	return openapi.Build(APIVersion, openapi.Failure{Type: reflect.TypeFor[ErrorReply](), Code: reflect.TypeFor[ErrorCode](), Codes: ErrorCodes}, ops)
}

// Handler serves the API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !web.Serve(w, r) {
			http.NotFound(w, r)
		}
	})
	for _, route := range Routes {
		mux.HandleFunc(route.Method+" "+Prefix+route.Path, func(w http.ResponseWriter, r *http.Request) {
			if err := route.handle(s, w, r); err != nil {
				s.fail(w, err)
			}
		})
	}
	return mux
}

// ErrorReply is the body of every error reply.
type ErrorReply struct {
	Error APIError `json:"error"`
}

// APIError says why a request failed.
type APIError struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
	// Workgroup is the workgroup a queued design's start made, on a refusal
	// because the design already started, so a retried start learns the
	// workgroup its first attempt made.
	Workgroup string `json:"workgroup,omitempty"`
}

// ErrorCode names the kind of failure an error reply reports. It is one of
// the codes ErrorCodes lists.
type ErrorCode string

// ErrorCodes pairs each code an error reply carries with the HTTP status the
// reply is sent with.
var ErrorCodes = []openapi.ErrorCode{
	{Code: "malformed_input", Status: http.StatusBadRequest},
	{Code: "not_found", Status: http.StatusNotFound},
	{Code: "refused", Status: http.StatusConflict},
	{Code: "conflict", Status: http.StatusConflict},
	{Code: "internal", Status: http.StatusInternalServerError},
	{Code: "unavailable", Status: http.StatusServiceUnavailable},
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	code := ErrorCode("internal")
	var refused *core.Refused
	var bad *badInput
	switch {
	case errors.As(err, &refused):
		code = "refused"
	case errors.As(err, &bad):
		code = "malformed_input"
	case errors.Is(err, store.ErrNotFound):
		code = "not_found"
	case errors.Is(err, store.ErrConflict):
		code = "conflict"
	case errors.Is(err, context.DeadlineExceeded):
		code = "unavailable"
	}
	status := http.StatusInternalServerError
	for _, c := range ErrorCodes {
		if c.Code == string(code) {
			status = c.Status
		}
	}
	if status == http.StatusInternalServerError {
		s.log.Error("request failed", "error", err.Error())
	}
	failure := APIError{Code: code, Message: err.Error()}
	if started := (*flow.AlreadyStarted)(nil); errors.As(err, &started) {
		failure.Workgroup = started.Workgroup
	}
	reply(w, status, ErrorReply{failure})
}

type badInput struct{ problem string }

func (e *badInput) Error() string { return e.problem }

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func decodeBody(r *http.Request, v any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		return &badInput{"the request body is not the expected JSON: " + err.Error()}
	}
	return nil
}

func (s *Server) write(r *http.Request, fn func(tx *store.Tx) error) error {
	ctx, cancel := context.WithTimeout(r.Context(), writeBound)
	defer cancel()
	if err := s.Store.Update(ctx, fn); err != nil {
		return err
	}
	s.Scheduler.Wake()
	return s.rebuild(ctx)
}

func (s *Server) commit(r *http.Request, fn func(tx *store.Tx) error) error {
	ctx, cancel := context.WithTimeout(r.Context(), writeBound)
	defer cancel()
	if err := s.Store.Update(ctx, fn); err != nil {
		return err
	}
	s.Scheduler.Wake()
	rebuilt, stop := context.WithTimeout(context.WithoutCancel(r.Context()), writeBound)
	defer stop()
	if err := s.rebuild(rebuilt); err != nil {
		s.log.Error("board rebuild after a committed change failed", "path", r.URL.Path, "error", err.Error())
	}
	return nil
}

// HealthReply reports that the API answers. AgeSeconds is how old the board
// is, Dictation whether transcription is configured, and Components what
// each part of the factory runs on.
type HealthReply struct {
	AgeSeconds float64    `json:"age_seconds"`
	API        string     `json:"api"`
	AsOf       time.Time  `json:"as_of"`
	Components Components `json:"components"`
	Dictation  bool       `json:"dictation"`
	Paused     bool       `json:"paused"`
}

// Components names what provides each part of the factory. A part the
// service runs without is "off".
type Components struct {
	// CI is the service whose statuses a final review waits for, which each
	// project chooses. It lists every one the registered projects name, and
	// is "off" when none names one.
	CI string `json:"ci"`
	// Delivery lists every repository host whose token lets the service push
	// and open pull requests or merge requests: "github", "gitlab" or
	// "github, gitlab". It is "off" when no host has a token.
	Delivery string `json:"delivery"`
	// Dictation is "on" when a transcription service is configured.
	Dictation string `json:"dictation"`
	// Jev is "on" when Jev answers decisions.
	Jev string `json:"jev"`
	// Memory is "hearsay" when planning roles read and the service posts to
	// project memory.
	Memory string `json:"memory"`
	// Notify is "webhook" when decisions that need the owner are announced.
	Notify string `json:"notify"`
	// Sandbox is what sessions on the service's machine run in: "confined",
	// "sbx" or "none". A connected client names its own.
	Sandbox string `json:"sandbox"`
	// Telemetry is "otlp" when history is exported as spans.
	Telemetry string `json:"telemetry"`
	// Web is where a session's web access comes from: "agent" for the
	// agent backend's web tools, or the provider of the service's own
	// search and page reader.
	Web string `json:"web"`
}

func provided(on bool, by string) string {
	if on {
		return by
	}
	return "off"
}

func (s *Server) components() Components {
	c := s.Config
	ci := map[string]bool{}
	for _, subject := range s.Current().Subjects {
		if subject.Kind != string(machine.Project) {
			continue
		}
		var project flow.ProjectData
		if subject.Decode(&project) != nil {
			continue
		}
		if project.CI != flow.NoCI {
			ci[project.CI] = true
		}
	}
	list := func(names map[string]bool) string { return strings.Join(slices.Sorted(maps.Keys(names)), ", ") }
	delivery := map[string]bool{}
	for host, client := range s.Flow.Pulls {
		if pulls.Credentialed(client) {
			delivery[host] = true
		}
	}
	return Components{
		CI:        provided(len(ci) != 0, list(ci)),
		Delivery:  provided(len(delivery) != 0, list(delivery)),
		Dictation: provided(c.Transcribe.URL != "", "on"),
		Jev:       provided(s.Decider.Enabled(), "on"),
		Memory:    provided(c.Hearsay.URL != "" && c.Hearsay.TokenEnv != "", "hearsay"),
		Notify:    provided(c.Notify.Webhook != "", "webhook"),
		Sandbox:   c.Sandbox.Provider,
		Telemetry: provided(c.Telemetry.Endpoint != "", "otlp"),
		Web:       c.Research.Provider,
	}
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) error {
	b := s.Current()
	reply(w, http.StatusOK, HealthReply{API: "ok", AsOf: b.AsOf, AgeSeconds: s.now().Sub(b.AsOf).Seconds(), Components: s.components(), Paused: b.Paused, Dictation: s.Config.Transcribe.URL != ""})
	return nil
}

func (s *Server) openAPI(w http.ResponseWriter, _ *http.Request) error {
	doc, err := s.describe()
	if err != nil {
		message := "the API description cannot be built: " + err.Error()
		s.log.Error("request failed", "error", message)
		reply(w, http.StatusInternalServerError, ErrorReply{APIError{Code: "internal", Message: message}})
		return nil
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(doc)
	return nil
}

func (s *Server) getBoard(w http.ResponseWriter, _ *http.Request) error {
	reply(w, http.StatusOK, s.Current())
	return nil
}

// Inbox is the open decisions that wait on the owner.
type Inbox struct {
	AsOf      time.Time        `json:"as_of"`
	Decisions []store.Decision `json:"decisions"`
}

func (s *Server) inbox(w http.ResponseWriter, _ *http.Request) error {
	b := s.Current()
	out := Inbox{AsOf: b.AsOf, Decisions: []store.Decision{}}
	for _, d := range b.Decisions {
		if d.Answerer == string(machine.AnswerOwner) {
			out.Decisions = append(out.Decisions, d)
		}
	}
	reply(w, http.StatusOK, out)
	return nil
}

// BoardEvent is the data of a board event: the commit the board is now as of.
type BoardEvent struct {
	AsOf time.Time `json:"as_of"`
}

func (s *Server) follow(w http.ResponseWriter, r *http.Request) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return errors.New("this connection cannot stream")
	}
	changes, stop := s.events.subscribe()
	defer stop()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	send := func() {
		data, _ := json.Marshal(BoardEvent{AsOf: s.Current().AsOf})
		fmt.Fprintf(w, "event: board\ndata: %s\n\n", data)
		flusher.Flush()
	}
	send()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-changes:
			send()
		}
	}
}

// ProjectReply describes a project subject with its public settings and storage.
type ProjectReply struct {
	store.Subject
	Data flow.ProjectData `json:"data"`
}

// ProjectRequest registers a project.
type ProjectRequest struct {
	Name string `json:"name"`
	// ID keeps an identifier the project already has elsewhere, such as in
	// Hearsay, where its memory is held under it. Empty assigns a new one.
	ID string `json:"id,omitempty"`
	flow.ProjectData
}

// ErrProjectCheckout reports a checkout supplied at registration.
var ErrProjectCheckout = &badInput{"project registration no longer takes a checkout"}

var repositoryName = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9_-]{0,37}[a-zA-Z0-9])?/[a-zA-Z0-9_.-]{1,100}$`)

var gitlabPath = regexp.MustCompile(`^[a-zA-Z0-9_.][a-zA-Z0-9_.-]*(/[a-zA-Z0-9_.][a-zA-Z0-9_.-]*)+$`)

func checkRepository(host, field, name string) error {
	if host == flow.GitLabHost {
		segments := strings.Split(name, "/")
		if !gitlabPath.MatchString(name) || slices.Contains(segments, ".") || slices.Contains(segments, "..") || strings.HasSuffix(strings.ToLower(name), ".git") {
			return &badInput{field + " must be a namespace/project path, such as group/subgroup/project"}
		}
		return nil
	}
	if !repositoryName.MatchString(name) || strings.HasSuffix(name, "/.") || strings.HasSuffix(name, "/..") {
		return &badInput{field + " must be an owner/repository name"}
	}
	return nil
}

func checkDestination(ctx context.Context, host, fork, base string) error {
	if fork != "" {
		if err := checkRepository(host, "fork", fork); err != nil {
			return err
		}
	}
	if strings.HasPrefix(base, "-") || base == "HEAD" || exec.CommandContext(ctx, "git", "check-ref-format", "refs/heads/"+base).Run() != nil {
		return &badInput{"base_branch must be a valid branch name"}
	}
	return nil
}

func validateBuilderHosts(r *store.Reader, hosts []store.BuilderHost) error {
	if len(hosts) == 0 {
		return nil
	}
	known, err := r.BuilderHosts()
	if err != nil {
		return err
	}
	for i, h := range hosts {
		if current, ok := known[h.Worker]; !ok || current != h || slices.Contains(hosts[:i], h) {
			return &core.Refused{Reason: "choose distinct advertised builder environments; refresh if a worker changed"}
		}
	}
	return nil
}

func (s *Server) addProject(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		ProjectRequest
		Checkout json.RawMessage `json:"clone"`
	}
	err := decodeBody(r, &in)
	if in.Checkout != nil {
		return ErrProjectCheckout
	}
	if err != nil {
		return err
	}
	if strings.TrimSpace(in.Name) == "" || in.Upstream == "" || in.BaseBranch == "" {
		return &badInput{"a project needs name, upstream and base_branch"}
	}
	in.Storage = flow.ManagedStorage(false)
	settled, err := s.Flow.Settle(in.ProjectData, "")
	if err != nil {
		return err
	}
	if err := checkRepository(settled.Host, "upstream", settled.Upstream); err != nil {
		return err
	}
	if err := checkDestination(r.Context(), settled.Host, settled.Fork, settled.BaseBranch); err != nil {
		return err
	}
	if in.ID != "" && !projectID.MatchString(in.ID) {
		return &badInput{"a project id is p_ followed by 1 to 64 lower-case letters and digits"}
	}
	var project store.Subject
	err = s.write(r, func(tx *store.Tx) error {
		if err := validateBuilderHosts(tx.Reader(), settled.BuilderHosts); err != nil {
			return err
		}
		existing, err := tx.Reader().ByKind(string(machine.Project))
		if err != nil {
			return err
		}
		for _, p := range existing {
			if p.Name == in.Name || p.ID == in.ID {
				return &core.Refused{Reason: fmt.Sprintf("project %s is already registered as %s", p.Name, p.ID)}
			}
		}
		id := in.ID
		if id == "" {
			id = core.NewID("p")
		}
		project, err = tx.Create(store.Subject{ID: id, Kind: string(machine.Project), Project: id, Name: in.Name, State: "active"}, settled)
		return err
	})
	if err != nil {
		return err
	}
	reply(w, http.StatusCreated, project)
	return nil
}

// ProjectSettings changes what a project chose. A setting left out keeps its
// value. CI is "none" or the name of a CI service that reads the project's
// repository host.
type ProjectSettings struct {
	IfUpdated         time.Time           `json:"if_updated,omitzero"`
	Fork              *string             `json:"fork,omitempty"`
	BaseBranch        *string             `json:"base_branch,omitempty"`
	Delivery          *string             `json:"delivery,omitempty"`
	BuilderHosts      []store.BuilderHost `json:"builder_hosts,omitzero"`
	CI                string              `json:"ci,omitempty"`
	TelemetryServices []string            `json:"telemetry_services,omitzero"`
}

func (s *Server) setProject(w http.ResponseWriter, r *http.Request) error {
	var in ProjectSettings
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	var project store.Subject
	err := s.write(r, func(tx *store.Tx) error {
		registered, err := flow.FindProject(tx.Reader(), r.PathValue("id"))
		if err != nil {
			return err
		}
		var data flow.ProjectData
		if err := registered.Decode(&data); err != nil {
			return err
		}
		if !in.IfUpdated.IsZero() && !registered.Updated.Equal(in.IfUpdated) {
			return &core.Refused{Reason: "project settings changed; cancel and reopen the editor"}
		}
		fork, base, delivery := data.Fork, data.BaseBranch, data.Delivery
		if in.Fork != nil {
			data.Fork = *in.Fork
		}
		if in.BaseBranch != nil {
			data.BaseBranch = *in.BaseBranch
		}
		if in.Delivery != nil {
			data.Delivery = *in.Delivery
		}
		if fork != data.Fork || base != data.BaseBranch || delivery != data.Delivery {
			if err := checkDestination(r.Context(), data.Host, data.Fork, data.BaseBranch); err != nil {
				return err
			}
			streams, err := tx.Reader().ByKind(string(machine.Workstream))
			if err != nil {
				return err
			}
			for _, ws := range streams {
				if ws.Project == registered.ID {
					return &core.Refused{Reason: "finish active work before changing fork, base branch or delivery"}
				}
			}
		}
		if in.BuilderHosts != nil {
			if err := validateBuilderHosts(tx.Reader(), in.BuilderHosts); err != nil {
				return err
			}
			data.BuilderHosts = in.BuilderHosts
		}
		storedCI := data.CI
		if in.CI != "" {
			data.CI = in.CI
		}
		if in.TelemetryServices != nil {
			data.TelemetryServices = in.TelemetryServices
		}
		if data, err = s.Flow.Settle(data, storedCI); err != nil {
			return err
		}
		project, err = data.SaveSettings(tx, registered)
		return err
	})
	if err != nil {
		return err
	}
	reply(w, http.StatusOK, project)
	return nil
}

var projectID = regexp.MustCompile(`^p_[a-z0-9]{1,64}$`)

// HandInResponse names what a hand-in created.
type HandInResponse struct {
	Workgroup   string   `json:"workgroup"`
	Workstreams []string `json:"workstreams"`
}

func (s *Server) handIn(w http.ResponseWriter, r *http.Request) error {
	var in flow.HandIn
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	var out HandInResponse
	err := s.write(r, func(tx *store.Tx) error {
		group, members, err := s.Flow.HandIn(tx, in)
		if err != nil {
			return err
		}
		out.Workgroup = group.ID
		for _, m := range members {
			out.Workstreams = append(out.Workstreams, m.ID)
		}
		return nil
	})
	if err != nil {
		return err
	}
	reply(w, http.StatusAccepted, out)
	return nil
}

// AnswerRequest answers a decision.
type AnswerRequest struct {
	Option string `json:"option"`
	Text   string `json:"text,omitempty"`
}

func (s *Server) answer(w http.ResponseWriter, r *http.Request) error {
	var in AnswerRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	err := s.write(r, func(tx *store.Tx) error {
		return s.Core.Answer(tx, r.PathValue("id"), machine.AnswerOwner, in.Option, in.Text, 0)
	})
	if err != nil {
		return err
	}
	reply(w, http.StatusOK, DecisionAck{Decision: r.PathValue("id"), State: store.DecisionAnswered})
	return nil
}

// DecisionAck names an answered decision and its state.
type DecisionAck struct {
	Decision string `json:"decision"`
	State    string `json:"state"`
}

// TransitionRequest moves a subject.
type TransitionRequest struct {
	From    string `json:"from,omitempty"`
	Subject string `json:"subject"`
	To      string `json:"to"`
	Note    string `json:"note,omitempty"`
}

func (s *Server) transition(w http.ResponseWriter, r *http.Request) error {
	var in TransitionRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	var moved store.Subject
	err := s.write(r, func(tx *store.Tx) (err error) {
		if in.From != "" {
			current, err := tx.Reader().Subject(in.Subject)
			if err != nil {
				return err
			}
			if current.State != in.From {
				return &core.Refused{Reason: "state changed; refresh before trying again"}
			}
		}
		moved, err = s.Core.Transition(tx, in.Subject, machine.State(in.To), core.OwnerActor, in.Note)
		return err
	})
	if err != nil {
		return err
	}
	reply(w, http.StatusOK, moved)
	return nil
}

// MessageRequest is a message from the owner to a manager or a designer.
type MessageRequest struct {
	Text string `json:"text"`
}

// WorkgroupAck names the workgroup a request was accepted for.
type WorkgroupAck struct {
	Workgroup string `json:"workgroup"`
}

func (s *Server) message(w http.ResponseWriter, r *http.Request) error {
	var in MessageRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	if err := s.write(r, func(tx *store.Tx) error { return s.Flow.Say(tx, r.PathValue("id"), in.Text) }); err != nil {
		return err
	}
	reply(w, http.StatusAccepted, WorkgroupAck{Workgroup: r.PathValue("id")})
	return nil
}

// Message is one entry of a conversation with a manager.
type Message struct {
	Turn  string    `json:"turn"`
	From  string    `json:"from"`
	Text  string    `json:"text"`
	At    time.Time `json:"at"`
	State string    `json:"state,omitempty"`
}

// Conversation is the owner's conversation with a manager or a designer.
type Conversation struct {
	Messages []Message `json:"messages"`
}

func (s *Server) conversation(w http.ResponseWriter, r *http.Request) error {
	return s.thread(w, r, flow.ManagerThread(r.PathValue("id")), "manager")
}

func (s *Server) designConversation(w http.ResponseWriter, r *http.Request) error {
	return s.thread(w, r, flow.DesignThread(r.PathValue("id")), "designer")
}

func (s *Server) thread(w http.ResponseWriter, r *http.Request, name, role string) error {
	var thread []store.Turn
	if err := s.Store.View(r.Context(), func(rd *store.Reader) (err error) {
		thread, err = rd.Thread(name)
		return
	}); err != nil {
		return err
	}
	out := []Message{}
	for _, turn := range thread {
		if text, ok := strings.CutPrefix(turn.Note, "The owner wrote to you:\n\n"); ok {
			out = append(out, Message{Turn: turn.ID, From: "owner", Text: text, At: turn.Queued, State: turn.State})
		}
		if turn.Response == "" {
			continue
		}
		body, err := s.Store.Blob(turn.Response)
		if err != nil {
			return err
		}
		out = append(out, Message{Turn: turn.ID, From: role, Text: string(body), At: turn.Ended})
	}
	if role == "manager" {
		err := s.Store.View(r.Context(), func(rd *store.Reader) error {
			var after int64
			for {
				events, err := rd.HistoryOf(r.PathValue("id"), "check-notice", after, 500)
				if err != nil {
					return err
				}
				for _, e := range events {
					out = append(out, Message{From: "Osmia", Text: e.Summary, At: e.At})
					after = e.Seq
				}
				if len(events) < 500 {
					return nil
				}
			}
		})
		if err != nil {
			return err
		}
	}
	reply(w, http.StatusOK, Conversation{Messages: out})
	return nil
}

// WorkstreamAck names the workstream a request was accepted for.
type WorkstreamAck struct {
	Workstream string `json:"workstream"`
}

func (s *Server) rebase(w http.ResponseWriter, r *http.Request) error {
	if err := s.write(r, func(tx *store.Tx) error { return s.Flow.StartRebase(tx, r.PathValue("id"), core.OwnerActor, "") }); err != nil {
		return err
	}
	reply(w, http.StatusAccepted, WorkstreamAck{Workstream: r.PathValue("id")})
	return nil
}

// ReviseRequest opens a revision. Charter revises the project's charter
// instead of the workstream's plan or spec.
type ReviseRequest struct {
	Reason  string `json:"reason"`
	Charter bool   `json:"charter,omitempty"`
}

func (s *Server) revise(w http.ResponseWriter, r *http.Request) error {
	var in ReviseRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	var revision store.Subject
	if err := s.write(r, func(tx *store.Tx) (err error) {
		revision, err = s.Flow.Revise(tx, r.PathValue("id"), in.Reason, in.Charter, core.OwnerActor)
		return
	}); err != nil {
		return err
	}
	reply(w, http.StatusAccepted, revision)
	return nil
}

// DesignRequest opens a design session in a project.
type DesignRequest struct {
	Project string `json:"project"`
}

func (s *Server) openDesign(w http.ResponseWriter, r *http.Request) error {
	var in DesignRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	var session store.Subject
	if err := s.write(r, func(tx *store.Tx) (err error) { session, err = s.Flow.OpenDesign(tx, in.Project); return }); err != nil {
		return err
	}
	reply(w, http.StatusCreated, session)
	return nil
}

// DesignAck names the design session a request was accepted for.
type DesignAck struct {
	Design string `json:"design"`
}

func (s *Server) designMessage(w http.ResponseWriter, r *http.Request) error {
	var in MessageRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	if err := s.write(r, func(tx *store.Tx) error { return s.Flow.Design(tx, r.PathValue("id"), in.Text) }); err != nil {
		return err
	}
	reply(w, http.StatusAccepted, DesignAck{Design: r.PathValue("id")})
	return nil
}

// StartDesignRequest starts the work a design session's brief describes,
// from the brief revision named. Plan chooses whether the work gets a spec
// and a plan of units first; left out, the designer's judgement stands.
type StartDesignRequest struct {
	Revision int   `json:"revision"`
	Plan     *bool `json:"plan,omitempty"`
}

func (s *Server) startDesign(w http.ResponseWriter, r *http.Request) error {
	var in StartDesignRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	if err := s.write(r, func(tx *store.Tx) error { return s.Flow.StartDesign(tx, r.PathValue("id"), in.Revision, in.Plan) }); err != nil {
		return err
	}
	reply(w, http.StatusAccepted, DesignAck{Design: r.PathValue("id")})
	return nil
}

// QueueDesignRequest queues a design session's brief from the brief revision
// named. Plan is required and chooses whether the work gets a spec and a plan
// of units first; the queued item keeps that choice until it starts. A
// choice of no plan is refused for work in several projects and for a kind
// that cannot be built straight from the brief.
type QueueDesignRequest struct {
	Revision int   `json:"revision"`
	Plan     *bool `json:"plan,omitempty"`
}

func (s *Server) queueDesign(w http.ResponseWriter, r *http.Request) error {
	var in QueueDesignRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	if in.Plan == nil {
		return &badInput{"queueing a brief names the plan choice"}
	}
	var item flow.QueueItem
	if err := s.write(r, func(tx *store.Tx) (err error) {
		item, err = s.Flow.QueueDesign(tx, r.PathValue("id"), in.Revision, *in.Plan)
		return
	}); err != nil {
		return err
	}
	reply(w, http.StatusOK, item)
	return nil
}

// Queue is the factory queue, front first, as of one commit.
type Queue struct {
	AsOf  time.Time        `json:"as_of"`
	Items []flow.QueueItem `json:"items"`
}

// ProposalRequest proposes a design from outside the factory. Projects
// names at least one registered project, the primary project first. Kind is
// left out for an ordinary feature, and Plan is left out to plan the work;
// neither is null.
type ProposalRequest struct {
	Title    string     `json:"title"`
	Brief    string     `json:"brief"`
	Projects []string   `json:"projects,omitempty" openapi:"nonempty"`
	Kind     KindChoice `json:"kind,omitempty"`
	Plan     PlanChoice `json:"plan"`
}

// KindChoice is the kind of work a proposal names. It is a JSON string, and
// null is refused.
type KindChoice string

// UnmarshalJSON reads a kind's name and refuses null.
func (k *KindChoice) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return errors.New("kind is a kind's name, not null; leave it out for an ordinary feature")
	}
	return json.Unmarshal(data, (*string)(k))
}

// PlanChoice is a proposal's plan choice. It is a JSON boolean, and null is
// refused.
type PlanChoice bool

// UnmarshalJSON reads a plan choice and refuses null.
func (p *PlanChoice) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return errors.New("plan is true or false, not null; leave it out to plan the work")
	}
	return json.Unmarshal(data, (*bool)(p))
}

func (s *Server) propose(w http.ResponseWriter, r *http.Request) error {
	in := ProposalRequest{Plan: true}
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	plan := bool(in.Plan)
	proposal := flow.Proposal{Title: in.Title, Brief: in.Brief, Projects: in.Projects, Kind: string(in.Kind), Plan: &plan}
	var item flow.QueueItem
	if err := s.write(r, func(tx *store.Tx) (err error) { item, err = s.Flow.Propose(tx, proposal); return }); err != nil {
		return err
	}
	reply(w, http.StatusCreated, item)
	return nil
}

func (s *Server) markReady(w http.ResponseWriter, r *http.Request) error {
	var item flow.QueueItem
	if err := s.write(r, func(tx *store.Tx) (err error) { item, err = s.Flow.MarkReady(tx, r.PathValue("id")); return }); err != nil {
		return err
	}
	reply(w, http.StatusOK, item)
	return nil
}

// MoveRequest names the place a queued design moves to by the designs on
// either side of it there. After is the design it lands behind, left out at
// the front of the queue; Before is the design it lands in front of, left
// out at the back. The move is refused when they are no longer queued next
// to each other in that order. The request is a JSON object, never null.
type MoveRequest struct {
	After  Neighbour `json:"after,omitempty" openapi:"nonempty"`
	Before Neighbour `json:"before,omitempty" openapi:"nonempty"`
}

// Neighbour is the ID of the queued design on one side of the place a move
// names. It is a JSON string; an end of the queue is named by leaving the
// neighbour out, and null and the empty string are refused.
type Neighbour string

// UnmarshalJSON reads a neighbour's design ID and refuses null and the empty
// string.
func (n *Neighbour) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return errors.New("a neighbour is a design ID, not null; leave it out to name an end of the queue")
	}
	if err := json.Unmarshal(data, (*string)(n)); err != nil {
		return err
	}
	if *n == "" {
		return errors.New("a neighbour is a design ID, not an empty string; leave it out to name an end of the queue")
	}
	return nil
}

func (s *Server) moveQueued(w http.ResponseWriter, r *http.Request) error {
	var in *MoveRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	if in == nil {
		return &badInput{"a move names its neighbours in a JSON object, not null"}
	}
	var moved Queue
	if err := s.commit(r, func(tx *store.Tx) (err error) {
		moved.AsOf = tx.Now()
		moved.Items, err = s.Flow.MoveQueued(tx, r.PathValue("id"), string(in.After), string(in.Before))
		return
	}); err != nil {
		return err
	}
	reply(w, http.StatusOK, moved)
	return nil
}

// StartQueuedRequest starts a ready design from the brief revision named.
type StartQueuedRequest struct {
	Revision int `json:"revision"`
}

// QueueStartAck names the started design and the workgroup it handed in.
type QueueStartAck struct {
	Design    string `json:"design"`
	Workgroup string `json:"workgroup"`
}

func (s *Server) startQueued(w http.ResponseWriter, r *http.Request) error {
	var in StartQueuedRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	var group string
	if err := s.write(r, func(tx *store.Tx) (err error) {
		group, err = s.Flow.StartQueued(tx, r.PathValue("id"), in.Revision, core.OwnerActor)
		return
	}); err != nil {
		return err
	}
	reply(w, http.StatusAccepted, QueueStartAck{Design: r.PathValue("id"), Workgroup: group})
	return nil
}

func (s *Server) redesign(w http.ResponseWriter, r *http.Request) error {
	var session store.Subject
	if err := s.commit(r, func(tx *store.Tx) (err error) { session, err = s.Flow.Redesign(tx, r.PathValue("id")); return }); err != nil {
		return err
	}
	reply(w, http.StatusCreated, session)
	return nil
}

// History is one page of a scope's history.
type History struct {
	Events []store.Event `json:"events"`
}

func (s *Server) history(w http.ResponseWriter, r *http.Request) error {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	var page []store.Event
	if err := s.Store.View(r.Context(), func(rd *store.Reader) (err error) {
		page, err = rd.HistoryOf(r.PathValue("scope"), r.URL.Query().Get("kind"), after, limit)
		return
	}); err != nil {
		return err
	}
	if page == nil {
		page = []store.Event{}
	}
	reply(w, http.StatusOK, History{Events: page})
	return nil
}

// Documents lists a scope's documents.
type Documents struct {
	Documents []store.Document `json:"documents"`
}

func (s *Server) documents(w http.ResponseWriter, r *http.Request) error {
	var index []store.Document
	if err := s.Store.View(r.Context(), func(rd *store.Reader) (err error) {
		index, err = rd.DocumentIndex(r.PathValue("scope"))
		return
	}); err != nil {
		return err
	}
	if index == nil {
		index = []store.Document{}
	}
	reply(w, http.StatusOK, Documents{Documents: index})
	return nil
}

func (s *Server) document(w http.ResponseWriter, r *http.Request) error {
	revision, _ := strconv.Atoi(r.URL.Query().Get("revision"))
	var d store.Document
	if err := s.Store.View(r.Context(), func(rd *store.Reader) (err error) {
		d, err = rd.Document(r.PathValue("scope"), r.PathValue("path"), revision)
		return
	}); err != nil {
		return err
	}
	reply(w, http.StatusOK, d)
	return nil
}

// DocumentRequest writes a document revision. Revision is the revision the
// writer read, 0 for a document that does not exist yet.
type DocumentRequest struct {
	Content  string `json:"content"`
	Revision int    `json:"revision"`
}

func (s *Server) putDocument(w http.ResponseWriter, r *http.Request) error {
	var in DocumentRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	var d store.Document
	err := s.write(r, func(tx *store.Tx) (err error) {
		d, err = s.Flow.WriteDocument(tx, r.PathValue("scope"), r.PathValue("path"), in.Content, in.Revision)
		return err
	})
	if err != nil {
		return err
	}
	d.Content = ""
	reply(w, http.StatusOK, d)
	return nil
}

func (s *Server) blob(w http.ResponseWriter, r *http.Request) error {
	data, err := s.Store.Blob(r.PathValue("scope") + "/" + r.PathValue("name"))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write(data)
	return nil
}

// PauseReply says whether the factory is paused.
type PauseReply struct {
	Paused bool `json:"paused"`
}

func (s *Server) pause(w http.ResponseWriter, r *http.Request) error {
	if err := s.SetPaused(r.Context(), true); err != nil {
		return err
	}
	reply(w, http.StatusOK, PauseReply{Paused: true})
	return nil
}

func (s *Server) resume(w http.ResponseWriter, r *http.Request) error {
	if err := s.SetPaused(r.Context(), false); err != nil {
		return err
	}
	reply(w, http.StatusOK, PauseReply{Paused: false})
	return nil
}

// Clients lists the machines that run sessions. Limit is the most sessions
// the service runs at once: the machines' slots together, capped by
// capacity.turns.
type Clients struct {
	Clients []fleet.Status `json:"clients"`
	Limit   int            `json:"limit"`
}

func (s *Server) clients(w http.ResponseWriter, _ *http.Request) error {
	reply(w, http.StatusOK, Clients{Clients: s.Fleet.Clients(), Limit: s.Scheduler.Limit()})
	return nil
}

// ConnectReply names the connected client.
type ConnectReply struct {
	Client string `json:"client"`
}

func (s *Server) clientConnect(w http.ResponseWriter, r *http.Request) error {
	var in fleet.ConnectRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	s.connectMu.Lock()
	defer s.connectMu.Unlock()
	id, err := s.Fleet.Connect(in)
	if err != nil {
		return err
	}
	status := fleet.Status{Name: id, Identity: in.Identity, Slots: in.Slots, Sandbox: in.Sandbox, BuilderHost: in.BuilderHost}
	if err := s.write(r, func(tx *store.Tx) error { return tx.AdvertiseBuilder(id, status.Native()) }); err != nil {
		return err
	}
	reply(w, http.StatusOK, ConnectReply{Client: id})
	return nil
}

func (s *Server) clientRenew(w http.ResponseWriter, r *http.Request) error {
	if err := s.Fleet.Renew(r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) clientClaim(w http.ResponseWriter, r *http.Request) error {
	wait, err := time.ParseDuration(r.URL.Query().Get("wait"))
	if err != nil || wait <= 0 || wait > time.Minute {
		wait = 25 * time.Second
	}
	offer, err := s.Fleet.Claim(r.Context(), r.PathValue("id"), wait)
	if err != nil {
		return err
	}
	if offer == nil {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	reply(w, http.StatusOK, offer)
	return nil
}

func (s *Server) clientView(w http.ResponseWriter, r *http.Request) error {
	return s.Fleet.View(r.PathValue("id"), r.PathValue("turn"), w)
}

func (s *Server) clientReturn(w http.ResponseWriter, r *http.Request) error {
	if err := s.Fleet.Return(r.PathValue("id"), r.PathValue("turn"), r); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ToolRequest is one tool call: the tool's name and its input.
type ToolRequest struct {
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// ToolReply is the text the agent reads from a tool call.
type ToolReply struct {
	Text string `json:"text"`
}

func (s *Server) clientTool(w http.ResponseWriter, r *http.Request) error {
	var in ToolRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	text, err := s.Fleet.Tool(r.Context(), r.PathValue("id"), r.PathValue("turn"), in.Name, in.Input)
	if err != nil {
		return err
	}
	reply(w, http.StatusOK, ToolReply{Text: text})
	return nil
}

func (s *Server) clientResult(w http.ResponseWriter, r *http.Request) error {
	var in fleet.Outcome
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	if err := s.Fleet.Finish(r.PathValue("id"), r.PathValue("turn"), in); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

const maxClip = 25 << 20

// Transcript is the text of a transcribed clip.
type Transcript struct {
	Text string `json:"text"`
}

func (s *Server) transcribe(w http.ResponseWriter, r *http.Request) error {
	cfg := s.Config.Transcribe
	if cfg.URL == "" {
		return &core.Refused{Reason: "dictation is not configured; set [transcribe] url"}
	}
	clip, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxClip))
	if err != nil || len(clip) == 0 {
		return &badInput{"send one audio clip of at most 25 MiB as the request body"}
	}
	var form bytes.Buffer
	parts := multipart.NewWriter(&form)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="file"; filename="clip.webm"`)
	header.Set("Content-Type", firstNonEmpty(r.Header.Get("Content-Type"), "audio/webm"))
	file, err := parts.CreatePart(header)
	if err != nil {
		return err
	}
	file.Write(clip)
	if cfg.Model != "" {
		parts.WriteField("model", cfg.Model)
	}
	parts.WriteField("response_format", "json")
	parts.Close()
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL, &form)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", parts.FormDataContentType())
	if key := os.Getenv(cfg.APIKeyEnv); cfg.APIKeyEnv != "" && key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	client := s.http
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return &core.Refused{Reason: "the transcription service did not answer"}
	}
	defer resp.Body.Close()
	var out struct {
		Text string `json:"text"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out) != nil {
		return &core.Refused{Reason: fmt.Sprintf("the transcription service answered HTTP %d", resp.StatusCode)}
	}
	reply(w, http.StatusOK, Transcript{Text: strings.TrimSpace(out.Text)})
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

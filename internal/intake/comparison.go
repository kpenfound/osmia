package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kinds"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/projectstore"
	"github.com/kpenfound/osmia/internal/trace"
)

// StartBoth pins one reviewed brief before independently starting its attempts.
// Kitchen connection, preparation and capacity never gate the workgroup.
func (s *Controller) StartBoth(ctx context.Context, store *state.Store, design string, req api.DesignKitchenRequest) (state.Comparison, *APIError) {
	if req.Operation == "" || req.BriefRevision < 1 {
		return state.Comparison{}, &APIError{Code: Validation, Message: "operation and reviewed brief revision are required"}
	}
	input, err := json.Marshal(struct {
		Design  string
		Request api.DesignKitchenRequest
	}{design, req})
	if err != nil {
		return state.Comparison{}, kitchenError(err)
	}
	s.HandInMu.Lock()
	defer s.HandInMu.Unlock()
	id := state.ComparisonIdentity(config.WorkstreamID(design))
	pin, err := store.ComparisonSubmission(ctx, id, input)
	if err == nil {
		return pin, nil
	}
	if !errors.Is(err, state.ErrNotFound) {
		return pin, kitchenError(err)
	}
	project, origin, repo, refusal := s.DesignTrace(design)
	if refusal != nil {
		return pin, refusal
	}
	lock := DesignLock(repo, origin)
	if !lock.TryLock() {
		return pin, &APIError{Code: Conflict, Message: "the design session is busy; retry when its turn ends"}
	}
	defer lock.Unlock()
	thread, err := repo.DesignerThread(origin)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return pin, kitchenError(err)
	}
	earlier, err := earlierDesignThread(repo, origin)
	if err != nil {
		return pin, kitchenError(err)
	}
	if UnfinishedSessionTurn(thread) || UnfinishedSessionTurn(earlier) {
		return pin, &APIError{Code: Conflict, Message: "the design session is busy; retry when its turn ends"}
	}
	brief, revision, err := LatestDesignBrief(repo, origin)
	if err != nil {
		return pin, kitchenError(err)
	}
	if revision != req.BriefRevision {
		return pin, &APIError{Code: Conflict, Message: "the brief has changed; read the latest brief before starting Both"}
	}
	if brief.NewProject != nil {
		return pin, &APIError{Code: Validation, Message: "Both is available only for existing owner-owned repositories; choose a single action for a new repository"}
	}
	if strings.TrimSpace(brief.Content) == "" {
		return pin, &APIError{Code: Validation, Message: "draft a brief before starting Both"}
	}
	if refusal := s.ValidateProjects(ctx, brief.Projects); refusal != nil {
		return pin, refusal
	}
	kind, err := kinds.Normalize(brief.Kind)
	if err != nil {
		return pin, &APIError{Code: Validation, Message: err.Error()}
	}
	if err := briefKind(DesignBriefRecord{Kind: kind}).CheckBrief(len(brief.Projects), false); err != nil {
		return pin, &APIError{Code: Validation, Message: err.Error()}
	}
	if _, err := store.Kitchen(ctx, req.Kitchen); err != nil {
		return pin, kitchenError(err)
	}
	owner, err := s.RepositoryOwner(ctx)
	if err != nil {
		return pin, &APIError{Code: Conflict, Message: "cannot verify repository ownership: " + err.Error()}
	}
	selections := make([]state.ProjectSelection, 0, len(brief.Projects))
	for _, project := range brief.Projects {
		settings, revision, err := projectstore.Open(s.Current().Root).Load(s.Current(), "", project)
		if err != nil {
			return pin, kitchenError(err)
		}
		namespace, _, valid := strings.Cut(settings.Project.Upstream, "/")
		if !valid || owner == "" || !strings.EqualFold(namespace, owner) || !strings.EqualFold(settings.Project.PushRepository(), settings.Project.Upstream) {
			return pin, &APIError{Code: Validation, Message: "Both requires repositories owned by the authenticated owner and cannot target contributor or fork repositories"}
		}
		selections = append(selections, state.ProjectSelection{Project: project, Repository: settings.Project.Upstream, SettingsRevision: revision.Number})
	}
	stream := DesignWorkgroupStream(project, origin)
	streams, err := repo.Workstreams()
	if err != nil {
		return pin, kitchenError(err)
	}
	if slices.Contains(streams, stream) {
		if _, found, err := DesignStartIntentOf(repo, stream); err != nil {
			return pin, kitchenError(err)
		} else if found {
			return pin, &APIError{Code: Conflict, Message: "this design already started a workgroup; Both must pin its owner-review hold before work starts"}
		}
	}
	transcript, err := DesignTranscript(repo, origin)
	if err != nil {
		return pin, kitchenError(err)
	}
	at := s.Now()
	handed := trace.Document{Header: OwnerHeader(HandedDocument, project, stream, DesignStartTransition, at), Path: DesignBriefPath,
		Content: strings.TrimRight(brief.Content, "\n") + "\n" + DesignTranscriptHeading + transcript, Source: "design:" + string(origin)}
	handed.Schema = "osmia.trace.document"
	intent := DesignStartIntent{Comparison: id, BriefRevision: revision, Kind: kind, Projects: brief.Projects, Handed: handed}
	body, err := json.Marshal(intent)
	if err != nil {
		return pin, kitchenError(err)
	}
	operation := state.OperationID("both-order:" + id)
	designPin := state.DesignPin{Project: project, Session: string(origin), BriefRevision: revision}
	pin = state.Comparison{ID: id, Design: designPin, Kitchen: req.Kitchen, OrderOperation: operation, Order: state.OrderIdentity(operation),
		Workstream: stream, Request: state.Request{Text: brief.Content, Projects: selections, Design: &designPin}, WorkgroupIntent: body, PinnedAt: at}
	if err := store.PinComparison(ctx, input, pin); err != nil {
		return pin, kitchenError(err)
	}
	if err := s.Step("both-pinned"); err != nil {
		return pin, kitchenError(err)
	}
	return pin, nil
}

// ResumeBoth retries each independent start from durable intent without rereading design.
func (s *Controller) ResumeBoth(ctx context.Context, store *state.Store, pin state.Comparison) (workgroupError, kitchenFailure string) {
	if refusal := s.resumeComparedWorkgroup(ctx, pin); refusal != nil {
		workgroupError = refusal.Message
	}
	if _, err := store.CreateOrder(ctx, pin.OrderOperation, pin.Kitchen, pin.Request); err != nil {
		kitchenFailure = err.Error()
	} else if err := s.Step("both-kitchen-accepted"); err != nil {
		kitchenFailure = err.Error()
	}
	return
}

func (s *Controller) resumeComparedWorkgroup(ctx context.Context, pin state.Comparison) *APIError {
	repo, err := s.Repository(pin.Design.Project)
	if err != nil {
		return kitchenError(err)
	}
	if existing, found, err := DesignStartIntentOf(repo, pin.Workstream); err == nil && found && existing.Comparison == pin.ID {
		if feature, err := repo.Workflow(pin.Workstream, trace.FeatureSubject); err == nil && feature.Value != "" {
			return nil
		}
	}
	lock := DesignLock(repo, pin.Workstream)
	if !lock.TryLock() {
		return &APIError{Code: Conflict, Message: "workgroup recovery is in progress; retry to read its result"}
	}
	defer lock.Unlock()
	var intent DesignStartIntent
	if err := json.Unmarshal(pin.WorkgroupIntent, &intent); err != nil {
		return kitchenError(err)
	}
	streams, err := repo.Workstreams()
	if err != nil {
		return kitchenError(err)
	}
	if !slices.Contains(streams, pin.Workstream) {
		backend, err := s.NewWorkspaces(ctx, s.About(repo))
		if err != nil {
			return kitchenError(err)
		}
		if err := repo.CreateWorkstreamOn(ctx, pin.Workstream, backend.Backend, pin.PinnedAt, OwnerActor); err != nil {
			return kitchenError(err)
		}
	}
	existing, found, err := DesignStartIntentOf(repo, pin.Workstream)
	if err != nil {
		return kitchenError(err)
	}
	if found {
		if existing.Comparison != pin.ID {
			return &APIError{Code: Conflict, Message: "the workgroup has another start intent"}
		}
	} else {
		h := OwnerHeader(DesignStartIntentDocument, pin.Design.Project, pin.Workstream, DesignStartTransition, pin.PinnedAt)
		h.Schema = "osmia.trace.document"
		if err := repo.RecordDocuments(ctx, []trace.Document{{Header: h, Path: "tools/design-start.json", Content: string(pin.WorkgroupIntent)}}); err != nil {
			return kitchenError(err)
		}
	}
	if err := s.Step("both-workgroup-pinned"); err != nil {
		return kitchenError(err)
	}
	feature, err := repo.Workflow(pin.Workstream, trace.FeatureSubject)
	if err != nil {
		return kitchenError(err)
	}
	if feature.Value != "" {
		return nil
	}
	_, refusal := s.startPinnedWorkgroup(ctx, pin.Design.Project, repo, pin.Workstream, intent)
	if refusal != nil {
		return refusal
	}
	if err := s.Step("both-workgroup-started"); err != nil {
		return kitchenError(err)
	}
	return nil
}

// ValidateComparisonDecision checks explicit owner intent without scoring attempts.
func ValidateComparisonDecision(req api.ComparisonDecisionRequest) error {
	if req.Operation == "" || req.Revision < 0 {
		return fmt.Errorf("operation and current decision revision are required")
	}
	switch req.Preference {
	case "", "workgroup", "kitchen", "neither":
	default:
		return fmt.Errorf("preference must be workgroup, kitchen or neither")
	}
	if req.Preference != "" && strings.TrimSpace(req.Reason) == "" {
		return fmt.Errorf("record a reason for your preference")
	}
	if strings.TrimSpace(req.Synthesis) != "" {
		if req.Target != "workgroup" && req.Target != "kitchen" {
			return fmt.Errorf("choose the attempt to receive the synthesis request")
		}
	} else if req.Target != "" {
		return fmt.Errorf("write the synthesis request")
	}
	if req.Preference == "" && strings.TrimSpace(req.Synthesis) == "" {
		return fmt.Errorf("record a preference or request synthesis")
	}
	return nil
}

func (s *Controller) comparedDesignStart(ctx context.Context, raw string, requests []DesignStartRequest) (DesignStartResponse, bool, *APIError) {
	if s.KitchenStore == nil {
		return DesignStartResponse{}, false, nil
	}
	pin, err := s.KitchenStore.Comparison(ctx, state.ComparisonIdentity(config.WorkstreamID(raw)))
	if errors.Is(err, state.ErrNotFound) {
		return DesignStartResponse{}, false, nil
	}
	if err != nil {
		return DesignStartResponse{}, false, kitchenError(err)
	}
	if len(requests) > 0 && requests[0].BriefRevision != nil && *requests[0].BriefRevision != pin.Design.BriefRevision {
		return DesignStartResponse{}, true, &APIError{Code: Conflict, Message: "Both is already pinned to another brief revision"}
	}
	if refusal := s.resumeComparedWorkgroup(ctx, pin); refusal != nil {
		return DesignStartResponse{}, true, refusal
	}
	return DesignStartResponse{Project: pin.Design.Project, Workstream: pin.Workstream, State: HandedState, Handed: DesignBriefPath, Source: "design:" + pin.Design.Session}, true, nil
}

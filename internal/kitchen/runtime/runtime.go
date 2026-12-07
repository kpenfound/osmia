package runtime

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/home"
	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	"github.com/kpenfound/osmia/internal/kitchen/notes"
	"github.com/kpenfound/osmia/internal/kitchen/skills"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

// Options connects local prerequisites; admission and reconciliation remain caller responsibilities.
type Options struct {
	Directory   string
	Workspaces  *workspace.Manager
	Environment *home.Environment
	Skills      *skills.Consumer
	Journal     *transport.Journal
}

// Runtime persists execution independently from a server connection or worker lease.
type Runtime struct{ options Options }

// Open selects local bookkeeping without launching or reconciling any chef.
func Open(options Options) (*Runtime, error) {
	if err := localstate.Direct(options.Directory); err != nil {
		return nil, err
	}
	if options.Workspaces == nil || options.Environment == nil || options.Skills == nil || options.Journal == nil {
		return nil, errors.New("runtime requires workspaces, prepared home, skills consumer and transport journal")
	}
	rel, err := filepath.Rel(options.Environment.Home, options.Directory)
	if err != nil || rel == "." || filepath.IsLocal(rel) {
		return nil, errors.New("runtime bookkeeping must be outside the shared home")
	}
	return &Runtime{options: options}, nil
}

func (r *Runtime) update(order state.OrderID, change func(*Record) error) error {
	f, err := localstate.Open(r.options.Directory, "record:"+string(order))
	if err != nil {
		return err
	}
	defer f.Close()
	var record Record
	if err := f.Load(&record); err != nil {
		return err
	}
	if err := change(&record); err != nil {
		return err
	}
	return f.Save(record)
}

// Read returns retained evidence without treating stale observations as current liveness.
func (r *Runtime) Read(order state.OrderID) (Record, error) {
	f, err := localstate.Open(r.options.Directory, "record:"+string(order))
	if err != nil {
		return Record{}, err
	}
	defer f.Close()
	var record Record
	err = f.Load(&record)
	if err == nil && record.Order == "" {
		err = state.ErrNotFound
	}
	return record, err
}

// Prepare establishes one lead and independent repositories without invoking a backend.
func (r *Runtime) Prepare(ctx context.Context, order state.Order, backend string) (Record, error) {
	if order.ID == "" || order.Conversation == "" || order.Request.Text == "" || (backend != "claude" && backend != "codex") {
		return Record{}, errors.New("preparation requires a pinned order, conversation and supported backend")
	}
	w, err := r.options.Workspaces.Prepare(ctx, order.ID, order.Request.Projects)
	if err != nil {
		return Record{}, err
	}
	rel, err := filepath.Rel(w.Directory, r.options.Directory)
	if err != nil || rel == "." || filepath.IsLocal(rel) {
		return Record{}, errors.New("runtime bookkeeping must be outside the execution directory")
	}
	notesDir, err := notes.Initialize(r.options.Environment.Home)
	if err != nil {
		return Record{}, err
	}
	task := order.Request.Text + "\n\nCreate and maintain useful pull requests through review as appropriate. Only the owner merges pull requests. Repository instructions apply."
	err = r.update(order.ID, func(record *Record) error {
		if record.Order != "" {
			originalConversation, originalTask := record.Conversation, record.Task
			if len(record.Originals) > 0 {
				originalConversation, originalTask = record.Originals[0].Conversation, record.Originals[0].Task
			}
			if originalConversation != order.Conversation || record.Backend != backend || originalTask != task || !reflect.DeepEqual(record.Workspace, w) {
				return state.ErrConflict
			}
			return nil
		}
		*record = Record{Order: order.ID, Conversation: order.Conversation, Backend: backend, Workspace: w, Task: task, NotesIndex: filepath.Join(notesDir, "index.md"), Phase: Prepared}
		at := time.Now().UTC()
		commits := make([]state.StartingCommit, 0, len(w.Clones))
		for _, c := range w.Clones {
			commits = append(commits, state.StartingCommit{Project: c.Selection.Project, Repository: c.Selection.Repository, Commit: c.StartingCommit})
		}
		observation := Observation{ID: "workspace-prepared", At: at, Kind: "workspace-prepared"}
		upload := state.Event{ID: state.EventID(w.Lead + ":workspace-prepared"), At: at, Observation: &state.ExecutionObservation{
			Conversation: order.Conversation, Kind: observation.Kind, StartingCommits: commits, Source: state.Provenance{Source: "local-git", ObservedAt: at},
		}}
		record.Events = append(record.Events, Event{Observation: observation, Upload: upload})
		return nil
	})
	if err != nil {
		return Record{}, err
	}
	return r.Read(order.ID)
}

// Start synchronizes the intended approved skills before a new chef's launch.
// It performs no scheduling, automatic retries, replacement or transcript replay.
func (r *Runtime) Start(ctx context.Context, order state.OrderID, request skills.Request, backend Backend) (Submission, error) {
	return r.invoke(ctx, order, request, backend, "start", "", nil)
}

// Resume submits ordinary new input to the existing native conversation.
// The caller must reconcile processes, delivery and side effects and apply current admission first.
func (r *Runtime) Resume(ctx context.Context, order state.OrderID, message string, backend Backend) (Submission, error) {
	return r.invoke(ctx, order, skills.Request{}, backend, "resume", message, nil)
}

func (r *Runtime) invoke(ctx context.Context, order state.OrderID, request skills.Request, backend Backend, mode, message string, authorize Authorizer) (Submission, error) {
	lock, err := localstate.TryOpen(r.options.Directory, "invocation:"+string(order))
	if err != nil {
		return Submission{Acceptance: NotStarted, Evidence: "another local invocation owns dispatch"}, err
	}
	defer lock.Close()
	record, err := r.Read(order)
	if err != nil {
		return Submission{Acceptance: NotStarted, Evidence: "local execution record unavailable"}, err
	}
	noStart := func(reason string) (Submission, error) {
		return Submission{Acceptance: NotStarted, Evidence: reason}, errors.New(reason)
	}
	if record.RemovalStarted || record.Removed {
		return noStart("workspace removal has begun; reconcile cleanup or create a linked order")
	}
	if backend == nil || backend.Name() != record.Backend {
		return noStart("backend unavailable")
	}
	if record.Admission != "" {
		return noStart("admission intent requires reconciliation before another invocation")
	}
	if (record.Attempt.ID != "" && record.Attempt.Submission.Acceptance == Unknown) || record.Phase == Uncertain || record.Phase == Running {
		return noStart("existing execution requires reconciliation before submission")
	}
	if mode == "start" && record.Begun {
		return noStart("lead already accepted work; retain the existing conversation")
	}
	if mode == "resume" && (!record.Begun || record.NativeSession == "" || record.Phase != Quiet) {
		return noStart("native conversation is not eligible for resume; reconcile retained state")
	}
	for _, stop := range record.Stops {
		if stop.Result.Stage != "confirmed" {
			return noStart("stop request remains unresolved")
		}
	}
	if mode == "start" && (request.Home != r.options.Environment.Home || !reflect.DeepEqual(request.Environment, r.options.Environment)) {
		return noStart("skills preparation must use the runtime's designated home and environment")
	}
	if _, err := r.options.Environment.BackendCommand(ctx, record.Backend, record.Workspace.Directory, nil); err != nil {
		return noStart(err.Error())
	}
	if err := ProcessCapability(); err != nil {
		return noStart(err.Error())
	}
	var result Submission
	launch := func(preparation *skills.Attempt) error {
		if err := ctx.Err(); err != nil {
			result = Submission{Acceptance: NotStarted, Evidence: "cancelled before backend invocation"}
			return err
		}
		id, err := localstate.Name()
		if err != nil {
			return err
		}
		if preparation != nil {
			if err := r.update(order, func(current *Record) error { current.Skills = preparation; return nil }); err != nil {
				return err
			}
		}
		if authorize != nil {
			if err := r.update(order, func(current *Record) error { current.Admission = id; return nil }); err != nil {
				return err
			}
			if err := authorize(ctx, order, id); err != nil {
				result = Submission{Acceptance: NotStarted, Evidence: "current admission refused backend launch"}
				clearErr := r.update(order, func(current *Record) error {
					if current.Admission == id {
						current.Admission = ""
						current.UnsubmittedAdmission = &Attempt{ID: id, At: time.Now().UTC(), Submission: Submission{Acceptance: NotStarted, Evidence: "Admission did not reach the local backend invocation boundary"}}
					}
					return nil
				})
				return errors.Join(err, clearErr)
			}
		}
		at := time.Now().UTC()
		err = r.update(order, func(current *Record) error {
			for _, stop := range current.Stops {
				if stop.Result.Stage != "confirmed" {
					return errors.New("stop request arrived during preparation; backend launch is held")
				}
			}
			if current.Attempt.ID != "" {
				current.History = append(current.History, current.Attempt)
			}
			current.Admission = ""
			current.Attempt = Attempt{ID: id, Mode: mode, Input: message, Conversation: record.Conversation, At: at, Submission: Submission{Acceptance: Unknown, Evidence: "backend invocation may be accepted; reconcile before retrying"}}
			current.Phase = Uncertain
			if preparation != nil {
				current.Skills = preparation
				o := Observation{ID: "skills-prepared", At: at, Kind: "skills-prepared"}
				provenance := state.Provenance{Source: preparation.Identity.Source.Repository, Revision: preparation.Identity.Source.Revision, Artifact: preparation.Identity.ArtifactRef, ObservedAt: at}
				upload := state.Event{ID: state.EventID(id + ":" + o.ID), At: at, Observation: &state.ExecutionObservation{
					Conversation: current.Conversation, Kind: o.Kind, Skills: &provenance, Source: state.Provenance{Source: "approved-skills-consumer", ObservedAt: at},
				}}
				current.Events = append(current.Events, Event{Attempt: id, Observation: o, Upload: upload})
			}
			return nil
		})
		if err != nil {
			result = Submission{Acceptance: NotStarted, Evidence: "dispatch did not reach backend invocation"}
			return err
		}
		input := Launch{Task: record.Task, Directory: record.Workspace.Directory, Repositories: repositories(record.Workspace), NotesIndex: record.NotesIndex, SessionName: record.Workspace.Lead, NativeSession: record.NativeSession, Environment: r.options.Environment}
		if mode == "resume" {
			input.Task = message
		}
		observer := func(observation Observation) error { return r.Observe(order, id, observation) }
		var callErr error
		if mode == "resume" {
			result, callErr = backend.Resume(ctx, input, observer)
		} else {
			result, callErr = backend.Start(ctx, input, observer)
		}
		result = normalize(result)
		persistErr := r.update(order, func(current *Record) error {
			if current.Attempt.ID != id {
				return state.ErrConflict
			}
			for _, event := range current.Events {
				if event.Attempt == id && (event.Observation.Kind == state.TurnStarted || event.Observation.Kind == state.TurnEnded || event.Observation.Kind == Narration) && result.Acceptance == NotStarted {
					result = Submission{Acceptance: Unknown, Evidence: "backend no-start claim conflicts with observed execution"}
				}
			}
			current.Attempt.Submission = result
			if result.Acceptance != NotStarted && result.NativeSession != "" {
				current.NativeSession = result.NativeSession
			}
			if result.Process != nil {
				rememberProcess(current, *result.Process)
			}
			switch result.Acceptance {
			case Accepted:
				current.Begun = true
			case NotStarted:
				current.Phase = record.Phase
			case Unknown:
				current.Phase = Uncertain
			}
			return nil
		})
		if persistErr != nil {
			result.Acceptance = Unknown
			result.Evidence = "backend outcome could not be persisted; reconcile before retrying"
		}
		return errors.Join(callErr, persistErr)
	}
	if mode == "start" {
		result = Submission{Acceptance: NotStarted, Evidence: "skills preparation did not admit the backend"}
		err = r.options.Skills.WithPrepared(ctx, request, func(a skills.Attempt) error { return launch(&a) })
	} else {
		err = launch(nil)
	}
	return result, err
}

func normalize(s Submission) Submission {
	if s.Acceptance != NotStarted && s.Acceptance != Accepted {
		s.Acceptance = Unknown
	}
	if s.Evidence == "" {
		s.Acceptance = Unknown
		s.Evidence = "submission evidence is incomplete; reconcile before retrying"
	}
	if s.ResumeUnavailable && s.Acceptance != NotStarted {
		s.ResumeUnavailable = false
	}
	return s
}

func rememberProcess(r *Record, p Process) {
	for _, old := range r.Processes {
		if old.Identity == p.Identity {
			return
		}
	}
	r.Processes = append(r.Processes, p)
}

// Observe commits external evidence locally before optional transport buffering.
// A bare process exit never manufactures a turn end or safe replay permission.
func (r *Runtime) Observe(order state.OrderID, attempt string, o Observation) error {
	if o.ID == "" || o.At.IsZero() || o.Kind == "" || (o.Kind == Narration && strings.TrimSpace(o.Text) == "") {
		return errors.New("observation requires stable identity, time and kind")
	}
	return r.update(order, func(current *Record) error {
		if current.Order == "" {
			return state.ErrNotFound
		}
		for _, event := range current.Events {
			if event.Attempt == attempt && event.Observation.ID == o.ID {
				if !reflect.DeepEqual(event.Observation, o) {
					return state.ErrConflict
				}
				return nil
			}
		}
		currentAttempt := current.Attempt.ID == attempt
		if !currentAttempt && !slices.ContainsFunc(current.History, func(a Attempt) bool { return a.ID == attempt }) {
			return errors.New("observation does not belong to a retained invocation")
		}
		if currentAttempt && o.NativeSession != "" {
			current.NativeSession = o.NativeSession
		}
		if o.Process != nil {
			rememberProcess(current, *o.Process)
		}
		if currentAttempt {
			switch o.Kind {
			case ProcessStarted, state.TurnStarted:
				current.Phase = Running
			case state.TurnEnded:
				current.Phase = Quiet
				current.Begun = true
			case ExecutionUncertain:
				current.Phase = Uncertain
			case ProcessExited:
				if current.Phase != Quiet {
					current.Phase = Uncertain
				}
			}
		}
		source := state.Provenance{Source: current.Backend + "-cli", ObservedAt: o.At}
		upload := state.Event{ID: state.EventID(attempt + ":" + o.ID), At: o.At, Observation: &state.ExecutionObservation{
			Invocation: attempt, Conversation: current.Conversation, Kind: o.Kind, Text: o.Text, Error: o.Error, Cost: o.Cost, ProviderReset: o.ProviderReset, Model: o.Model, Source: source,
		}}
		if o.Kind == Narration {
			upload.Observation = nil
			upload.Message = &state.Message{Conversation: current.Conversation, Author: state.Chef, Text: o.Text}
		}
		current.Events = append(current.Events, Event{Attempt: attempt, Observation: o, Upload: upload})
		return nil
	})
}

// Flush copies retained observations into the durable transport journal.
// Repetition is safe after a crash between buffering and acknowledgement.
func (r *Runtime) Flush(ctx context.Context, order state.OrderID) error {
	record, err := r.Read(order)
	if err != nil {
		return err
	}
	for _, event := range record.Events {
		if err := r.options.Journal.Buffer(ctx, transport.Upload{Order: order, Event: event.Upload}); err != nil {
			return err
		}
	}
	directories := make([]string, 0, len(record.Workspace.Clones))
	for _, clone := range record.Workspace.Clones {
		directories = append(directories, clone.Directory)
	}
	status := record.Phase
	if record.Attempt.ID != "" && record.Attempt.Submission.Acceptance == Unknown {
		status = Uncertain
	}
	return r.options.Journal.PutExecution(ctx, transport.LocalExecution{
		Execution: transport.Execution{Invocation: record.Attempt.ID, Order: order, Conversation: record.Conversation, Status: string(status), ObservedAt: latest(record)},
		Session:   record.NativeSession, Directories: directories,
	})
}

func latest(record Record) time.Time {
	at := record.Attempt.At
	for _, event := range record.Events {
		if event.Observation.At.After(at) {
			at = event.Observation.At
		}
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return at
}

func repositories(w workspace.Record) []Repository {
	out := make([]Repository, 0, len(w.Clones))
	for _, c := range w.Clones {
		out = append(out, Repository{Directory: c.Directory, Repository: c.Selection.Repository, StartingCommit: c.StartingCommit, Branch: c.Branch})
	}
	return out
}

// Authorizer checks current server controls immediately before a backend invocation.
type Authorizer func(context.Context, state.OrderID, string) error

// StartAdmitted prepares skills and requests fresh admission immediately before launch.
func (r *Runtime) StartAdmitted(ctx context.Context, order state.OrderID, request skills.Request, backend Backend, authorize Authorizer) (Submission, error) {
	if authorize == nil {
		return Submission{Acceptance: NotStarted, Evidence: "admission unavailable"}, errors.New("admission unavailable")
	}
	return r.invoke(ctx, order, request, backend, "start", "", authorize)
}

// ResumeAdmitted requests fresh admission for input to the continuing native conversation.
func (r *Runtime) ResumeAdmitted(ctx context.Context, order state.OrderID, message string, backend Backend, authorize Authorizer) (Submission, error) {
	if authorize == nil {
		return Submission{Acceptance: NotStarted, Evidence: "admission unavailable"}, errors.New("admission unavailable")
	}
	return r.invoke(ctx, order, skills.Request{}, backend, "resume", message, authorize)
}

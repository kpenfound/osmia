package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/backend/claude"
	"github.com/kpenfound/osmia/internal/kitchen/backend/codex"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/home"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	"github.com/kpenfound/osmia/internal/kitchen/retention"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/skills"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

type kitchenExecution struct {
	env       *home.Environment
	runtime   *kr.Runtime
	skills    *skills.Consumer
	supplier  kitchenSupplierConfig
	journal   *transport.Journal
	directory string
	backend   string
	backends  map[string]kr.Backend
	gateway   control.Gateway
	log       *slog.Logger
	mu        sync.Mutex
	busy      map[state.OrderID]bool
	tasks     sync.WaitGroup
}

func openKitchenExecution(o Options, directory string, journal *transport.Journal) (*kitchenExecution, error) {
	account, err := user.Current()
	if err != nil {
		return nil, errors.New("cannot establish the personal home")
	}
	launcher, err := os.Executable()
	if err != nil {
		return nil, err
	}
	env, err := home.Prepare(home.Options{Home: o.KitchenHome, PersonalHome: account.HomeDir, Environ: os.Environ(), Launcher: launcher})
	if err != nil {
		return nil, err
	}
	backend := o.KitchenBackend
	if backend == "" {
		backend = "claude"
	}
	if backend != "claude" && backend != "codex" {
		return nil, errors.New("kitchen backend must be claude or codex")
	}
	cfg, adapter, approvals, err := kitchenSupplier(o.KitchenSkillsConfig)
	if err != nil {
		return nil, err
	}
	consumer, err := skills.Open(filepath.Join(directory, "skills"), adapter, approvals)
	if err != nil {
		return nil, err
	}
	workspaces, err := workspace.Open(filepath.Join(directory, "repositories"), filepath.Join(directory, "workspaces"), env)
	if err != nil {
		return nil, err
	}
	runtime, err := kr.Open(kr.Options{Directory: filepath.Join(directory, "execution"), Environment: env, Workspaces: workspaces, Skills: consumer, Journal: journal})
	if err != nil {
		return nil, err
	}
	claudeDir, codexDir := filepath.Join(directory, "claude"), filepath.Join(directory, "codex")
	for _, dir := range []string{claudeDir, codexDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	logger := o.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &kitchenExecution{env: env, runtime: runtime, skills: consumer, supplier: cfg, journal: journal,
		directory: filepath.Join(directory, "delivery"), backend: backend,
		backends: map[string]kr.Backend{"claude": &claude.Backend{Directory: claudeDir}, "codex": &codex.Backend{OutputDirectory: codexDir}},
		log:      logger, busy: map[state.OrderID]bool{}}, nil
}

func (k *kitchenExecution) capabilities(ctx context.Context) ([]transport.Capability, error) {
	report := k.env.Inspect(ctx, k.env.Home)
	caps := []transport.Capability{{Name: "home", Version: k.env.Home, Available: true}}
	for _, b := range report.Backends {
		caps = append(caps, transport.Capability{Name: b.Backend, Version: b.Version, Available: b.Controls && b.Authenticated, Repair: b.Reason})
	}
	s, err := k.skills.Status(k.env.Home)
	cap := transport.Capability{Name: "skills", Available: err == nil && s.Current.State == "ready"}
	if !cap.Available {
		cap.Repair = "Skills preparation pending. Configure an approved consumer-v1 supplier and rerun the client; retain orders and shared state."
		if err == nil && s.Current.Reason != "" {
			cap.Repair = s.Current.Reason + "; " + s.Current.Repair
		}
	}
	caps = append(caps, cap)
	return caps, nil
}

func (k *kitchenExecution) request(ctx context.Context) skills.Request {
	report := k.env.Inspect(ctx, k.env.Home)
	targets := map[string]string{}
	for _, b := range report.Backends {
		targets[b.Backend] = b.Version
	}
	return skills.Request{Intent: k.supplier.Intent, Home: k.env.Home, Environment: k.env, Targets: targets}
}

func (k *kitchenExecution) startReadiness(ctx context.Context, id state.OrderID) (control.Readiness, error) {
	record, err := k.runtime.Read(id)
	if err != nil {
		return control.Readiness{}, err
	}
	_, authErr := k.env.BackendCommand(ctx, record.Backend, record.Workspace.Directory, nil)
	prepared := record.Skills != nil && record.Skills.State == "ready" && record.Skills.Identity == k.supplier.Intent.Identity
	return control.Readiness{Authenticated: authErr == nil, Prepared: prepared, Reconciled: record.Phase != kr.Uncertain}, nil
}

func (k *kitchenExecution) readiness(ctx context.Context, id state.OrderID) (control.Readiness, error) {
	ready, err := k.startReadiness(ctx, id)
	if err != nil {
		return ready, err
	}
	status, err := k.skills.Status(k.env.Home)
	ready.Prepared = err == nil && status.Current.State == "ready" && status.Current.Identity == k.supplier.Intent.Identity
	return ready, err
}

func (k *kitchenExecution) local(gateway control.Gateway) recovery.Local {
	reconciler, _ := gateway.(control.Reconciler)
	var reconcile func(context.Context, control.Reconciliation) error
	if reconciler != nil {
		reconcile = reconciler.Reconcile
	}
	return recovery.Local{Directory: k.directory, Runtime: k.runtime, Journal: k.journal, Gateway: gateway, Readiness: k.readiness, ReconcileAdmission: reconcile}
}

func (k *kitchenExecution) occupied(id state.OrderID) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.busy[id]
}

func (k *kitchenExecution) reconcile(ctx context.Context, _ *transport.Journal) error {
	executions, err := k.journal.Executions(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, execution := range executions {
		id := execution.Execution.Order
		if k.occupied(id) {
			failures = append(failures, k.runtime.Flush(ctx, id))
			continue
		}
		record, err := k.runtime.Read(id)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if record.Removed {
			continue
		}
		local := k.local(k.gateway)
		backend := k.backends[record.Backend]
		recoverer, ok := backend.(kr.Recoverer)
		if !ok {
			return errors.New("native recovery unavailable for retained backend")
		}
		inspection := recovery.Inspection{Environment: k.env, PullRequests: k.pullRequests, Session: local.SessionInspector(recoverer)}
		failures = append(failures, local.Reconcile(ctx, id, inspection.Inspect))
		record, err = k.runtime.Read(id)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		for _, stop := range record.Stops {
			envelope, err := k.journal.Envelope(ctx, "event:"+stop.ID)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			k.control(ctx, envelope)
		}
	}
	return errors.Join(failures...)
}

func (k *kitchenExecution) received(ctx context.Context) {
	envelopes, err := k.journal.Pending(ctx)
	if err != nil {
		k.log.Error("kitchen inbox unavailable", "error", err)
		return
	}
	slices.SortStableFunc(envelopes, func(a, b transport.Envelope) int {
		if a.Request != nil && b.Request == nil {
			return -1
		}
		if b.Request != nil && a.Request == nil {
			return 1
		}
		return 0
	})
	for _, envelope := range envelopes {
		if envelope.Entry != nil && envelope.Entry.Event.Control != nil {
			k.control(ctx, envelope)
		}
	}
	for _, envelope := range envelopes {
		if envelope.Entry != nil && envelope.Entry.Event.Control != nil {
			continue
		}
		k.mu.Lock()
		if k.busy[envelope.Order] {
			k.mu.Unlock()
			continue
		}
		k.busy[envelope.Order] = true
		k.mu.Unlock()
		gateway := k.gateway
		k.tasks.Add(1)
		go func() {
			defer k.tasks.Done()
			defer func() { k.mu.Lock(); delete(k.busy, envelope.Order); k.mu.Unlock() }()
			if err := k.deliver(ctx, envelope, gateway); err != nil && ctx.Err() == nil {
				k.log.Warn("kitchen work held; retained for reconciliation or repair", "order", envelope.Order, "error", err)
			}
		}()
	}
}

func (k *kitchenExecution) deliver(ctx context.Context, envelope transport.Envelope, gateway control.Gateway) error {
	if envelope.Request == nil {
		record, err := k.runtime.Read(envelope.Order)
		if err != nil {
			return err
		}
		if !record.Begun && record.ReplacementEvidence != "" {
			_, err := k.start(ctx, envelope.Order, gateway, k.backends[record.Backend])
			return err
		}
		return k.local(gateway).Deliver(ctx, envelope, k.backends[record.Backend])
	}
	record, err := k.runtime.Read(envelope.Order)
	if errors.Is(err, state.ErrNotFound) {
		record, err = k.runtime.Prepare(ctx, *envelope.Request, k.backend)
	}
	if err != nil {
		return err
	}
	if record.Begun {
		if record.Attempt.Submission.Acceptance == kr.Accepted {
			return k.journal.MarkHandled(ctx, envelope.ID)
		}
		return recovery.ErrHeld
	}
	if err := k.runtime.Flush(ctx, envelope.Order); err != nil {
		return err
	}
	result, runErr := k.start(ctx, envelope.Order, gateway, k.backends[record.Backend])
	if result.Acceptance == kr.Accepted {
		return errors.Join(runErr, k.journal.MarkHandled(ctx, envelope.ID))
	}
	return runErr
}

func (k *kitchenExecution) start(ctx context.Context, id state.OrderID, gateway control.Gateway, backend kr.Backend) (kr.Submission, error) {
	dispatcher := control.Dispatcher{Runtime: k.runtime, Gateway: gateway, Readiness: k.startReadiness}
	result, err := dispatcher.Start(ctx, id, k.request(ctx), backend)
	return result, errors.Join(err, k.runtime.Flush(ctx, id))
}

func (k *kitchenExecution) control(ctx context.Context, envelope transport.Envelope) {
	command := envelope.Entry.Event
	if command.Control.Kind == "delivery-resend" || command.Control.Kind == "conversation-replacement" {
		if !k.occupied(envelope.Order) {
			if err := k.local(k.gateway).ApplyChoice(ctx, envelope); err != nil {
				k.log.Warn("kitchen recovery choice held", "error", err)
			}
		}
		return
	}
	record, err := k.runtime.Read(envelope.Order)
	if err != nil {
		return
	}
	event, err := control.DeliverStop(ctx, k.runtime, envelope.Order, command, k.backends[record.Backend])
	if event.ID != "" {
		err = errors.Join(err, k.journal.Buffer(ctx, transport.Upload{Order: envelope.Order, Event: event}))
		if err == nil {
			err = k.journal.MarkHandled(ctx, envelope.ID)
		}
	}
	if err != nil {
		k.log.Warn("kitchen stop requires reconciliation", "error", err)
	}
}

func (k *kitchenExecution) pullRequests(ctx context.Context, clone workspace.Clone, _ string) ([]state.PullRequestFact, error) {
	cmd := k.env.Command(ctx, "gh", "pr", "list", "--repo", clone.Selection.Repository, "--head", clone.Branch, "--state", "all", "--json", "number,url,headRefName,headRefOid,state")
	cmd.Dir = clone.Directory
	data, err := cmd.Output()
	if err != nil {
		return nil, errors.New("cannot inspect external PR side effects; repair local GitHub access")
	}
	var found []struct {
		Number                              int
		URL, HeadRefName, HeadRefOid, State string
	}
	if err := json.Unmarshal(data, &found); err != nil {
		return nil, errors.New("invalid local GitHub PR observation")
	}
	facts := []state.PullRequestFact{}
	for _, pr := range found {
		facts = append(facts, state.PullRequestFact{Project: clone.Selection.Project, Repository: clone.Selection.Repository, Number: pr.Number, Head: pr.HeadRefOid, Branch: pr.HeadRefName, State: pr.State, ObservedAt: time.Now().UTC()})
	}
	return facts, nil
}

func (k *kitchenExecution) cleanup(ctx context.Context) {
	gateway, ok := k.gateway.(interface {
		Cleanup(context.Context, state.OrderID, retention.Cleaner) (retention.Status, error)
	})
	if !ok {
		return
	}
	executions, err := k.journal.Executions(ctx)
	if err != nil {
		return
	}
	for _, e := range executions {
		if k.occupied(e.Execution.Order) {
			continue
		}
		if _, err := gateway.Cleanup(ctx, e.Execution.Order, k.runtime); err != nil && !errors.Is(err, retention.ErrHeld) {
			k.log.Debug("kitchen cleanup remains held", "error", fmt.Sprint(err))
		}
	}
}

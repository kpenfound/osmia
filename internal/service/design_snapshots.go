package service

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
	"github.com/kpenfound/osmia/internal/workspace"
)

type designSnapshotRegistry struct {
	mu    sync.Mutex
	turns map[coreadapter.Scope]*designSnapshotOwner
}

func (r *designSnapshotRegistry) acquire(scope coreadapter.Scope) (intake.DesignSnapshots, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if owner, exists := r.turns[scope]; exists {
		if owner == nil {
			return nil, errors.New("design snapshot turn is released")
		}
		return owner, nil
	}
	if r.turns == nil {
		r.turns = make(map[coreadapter.Scope]*designSnapshotOwner)
	}
	ctx, cancel := context.WithCancel(context.Background())
	owner := &designSnapshotOwner{ctx: ctx, cancel: cancel, projects: make(map[config.ProjectID]*designSnapshotResult)}
	r.turns[scope] = owner
	return owner, nil
}

func (r *designSnapshotRegistry) lookup(scope coreadapter.Scope) (intake.DesignSnapshots, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	owner := r.turns[scope]
	if owner == nil {
		return nil, errors.New("design snapshot turn is missing or released")
	}
	return owner, nil
}

func (r *designSnapshotRegistry) release(scope coreadapter.Scope) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.turns == nil {
		r.turns = make(map[coreadapter.Scope]*designSnapshotOwner)
	}
	if owner := r.turns[scope]; owner != nil {
		owner.mu.Lock()
		owner.closed = true
		owner.projects = nil
		owner.cancel()
		owner.mu.Unlock()
	}
	r.turns[scope] = nil
}

type designSnapshotOwner struct {
	mu       sync.Mutex
	ctx      context.Context
	cancel   context.CancelFunc
	closed   bool
	projects map[config.ProjectID]*designSnapshotResult
}

type designSnapshotResult struct {
	done     chan struct{}
	snapshot intake.DesignSnapshot
	err      error
}

func (o *designSnapshotOwner) Resolve(ctx context.Context, project config.Project) (intake.DesignSnapshot, error) {
	fail := func(err error) (intake.DesignSnapshot, error) {
		return intake.DesignSnapshot{}, fmt.Errorf("design snapshot project %s upstream %s branch %s: %w", project.ID, project.Upstream, project.BaseBranch, err)
	}
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return fail(errors.New("turn is released"))
	}
	if pending := o.projects[project.ID]; pending != nil {
		o.mu.Unlock()
		select {
		case <-ctx.Done():
			return fail(ctx.Err())
		case <-o.ctx.Done():
			return fail(errors.New("turn is released"))
		case <-pending.done:
		}
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.closed {
			return fail(errors.New("turn is released"))
		}
		if pending.err != nil {
			return fail(pending.err)
		}
		return pending.snapshot, nil
	}
	pending := &designSnapshotResult{done: make(chan struct{})}
	o.projects[project.ID] = pending
	o.mu.Unlock()

	fetchCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(o.ctx, cancel)
	defer stop()
	defer cancel()
	snapshot, err := fetchDesignSnapshot(fetchCtx, project)

	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		err = errors.New("turn is released")
	}
	if err != nil {
		delete(o.projects, project.ID)
		pending.err = err
	} else {
		pending.snapshot = snapshot
	}
	close(pending.done)
	if err != nil {
		return fail(err)
	}
	return snapshot, nil
}

func fetchDesignSnapshot(ctx context.Context, project config.Project) (intake.DesignSnapshot, error) {
	g := &workspace.Git{Clone: project.Clone}
	remote, err := g.Remote(ctx, project.Upstream)
	if err != nil {
		return intake.DesignSnapshot{}, err
	}
	commit, err := g.Fetch(ctx, remote, project.BaseBranch)
	if err != nil {
		return intake.DesignSnapshot{}, err
	}
	return intake.DesignSnapshot{
		Project: project.ID, Clone: project.Clone, Upstream: project.Upstream,
		BaseBranch: project.BaseBranch, Commit: commit,
	}, nil
}

func (s *Service) prepareDesignTurn(ctx context.Context, repo *trace.Repository, prepared *coreadapter.PreparedTurn) error {
	scope := prepared.Scope
	if scope.Role != trace.Designer && scope.Role != trace.Manager {
		return nil
	}
	design, err := intake.IsDesignWorkstream(repo, config.WorkstreamID(scope.Workstream))
	if err != nil || !design {
		return err
	}
	if _, err := s.designSnapshots.lookup(scope); err == nil {
		return nil
	}
	current, err := s.intake().DesignTurnContext(ctx, repo, scope)
	if err != nil {
		return err
	}
	prepared.Context = []string{current}
	return nil
}

func (s *Service) designTurnLifecycle(repo *trace.Repository, runner *thread.Runner) {
	runner.PrepareTurn = func(ctx context.Context, prepared *coreadapter.PreparedTurn) error {
		return s.prepareDesignTurn(ctx, repo, prepared)
	}
	runner.ReleaseTurn = func(scope coreadapter.Scope) {
		if _, err := s.designSnapshots.lookup(scope); err == nil {
			s.designSnapshots.release(scope)
		}
	}
}

func (r *designSnapshotRegistry) releaseAll() {
	r.mu.Lock()
	var scopes []coreadapter.Scope
	for scope, owner := range r.turns {
		if owner != nil {
			scopes = append(scopes, scope)
		}
	}
	r.mu.Unlock()
	for _, scope := range scopes {
		r.release(scope)
	}
}

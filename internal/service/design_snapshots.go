package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/isolation"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
	"github.com/kpenfound/osmia/internal/workspace"
)

var errDesignSnapshotMissing = errors.New("design snapshot record is missing")

type designSnapshotRegistry struct {
	mu        sync.Mutex
	directory string
	closed    bool
	report    func(error)
	turns     map[coreadapter.Scope]*designSnapshotOwner
}

func (r *designSnapshotRegistry) acquire(scope coreadapter.Scope) (intake.DesignSnapshots, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.directory == "" {
		return nil, errors.New("design snapshot registry is closed or has no state directory")
	}
	if owner, exists := r.turns[scope]; exists {
		if owner == nil {
			return nil, errors.New("design snapshot turn is released")
		}
		return owner, nil
	}
	if r.turns == nil {
		r.turns = make(map[coreadapter.Scope]*designSnapshotOwner)
	}
	owner, err := r.restoreLocked(context.Background(), scope)
	if errors.Is(err, errDesignSnapshotMissing) {
		owner = newDesignSnapshotOwner()
		owner.path = r.path(scope)
		owner.scope = scope
		err = owner.persist(intake.DesignSnapshot{}, false)
	}
	if err != nil {
		if owner != nil {
			owner.cancel()
		}
		return nil, fmt.Errorf("open design snapshots for turn %s: %w", scope.Turn, err)
	}
	r.turns[scope] = owner
	return owner, nil
}

func (r *designSnapshotRegistry) lookup(scope coreadapter.Scope) (intake.DesignSnapshots, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	owner := r.turns[scope]
	if r.closed || owner == nil {
		return nil, errors.New("design snapshot turn is missing or released")
	}
	return owner, nil
}

func (r *designSnapshotRegistry) release(scope coreadapter.Scope) {
	if err := r.retire(scope); err != nil && r.report != nil {
		r.report(err)
	}
}

func (r *designSnapshotRegistry) retire(scope coreadapter.Scope) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.turns == nil {
		r.turns = make(map[coreadapter.Scope]*designSnapshotOwner)
	}
	var retireErr error
	owner := r.turns[scope]
	if owner == nil && !r.closed {
		owner = newDesignSnapshotOwner()
		owner.path, owner.scope = r.path(scope), scope
	}
	if owner != nil {
		owner.mu.Lock()
		retireErr = owner.persist(intake.DesignSnapshot{}, true)
		owner.closeLocked()
		owner.mu.Unlock()
	}
	r.turns[scope] = nil
	if retireErr != nil {
		return fmt.Errorf("retire design turn %s: %w", scope.Turn, retireErr)
	}
	return nil
}

type designSnapshotOwner struct {
	path     string
	scope    coreadapter.Scope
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
	} else if err == nil {
		err = o.persist(snapshot, false)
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
		if scope.Role == trace.Designer || scope.Role == trace.Manager {
			design, err := intake.IsDesignWorkstream(repo, config.WorkstreamID(scope.Workstream))
			if err == nil && design {
				s.designSnapshots.release(scope)
			}
		}
	}
}

func (r *designSnapshotRegistry) closeAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	for _, owner := range r.turns {
		if owner != nil {
			owner.mu.Lock()
			owner.closeLocked()
			owner.mu.Unlock()
		}
	}
	r.turns = nil
}

func (s *Service) designToolRehost(repo *trace.Repository, turns *isolation.Turns) func(context.Context, coreadapter.Scope, isolation.Files, coreadapter.Capabilities) (coreadapter.Endpoint, coreadapter.Lease, error) {
	return func(ctx context.Context, scope coreadapter.Scope, files isolation.Files, capabilities coreadapter.Capabilities) (coreadapter.Endpoint, coreadapter.Lease, error) {
		if scope.Role != trace.Designer && scope.Role != trace.Manager {
			return turns.Rehost(ctx, scope, files, capabilities)
		}
		design, err := intake.IsDesignWorkstream(repo, config.WorkstreamID(scope.Workstream))
		if err != nil {
			return coreadapter.Endpoint{}, nil, err
		}
		if !design {
			return turns.Rehost(ctx, scope, files, capabilities)
		}
		if err := repo.ActiveTurn(scope); err != nil {
			return coreadapter.Endpoint{}, nil, err
		}
		if _, err := s.designSnapshots.restore(ctx, scope); err != nil {
			return coreadapter.Endpoint{}, nil, err
		}
		return turns.Rehost(ctx, scope, files, capabilities)
	}
}

type designSnapshotRecord struct {
	Version  int                                        `json:"version"`
	Scope    coreadapter.Scope                          `json:"scope"`
	Retired  bool                                       `json:"retired,omitempty"`
	Projects map[config.ProjectID]intake.DesignSnapshot `json:"projects"`
}

func newDesignSnapshotOwner() *designSnapshotOwner {
	ctx, cancel := context.WithCancel(context.Background())
	return &designSnapshotOwner{ctx: ctx, cancel: cancel, projects: make(map[config.ProjectID]*designSnapshotResult)}
}

func (o *designSnapshotOwner) closeLocked() {
	o.closed = true
	o.projects = nil
	o.cancel()
}

func (r *designSnapshotRegistry) path(scope coreadapter.Scope) string {
	data, _ := json.Marshal(scope)
	return filepath.Join(r.directory, fmt.Sprintf("%x.json", sha256.Sum256(data)))
}

func (o *designSnapshotOwner) persist(next intake.DesignSnapshot, retired bool) error {
	record := designSnapshotRecord{Version: 1, Scope: o.scope, Retired: retired, Projects: make(map[config.ProjectID]intake.DesignSnapshot)}
	if !retired {
		for id, result := range o.projects {
			if result.snapshot.Commit != "" {
				record.Projects[id] = result.snapshot
			}
		}
		if next.Commit != "" {
			record.Projects[next.Project] = next
		}
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return writeDesignSnapshotRecord(o.path, data)
}

func writeDesignSnapshotRecord(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".snapshot-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

func (r *designSnapshotRegistry) restore(ctx context.Context, scope coreadapter.Scope) (intake.DesignSnapshots, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.directory == "" {
		return nil, errors.New("design snapshot registry is closed or has no state directory")
	}
	if owner, exists := r.turns[scope]; exists {
		if owner == nil {
			return nil, errors.New("design snapshot turn is released")
		}
		return owner, nil
	}
	owner, err := r.restoreLocked(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("restore design turn %s snapshots from %s: %w", scope.Turn, r.path(scope), err)
	}
	if r.turns == nil {
		r.turns = make(map[coreadapter.Scope]*designSnapshotOwner)
	}
	r.turns[scope] = owner
	return owner, nil
}

func (r *designSnapshotRegistry) restoreLocked(ctx context.Context, scope coreadapter.Scope) (*designSnapshotOwner, error) {
	data, err := os.ReadFile(r.path(scope))
	if errors.Is(err, os.ErrNotExist) {
		return nil, errDesignSnapshotMissing
	}
	if err != nil {
		return nil, err
	}
	var record designSnapshotRecord
	if err = json.Unmarshal(data, &record); err != nil {
		return nil, err
	}
	if record.Version != 1 || record.Scope != scope || record.Projects == nil {
		return nil, errors.New("invalid design snapshot record")
	}
	if record.Retired {
		return nil, errors.New("design snapshot turn is retired")
	}
	owner := newDesignSnapshotOwner()
	owner.path, owner.scope = r.path(scope), scope
	for id, snapshot := range record.Projects {
		_, hexErr := hex.DecodeString(snapshot.Commit)
		if id == "" || snapshot.Project != id || snapshot.Clone == "" || snapshot.Upstream == "" || snapshot.BaseBranch == "" || (len(snapshot.Commit) != 40 && len(snapshot.Commit) != 64) || hexErr != nil {
			owner.cancel()
			return nil, fmt.Errorf("invalid design snapshot for project %s upstream %s branch %s", id, snapshot.Upstream, snapshot.BaseBranch)
		}
		if _, err = (&workspace.Git{Clone: snapshot.Clone}).Commit(ctx, snapshot.Commit); err != nil {
			owner.cancel()
			return nil, fmt.Errorf("restore project %s upstream %s branch %s commit %s: %w", id, snapshot.Upstream, snapshot.BaseBranch, snapshot.Commit, err)
		}
		done := make(chan struct{})
		close(done)
		owner.projects[id] = &designSnapshotResult{done: done, snapshot: snapshot}
	}
	return owner, nil
}

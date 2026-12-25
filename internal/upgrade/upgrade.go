// Package upgrade moves checkout-backed projects onto Osmia's storage.
package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

type record struct {
	Checkout          string
	Stage             string
	Retained          []string
	Interrupted       map[string]bool
	RunningOperations map[string]int
	Prepared          *manifest
	Installing        bool
}

func key(id string) string { return "storage-upgrade:" + id }

func (rec record) save(tx *store.Tx, id string) error {
	body, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return tx.SetSetting(key(id), string(body))
}

func capture(tx *store.Tx, id, checkout string) error {
	rec := record{
		Checkout: checkout, Stage: core.NewID("upgrade"),
		Interrupted: map[string]bool{}, RunningOperations: map[string]int{},
	}
	turns, err := tx.Reader().ActiveTurns()
	if err != nil {
		return err
	}
	for _, turn := range turns {
		if turn.Project == id && turn.State == store.TurnRunning && turn.Subject != turn.Workstream {
			rec.Interrupted[turn.Subject] = true
		}
	}
	ops, err := tx.Reader().ActiveOperations()
	if err != nil {
		return err
	}
	for _, op := range ops {
		if op.Project != id || op.State != store.OperationRunning {
			continue
		}
		rec.RunningOperations[op.ID] = op.Attempts
		if op.Action == "seal" {
			rec.Interrupted[op.Subject] = true
		}
	}
	return rec.save(tx, id)
}

func begin(tx *store.Tx, project store.Subject) error {
	var fields map[string]json.RawMessage
	if err := project.Decode(&fields); err != nil {
		return err
	}
	delete(fields, "clone")
	status, err := json.Marshal(flow.ProjectStorage{State: "upgrading", Message: "Upgrading to Osmia’s storage."})
	if err != nil {
		return err
	}
	fields["storage"] = status
	_, err = tx.SetData(project, fields)
	return err
}

// Prepare saves the checkout path, running operations and workspace acquisitions
// before scheduler recovery rolls back attempt counts. It returns the upgrades
// to run alongside the scheduler. A project whose repository host is not
// configured stays held, and its upgrade runs at a later start that has it.
func Prepare(ctx context.Context, f *flow.Factory, log *slog.Logger) (func(context.Context), error) {
	f.Core.On(machine.RetryStorage, func(tx *store.Tx, in core.Entered) error { return begin(tx, in.Subject) })
	pending := map[string]chan struct{}{}
	err := f.Store.Update(ctx, func(tx *store.Tx) error {
		projects, err := tx.Reader().ByKind(string(machine.Project))
		if err != nil {
			return err
		}
		for _, s := range projects {
			var p struct {
				flow.ProjectData
				Clone *string `json:"clone"`
			}
			if err := s.Decode(&p); err != nil {
				return err
			}
			if p.Clone != nil {
				if err := capture(tx, s.ID, *p.Clone); err != nil {
					return err
				}
			} else if !p.Storage.Held() {
				if p.Storage.State == "" {
					p.Storage = flow.ManagedStorage(false)
					if _, err := p.SaveSettings(tx, s); err != nil {
						return err
					}
				}
				continue
			}
			_, unavailable := f.GitHostOf(p.ProjectData)
			if unavailable != nil && p.Clone == nil {
				continue
			}
			if p.Storage.Decision != "" {
				if err := f.Core.Withdraw(tx, p.Storage.Decision, "retrying the storage upgrade at start"); err != nil {
					return err
				}
			}
			if err := begin(tx, s); err != nil {
				return err
			}
			if unavailable == nil {
				pending[s.ID] = make(chan struct{}, 1)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(pending) > 0 {
		f.Store.Subscribe(func(change store.Change) {
			for _, scope := range change.Scopes {
				select {
				case pending[scope] <- struct{}{}:
				default:
				}
			}
		})
	}
	return func(ctx context.Context) {
		var wg sync.WaitGroup
		for id, wake := range pending {
			wg.Go(func() {
				for ctx.Err() == nil {
					finished, err := attempt(ctx, f, id)
					if err != nil && ctx.Err() == nil {
						log.Error("storage upgrade failed", "project", id, "error", err)
					}
					if finished {
						return
					}
					select {
					case <-ctx.Done():
						return
					case <-wake:
					}
				}
			})
		}
		wg.Wait()
	}, nil
}

func attempt(ctx context.Context, f *flow.Factory, id string) (bool, error) {
	var rec record
	var p flow.ProjectData
	err := f.Store.View(ctx, func(r *store.Reader) error {
		_, data, err := f.Project(r, id)
		if err != nil {
			return err
		}
		p = data
		raw, err := r.Setting(key(id))
		if err != nil {
			return err
		}
		return json.Unmarshal([]byte(raw), &rec)
	})
	if err != nil || p.Storage.State != "upgrading" {
		return false, err
	}
	failure := rec.transfer(ctx, f, id, p)
	for errors.Is(failure, errIndexChanged) && ctx.Err() == nil {
		failure = rec.transfer(ctx, f, id, p)
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	err = f.Store.Update(ctx, func(tx *store.Tx) error {
		s, data, err := f.Project(tx.Reader(), id)
		if err != nil {
			return err
		}
		if failure == nil {
			data.Storage = flow.ManagedStorage(true)
			if err := tx.SetSetting(key(id), ""); err != nil {
				return err
			}
		} else {
			repair := "Restore the checkout at the path in the decision and any missing workspace or Git metadata."
			var missing *workError
			if errors.As(failure, &missing) {
				if errors.Is(missing.cause, errUnverifiedBranch) {
					repair = "If the branch is yours, rename or remove it in the checkout yourself."
				}
				repair += " You can also abandon workstream " + missing.workstream + "."
			}
			repair += " Then retry the upgrade."
			d, err := f.Core.Open(tx, core.Ask{Kind: machine.StorageRepair, Subject: id,
				Question: fmt.Sprintf("Repair storage for %s (%s)", s.Name, id),
				Detail:   fmt.Sprintf("Checkout: %s\n\n%v\n\n%s", rec.Checkout, failure, repair)})
			if err != nil {
				return err
			}
			data.Storage = flow.ProjectStorage{State: "needs_repair", Message: "Storage needs repair.", Repair: repair, Decision: d.ID}
		}
		_, err = data.SaveSettings(tx, s)
		return err
	})
	return failure == nil && err == nil, err
}

func copies(target string, stages ...string) []string {
	var paths []string
	for _, id := range stages {
		stage := target + "." + id
		paths = append(paths, stage, stage+".previous")
	}
	return paths
}

func (rec *record) reserveStage(target string, save func() error) error {
	for _, path := range copies(target, rec.Stage) {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		rec.Retained = append(rec.Retained, rec.Stage)
		rec.Stage = core.NewID("upgrade")
		return save()
	}
	return nil
}

func (rec *record) install(target string, save func() error) error {
	stage := target + "." + rec.Stage
	if _, err := os.Lstat(stage); err == nil {
		if err := os.Rename(target, stage+".previous"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Rename(stage, target); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	rec.Installing = false
	return save()
}

func (rec *record) transfer(ctx context.Context, f *flow.Factory, id string, p flow.ProjectData) error {
	host, err := f.GitHostOf(p)
	if err != nil {
		return err
	}
	git := host.Project(f.Root, id, p.Upstream, p.Fork)
	target := git.Repository
	work, err := discover(ctx, f, id)
	if err != nil {
		return err
	}
	save := func() error {
		return f.Store.Update(ctx, func(tx *store.Tx) error { return rec.save(tx, id) })
	}
	if rec.Installing {
		if err := rec.install(target, save); err != nil {
			return err
		}
	}
	_, err = os.Lstat(target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	exists := err == nil
	if rec.Prepared == nil && exists {
		return fmt.Errorf("destination already exists: %s", target)
	}
	rebuild := !exists
	if rec.Prepared != nil {
		err := rec.Prepared.reconcile(ctx, target, git.Directory, work)
		if err != nil && !errors.Is(err, errIndexChanged) {
			return err
		}
		rebuild = rebuild || err != nil || !rec.Prepared.current(ctx, target, git.Directory, work)
	}
	if rebuild {
		if err := rec.reserveStage(target, save); err != nil {
			return err
		}
		git.Repository = target + "." + rec.Stage
		if err := git.Setup(ctx); err != nil {
			return err
		}
		m, err := rec.prepare(ctx, target, git, work, p)
		if err != nil {
			return err
		}
		if err := m.verify(ctx, git.Repository); err != nil {
			return err
		}
		if err := m.checkSources(ctx, git.Directory, work, false); err != nil {
			return err
		}
		rec.Prepared, rec.Installing = m, true
		if err := save(); err != nil {
			return err
		}
		if err := rec.install(target, save); err != nil {
			return err
		}
		if err := m.verify(ctx, target); err != nil {
			return err
		}
		if err := m.reconcile(ctx, target, git.Directory, work); err != nil {
			return err
		}
	}
	if err := rec.Prepared.link(ctx, target, git.Directory, work); err != nil {
		return err
	}
	if err := rec.Prepared.verify(ctx, target); err != nil {
		return err
	}
	if err := rec.Prepared.reconcile(ctx, target, git.Directory, work); err != nil {
		return err
	}
	for name, l := range rec.Prepared.Trees {
		l.Outgoing = nil
		rec.Prepared.Trees[name] = l
	}
	if err := save(); err != nil {
		return err
	}
	for _, path := range copies(target, append(rec.Retained, rec.Stage)...) {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return nil
}

func (m *manifest) current(ctx context.Context, target, dir string, work needs) bool {
	for name := range m.Trees {
		if _, live := work.trees[name]; !live {
			return false
		}
	}
	branches := map[string]bool{}
	for name, t := range work.trees {
		if t.required && m.Trees[name].Head == "" {
			return false
		}
		ref := "refs/heads/" + t.branch
		if m.Trees[name].Head != "" || t.recordedTip(m.Refs[ref]) {
			branches[ref] = true
		}
	}
	for ref := range m.Refs {
		if strings.HasPrefix(ref, "refs/heads/") && !branches[ref] {
			return false
		}
	}
	for id := range work.commits {
		if m.Objects[id] != "commit" {
			return false
		}
	}
	return m.verify(ctx, target) == nil && m.checkSources(ctx, dir, work, true) == nil
}

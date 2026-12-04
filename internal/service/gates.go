package service

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/passgate"
	"github.com/kpenfound/osmia/internal/trace"
	"slices"
)

var (
	gateRescan  = 2 * time.Second
	gateScanGap = 200 * time.Millisecond
)

const maxGateJudgments = 32

type gateWorker struct {
	readGates func(context.Context) ([]intake.Gate, error)
	s         *Service
	active    *activeProject
	wake      chan struct{}
	sem       chan struct{}
	wg        sync.WaitGroup
	mu        sync.Mutex
	busy      map[string]bool
	missed    map[string]bool
	gate      *passgate.Gate
}

func newGateWorker(s *Service, active *activeProject) *gateWorker {
	return &gateWorker{s: s, active: active, readGates: func(ctx context.Context) ([]intake.Gate, error) {
		return s.intake().ReachedGates(ctx, &intake.Project{ID: active.id, Repository: active.repository})
	}, wake: make(chan struct{}, 1), sem: make(chan struct{}, maxGateJudgments), busy: map[string]bool{}, missed: map[string]bool{}, gate: s.scanGate(nil)}
}

func (w *gateWorker) kick() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (s *Service) kickGates(repository *trace.Repository) {
	if w, ok := s.gateWorkers.Load(repository); ok {
		w.(*gateWorker).kick()
	}
}

func (w *gateWorker) run(ctx context.Context) {
	defer w.wg.Wait()
	ticker := time.NewTicker(gateRescan)
	defer ticker.Stop()
	for {
		if w.gate.Due() {
			end := w.gate.Begin()
			end(w.scan(ctx), time.Time{})
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(gateScanGap):
		}
		select {
		case <-ctx.Done():
			return
		case <-w.wake:
		case <-ticker.C:
		}
	}
}

func (w *gateWorker) scan(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	gates, err := w.readGates(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.s.log().Warn("cannot read the owner gates", "project", string(w.active.id), "error", err.Error())
		}
		return false
	}
	var started sync.WaitGroup
	for _, g := range gates {
		id := g.ID()
		w.mu.Lock()
		if w.busy[id] {
			w.missed[id] = true
			w.mu.Unlock()
			continue
		}
		w.busy[id] = true
		w.mu.Unlock()
		w.wg.Add(1)
		started.Add(1)
		go func() {
			defer w.wg.Done()
			defer started.Done()
			defer func() {
				w.mu.Lock()
				delete(w.busy, id)
				missed := w.missed[id]
				delete(w.missed, id)
				w.mu.Unlock()
				if missed {
					w.gate.Reset()
				}
			}()
			select {
			case w.sem <- struct{}{}:
				defer func() { <-w.sem }()
			case <-ctx.Done():
				return
			}
			w.handle(ctx, g)
		}()
	}
	if scanned := w.s.options.gateScanned; scanned != nil {
		go func() {
			started.Wait()
			w.mu.Lock()
			idle := len(w.busy) == 0
			w.mu.Unlock()
			if idle {
				scanned()
			}
		}()
	}
	return true
}

func (w *gateWorker) handle(ctx context.Context, g intake.Gate) {
	if g.Kind.OwnerOnly() {
		return
	}
	log := w.s.log().With("project", string(g.Project), "workstream", string(g.Stream), "gate", string(g.Kind), "subject", g.Key)
	repository := w.active.repository
	decision, err := g.Decision()
	if err != nil {
		log.Warn("cannot read the owner gate's decision", "error", err.Error())
		return
	}
	res, err := w.s.jev.Lookup(repository, g.Stream, g.Kind, g.Key)
	if err != nil {
		log.Warn("cannot read the owner gate's judgment", "error", err.Error())
		return
	}
	switch {
	case decision.Recorded && !(decision.ByJev && decision.Incomplete):
		return
	case decision.Recorded:
		if res.Status == jev.Binding {
			w.apply(ctx, log, g, res)
		}
		return
	}
	switch res.Status {
	case jev.Binding:
		if res.Refused == "" {
			w.apply(ctx, log, g, res)
		}
		return
	case jev.Nonbinding, jev.FallbackOnly:
		if res.Status == jev.Nonbinding || res.Recorded {
			return
		}
	}
	state, sources, err := g.State(ctx)
	if err != nil {
		reason := "collector-error"
		if errors.Is(err, decisioncontext.ErrIncomplete) {
			reason = "incomplete-evidence"
		} else if errors.Is(err, decisioncontext.ErrBudget) {
			reason = "composition-budget"
		}
		log.Warn("cannot build the owner gate's state", "reason", reason, "error", err.Error())
		return
	}
	ctx = jev.WithAdmission(ctx, admission.Reference{}, func(ctx context.Context, _ admission.Reference) error {
		gates, err := w.readGates(ctx)
		if err != nil {
			return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}}
		}
		for _, current := range gates {
			if current.ID() != g.ID() {
				continue
			}
			if current.Kind.OwnerOnly() {
				break
			}
			decision, err := current.Decision()
			if err != nil {
				return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}}
			}
			if decision.Recorded {
				break
			}
			text, pins, err := current.State(ctx)
			if err != nil {
				return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}}
			}
			if text == state && slices.Equal(pins, sources) {
				return nil
			}
			break
		}
		return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "gate or governing evidence moved on"}}
	})
	res = w.s.jev.Decide(ctx, repository, jev.DecisionRequest{
		Scope: coreadapter.Scope{Project: string(g.Project), Workstream: string(g.Stream)}, Cause: g.Cause,
		Kind: g.Kind, Occurrence: g.Key, State: state, Options: g.Options, Sources: sources})
	if res.Blocked != nil {
		return
	}
	if res.Status != jev.Binding {
		if ctx.Err() == nil {
			log.Info("owner gate goes to the owner", "judgment", res.Judgment, "status", string(res.Status), "reason", string(res.Reason))
		}
		return
	}
	if err := w.s.step("gate-judged:" + string(g.Kind)); err != nil {
		return
	}
	w.apply(ctx, log, g, res)
}

const applyAttempts = 3

func (w *gateWorker) apply(ctx context.Context, log *slog.Logger, g intake.Gate, res jev.Result) {
	var api *intake.APIError
	for attempt := 1; attempt <= applyAttempts; attempt++ {
		if ctx.Err() != nil {
			return
		}
		decision, err := g.Decision()
		if err != nil {
			log.Warn("cannot read the owner gate's decision", "error", err.Error())
			return
		}
		if decision.Recorded && !(decision.ByJev && decision.Incomplete) {
			return
		}
		if api = g.Apply(ctx, res); api == nil {
			log.Info("owner gate decided by Jev", "judgment", res.Judgment, "pick", res.Pick, "confidence", res.Confidence)
			return
		}
		if api.Code != intake.Conflict {
			break
		}
	}
	if ctx.Err() != nil {
		return
	}
	switch api.Code {
	case intake.Internal, intake.Unavailable:
		log.Warn("owner gate's pick could not be applied now", "judgment", res.Judgment, "error", api.Message)
		return
	}
	if decision, err := g.Decision(); err == nil && decision.Recorded && !decision.ByJev {
		return
	}
	reason := api.Message
	if err := w.s.jev.Refuse(ctx, w.active.repository, g.Stream, res.Judgment, reason); err != nil {
		log.Warn("cannot record the refusal of the owner gate's pick", "judgment", res.Judgment, "error", err.Error())
		return
	}
	log.Info("owner gate's pick refused; the decision is the owner's", "judgment", res.Judgment, "pick", res.Pick, "reason", reason)
}

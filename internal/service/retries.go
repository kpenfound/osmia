package service

import (
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/runtime"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

const TurnRetries = 2

func threadRunner(cfg *config.Config, store *trace.Repository, turns coreadapter.Turns, now func() time.Time) thread.Runner {
	fallbacks := map[string]coreadapter.Profile{}
	for name, p := range cfg.Profiles {
		if p.Fallback == "" {
			continue
		}
		if fallback, err := cfg.NamedProfile(p.Fallback); err == nil {
			fallbacks[name] = fallback
		}
	}
	return thread.Runner{Store: store, Turns: turns, Now: now, Fallbacks: fallbacks, MaxRetries: TurnRetries}
}

func (s *Service) threadRunner(cfg *config.Config, store *trace.Repository, turns coreadapter.Turns, now func() time.Time) thread.Runner {
	r := threadRunner(cfg, store, turns, now)
	s.designTurnLifecycle(store, &r)
	r.OnProviderLimit = s.recordProviderLimit
	r.AdmitRole = s.admitRole
	r.Jev = s.jev
	r.Assess = s.assessTurn(store)
	return r
}

func (s *Service) configuredThreads(store *trace.Repository, cfg *config.Config) (coreadapter.Reconciler, error) {
	bound, err := s.options.Threads(store, cfg)
	if err != nil {
		return nil, err
	}
	switch dispatcher := bound.(type) {
	case thread.Dispatcher:
		s.designTurnLifecycle(store, &dispatcher.Runner)
		if dispatcher.Runner.Assess == nil {
			dispatcher.Runner.Assess = s.assessTurn(store)
		}
		bound = dispatcher
	case *thread.Dispatcher:
		copy := *dispatcher
		s.designTurnLifecycle(store, &copy.Runner)
		if copy.Runner.Assess == nil {
			copy.Runner.Assess = s.assessTurn(store)
		}
		bound = &copy
	}
	return bound, nil
}

func (s *Service) admitRole(role string) bool {
	st, _ := s.effective()
	for _, p := range st.Pauses {
		if p.Target.Scope == "role" && p.Target.Role == role {
			return false
		}
	}
	return true
}

func (s *Service) recordProviderLimit(profile coreadapter.Profile, limit coreadapter.ProviderLimit) error {
	backend := profile.Backend
	if limit.Kind == coreadapter.RegistryLimitKind {
		backend = runtime.SandboxRegistryLimit
	}
	return s.store.SetProviderLimit(runtime.ProviderLimit{Backend: backend, Status: limit.Status, Kind: limit.Kind, SetAt: s.now(), ResetsAt: limit.ResetsAt})
}

func (s *Service) effective() (runtime.State, []runtime.Diagnostic) {
	return s.store.EffectiveAt(s.now())
}

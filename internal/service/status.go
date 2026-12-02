package service

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/bundle"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	kindregistry "github.com/kpenfound/osmia/internal/kinds"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/readview"
	"github.com/kpenfound/osmia/internal/telemetry"
	"github.com/kpenfound/osmia/internal/trace"
)

type statusesRead struct {
	list       []WorkstreamStatus
	unreadable map[config.WorkstreamID]Diagnostic
	api        *APIError
}

func (s *Service) statuses() ([]WorkstreamStatus, map[config.WorkstreamID]Diagnostic, *APIError) {
	snapshot, err := readview.Consistent(func() (statusesRead, error) {
		list, unreadable, api := s.statusesSnapshot()
		return statusesRead{list, unreadable, api}, nil
	}, s.groupApprovalGeneration)
	if err != nil {
		return nil, nil, &APIError{Code: Internal, Message: err.Error()}
	}
	return snapshot.list, snapshot.unreadable, snapshot.api
}

func (s *Service) groupApprovalGeneration() uint64 {
	_, projects := s.runtimes()
	decisions := map[config.WorkgroupID]string{}
	for _, p := range projects {
		streams, err := p.repository.Workstreams()
		if err != nil {
			return 0
		}
		for _, stream := range streams {
			id, err := p.repository.CrossRepoWorkgroupOf(stream)
			if err != nil {
				return 0
			}
			if id == "" {
				continue
			}
			if _, seen := decisions[id]; seen {
				continue
			}
			status, err := p.repository.GroupApprovalStatusOf(id)
			if err != nil {
				return 0
			}
			decisions[id] = "pending"
			if status.Found {
				decisions[id] = strconv.FormatInt(status.Revision, 10)
			}
		}
	}
	digest := sha256.New()
	for _, id := range slices.Sorted(maps.Keys(decisions)) {
		digest.Write([]byte(string(id) + ":" + decisions[id] + "\n"))
	}
	return binary.LittleEndian.Uint64(digest.Sum(nil))
}

func (s *Service) statusesSnapshot() ([]WorkstreamStatus, map[config.WorkstreamID]Diagnostic, *APIError) {
	cfg, projects := s.runtimes()
	var out []workstreamActivity
	unreadable := map[config.WorkstreamID]Diagnostic{}
	for _, active := range projects {
		if !cfg.Active(active.id) {
			continue
		}
		found, err := readview.Consistent(func() (projectStatusResult, error) {
			state, _ := s.effective()
			list, projectUnreadable, api := s.projectStatuses(active)
			if api != nil {
				return projectStatusResult{}, apiErrAsError{Api: api}
			}
			var rows []workstreamActivity
			for i := range list {
				list[i].status.Archived = lifecycle.ArchivedIn(state, list[i].status.Workstream)
			}
			for _, w := range list {
				if !w.status.Archived {
					rows = append(rows, w)
				}
			}
			for _, a := range state.Archived {
				if a.Project != active.id {
					continue
				}
				title, terminal := a.Title, a.State
				if title == "" {
					for _, w := range list {
						if w.status.Workstream == a.Workstream {
							if w.status.Status != nil {
								title = w.status.Status.Goal
							}
							if w.status.State != nil {
								terminal = *w.status.State
							}
						}
					}
				}
				if title == "" {
					title = string(a.Workstream)
				}
				archivedView := WorkstreamStatus{Project: a.Project, Workstream: a.Workstream, Archived: true, ArchivedBy: archivedBy(a), TraceDeleted: !a.CleanedAt.IsZero(), DeliveryLink: a.DeliveryLink, State: &terminal, Status: &StatusView{Goal: title}, Units: []UnitStatus{}, Advisories: []OverlapAdvisory{}}
				if err := presentArchivedWorkstream(active.repository, &archivedView, a); err != nil {
					projectUnreadable[a.Workstream] = Diagnostic{Field: "presentation", Code: Internal, Message: err.Error()}
				}
				rows = append(rows, workstreamActivity{status: archivedView, lastActivity: a.ArchivedAt, createdAt: a.ArchivedAt})
			}
			return projectStatusResult{rows, projectUnreadable}, nil
		}, func() uint64 { return active.repository.GenerationFor("") }, s.storeGeneration)
		if err != nil {
			var wrapped apiErrAsError
			if errors.As(err, &wrapped) {
				return nil, nil, wrapped.Api
			}
			return nil, nil, &APIError{Code: Internal, Message: err.Error()}
		}
		out = append(out, found.list...)
		for id, d := range found.unreadable {
			unreadable[id] = d
		}
	}
	slices.SortFunc(out, func(a, b workstreamActivity) int {
		if c := b.lastActivity.Compare(a.lastActivity); c != 0 {
			return c
		}
		if c := b.createdAt.Compare(a.createdAt); c != 0 {
			return c
		}
		return strings.Compare(string(a.status.Workstream), string(b.status.Workstream))
	})
	statuses := []WorkstreamStatus{}
	for _, w := range out {
		w.status.TelemetryTraceID = telemetry.WorkstreamTrace(w.status.Workstream).String()
		w.status.TelemetryRootSpanID = telemetry.WorkstreamRoot(w.status.Workstream).String()
		statuses = append(statuses, w.status)
	}
	return statuses, unreadable, nil
}

type workstreamActivity struct {
	status       WorkstreamStatus
	lastActivity time.Time
	createdAt    time.Time
}

type projectStatusResult struct {
	list       []workstreamActivity
	unreadable map[config.WorkstreamID]Diagnostic
}

func (s *Service) projectStatuses(active *activeProject) ([]workstreamActivity, map[config.WorkstreamID]Diagnostic, *APIError) {
	streams, err := active.repository.Workstreams()
	if err != nil {
		return nil, nil, &APIError{Code: Internal, Message: err.Error()}
	}
	var out []workstreamActivity
	unreadable := map[config.WorkstreamID]Diagnostic{}
	for _, stream := range streams {
		result, err := readview.Consistent(func() (projectStatusResult, error) {
			list, diagnostics, api := s.projectStreamStatus(active, stream)
			if api != nil {
				return projectStatusResult{}, apiErrAsError{Api: api}
			}
			return projectStatusResult{list, diagnostics}, nil
		}, func() uint64 { return active.repository.GenerationFor(stream) }, s.storeGeneration)
		if err != nil {
			var wrapped apiErrAsError
			if errors.As(err, &wrapped) {
				return nil, nil, wrapped.Api
			}
			return nil, nil, &APIError{Code: Internal, Message: err.Error()}
		}
		out = append(out, result.list...)
		maps.Copy(unreadable, result.unreadable)
	}
	return out, unreadable, nil
}

func (s *Service) projectStreamStatus(active *activeProject, stream config.WorkstreamID) ([]workstreamActivity, map[config.WorkstreamID]Diagnostic, *APIError) {
	out := []workstreamActivity{}
	unreadable := map[config.WorkstreamID]Diagnostic{}
	list, err := active.repository.StatusesFor(stream)
	if err != nil {
		return nil, nil, &APIError{Code: Internal, Message: fmt.Sprintf("cannot read the workstream status of project %s; check the trace repository", active.id)}
	}
	mode := s.Context().Mode(active.id)
	for _, w := range list {
		design, err := isDesignWorkstream(active.repository, w.Workstream)
		if err != nil {
			return nil, nil, &APIError{Code: Internal, Message: fmt.Sprintf("cannot read the kind of workstream %s; check the trace repository", w.Workstream)}
		}
		targetStream, err := s.designStatusAddress(active.repository, w.Workstream)
		if err != nil {
			return nil, nil, &APIError{Code: Internal, Message: err.Error()}
		}
		if targetStream != w.Workstream {
			continue
		}
		view := WorkstreamStatusView(active.id, mode, w, design)
		if view.WorkKind == kindregistry.HillClimb {
			cfg, _ := s.runtimeOf(active.id)
			view.Progress = climbProgressView(active.repository, cfg, w.Workstream, time.Now())
		}
		if held := s.intake().HeldGates(active.repository, w); len(held) > 0 {
			view.Gates = slices.DeleteFunc(view.Gates, func(g trace.OwnerGate) bool {
				return slices.ContainsFunc(held, func(h trace.OwnerGate) bool { return h.Kind == g.Kind && h.Reference == g.Reference })
			})
		}
		if design {
			view.Title, _, err = intake.LatestDesignTitle(active.repository, w.Workstream)
			if err != nil {
				return nil, nil, &APIError{Code: Internal, Message: fmt.Sprintf("cannot read the title of design session %s; check the trace repository", w.Workstream)}
			}
		}
		accepted, err := active.repository.MemberGroupApprovalStatus(w.Workstream)
		if err != nil {
			return nil, nil, &APIError{Code: Internal, Message: err.Error()}
		}
		var approval trace.GroupApproval
		if accepted.Found && !accepted.Complete {
			approval, _, err = active.repository.GroupApprovalOf(w.Workstream)
			if err != nil {
				return nil, nil, &APIError{Code: Internal, Message: err.Error()}
			}
		}
		if accepted.Found {
			view.Gates = slices.DeleteFunc(view.Gates, func(g trace.OwnerGate) bool { return g.Kind == "ratification" })
		}
		group, err := active.repository.CrossRepoWorkgroupOf(w.Workstream)
		if err != nil {
			return nil, nil, &APIError{Code: Internal, Message: err.Error()}
		}
		if group != "" {
			manager, host, _, close, err := s.managerRepository(context.Background(), active.repository, w.Workstream)
			if err == nil {
				statuses, readErr := trace.Read[trace.Status](manager, host)
				close()
				if readErr != nil {
					return nil, nil, &APIError{Code: Internal, Message: readErr.Error()}
				}
				if len(statuses) > 0 {
					st := statuses[len(statuses)-1]
					view.Status = &StatusView{Goal: st.Goal, Attention: st.Attention, Note: st.Note, Agents: st.Agents, Revision: st.Revision, UpdatedAt: st.At}
				}
			} else if !errors.Is(err, errWorkgroupJoining) {
				return nil, nil, &APIError{Code: Internal, Message: err.Error()}
			}
		}

		agents, err := agentStatusesOn(active.repository, w.Workstream, time.Now(), s.placedClient)
		if err == nil {
			err = s.step("status-agents")
		}
		if err != nil {
			unreadable[w.Workstream] = Diagnostic{Field: "agents", Code: Internal, Message: fmt.Sprintf("cannot read the agent turns of workstream %s; check the trace repository", w.Workstream)}
		} else {
			view.Agents = agents
		}
		units, err := unitStates(active.repository, w.Workstream, w.Subjects)
		if err == nil {
			err = s.step("status-units")
		}
		if err != nil {
			if _, ok := unreadable[w.Workstream]; !ok {
				unreadable[w.Workstream] = Diagnostic{Field: "units", Code: Internal, Message: fmt.Sprintf("cannot read the unit states of workstream %s; check the trace repository", w.Workstream)}
			}
			units = nil
		}
		view.Units = append(view.Units, units...)
		advisories, err := overlapAdvisories(active.repository, w.Workstream, w.Subjects)
		if err != nil {
			if _, ok := unreadable[w.Workstream]; !ok {
				unreadable[w.Workstream] = Diagnostic{Field: "advisories", Code: Internal, Message: fmt.Sprintf("cannot read the overlap advisories of workstream %s; check the trace repository", w.Workstream)}
			}
		} else {
			view.Advisories = advisories
		}
		drift, err := lifecycle.LatestDrift(active.repository, w.Workstream, w.Subjects)
		if err != nil {
			if _, ok := unreadable[w.Workstream]; !ok {
				unreadable[w.Workstream] = Diagnostic{Field: "drift", Code: Internal, Message: fmt.Sprintf("cannot read the drift rebases of workstream %s; check the trace repository", w.Workstream)}
			}
		} else {
			view.Drift = drift
		}
		if wait, err := lifecycle.EdgeWaitDisplay(active.repository, w.Workstream); err != nil {
			if _, ok := unreadable[w.Workstream]; !ok {
				unreadable[w.Workstream] = Diagnostic{Field: "edges", Code: Internal, Message: fmt.Sprintf("cannot read the workgroup edges of workstream %s; check the trace repository", w.Workstream)}
			}
		} else {
			view.Wait = wait
		}
		if view.Wait == "" && w.Subjects[delivery.FinalReviewSubject].Value != "" {
			if wait, err := delivery.CredentialWait(active.repository, w.Workstream); err != nil {
				if _, ok := unreadable[w.Workstream]; !ok {
					unreadable[w.Workstream] = Diagnostic{Field: "final_review", Code: Internal, Message: fmt.Sprintf("cannot read the final review operations of workstream %s; check the trace repository", w.Workstream)}
				}
			} else {
				view.Wait = wait
			}
		}
		for i := range view.Units {
			for _, gate := range view.Gates {
				if gate.Kind == UnitContested && gate.Reference == view.Units[i].Unit && gate.Reason != "" {
					view.Units[i].Reason = gate.Reason
				}
			}
		}
		if accepted.Found && !accepted.Complete {
			_, detail, err := s.groupApprovalDetail(approval)
			if err != nil {
				return nil, nil, &APIError{Code: Internal, Message: err.Error()}
			}
			view.Wait = detail
		}
		if err := s.presentWorkstream(active.repository, &view); err != nil {
			unreadable[w.Workstream] = Diagnostic{Field: "presentation", Code: Internal, Message: err.Error()}
		}
		out = append(out, workstreamActivity{status: view, lastActivity: w.LastActivity, createdAt: w.CreatedAt})
	}
	return out, unreadable, nil
}

func agentStatuses(repository *trace.Repository, stream config.WorkstreamID, now time.Time) ([]AgentStatus, error) {
	return agentStatusesOn(repository, stream, now, nil)
}

func agentStatusesOn(repository *trace.Repository, stream config.WorkstreamID, now time.Time, placed func(turn string) string) ([]AgentStatus, error) {
	threads, err := repository.Threads(stream)
	if err != nil {
		return nil, err
	}
	agents := []AgentStatus{}
	questionIDs := map[[3]string]string{}
	for _, thread := range threads {
		if thread.Parked() {
			questions, err := repository.Questions(stream)
			if err != nil {
				return nil, err
			}
			for _, q := range questions {
				a := q.Asked
				questionIDs[[3]string{a.AskedBy.ID, a.Thread, a.Turn}] = a.ID
			}
			break
		}
	}
	for _, thread := range threads {
		if thread.Active == "" && !thread.Parked() {
			continue
		}
		for _, turn := range thread.Turns {
			if turn.Request.TurnID != thread.Active && (!thread.Parked() || turn.Sequence != uint64(len(thread.Turns))) {
				continue
			}
			if turn.Claim == nil {
				continue
			}
			end := now
			if turn.Response != nil {
				end = turn.Response.At
			}
			entry := AgentStatus{Role: trace.DisplayRole(thread.Identity.Role), Unit: string(turn.Request.Unit), State: thread.Status, StartedAt: turn.Claim.At,
				Elapsed: max(0, int64(end.Sub(turn.Claim.At)/time.Second)), Profile: turn.Request.Profile.Name}
			if thread.Parked() {
				entry.State = "waiting"
				entry.QuestionID = questionIDs[[3]string{thread.Identity.ID, turn.Request.ThreadID, turn.Request.TurnID}]
			}
			if n := len(turn.Attempts); n > 0 {
				a := turn.Attempts[n-1]
				entry.Profile, entry.Attempt, entry.Path = a.Profile.Name, a.Number, a.Path
			}
			switch {
			case turn.Response != nil:
				entry.Client = turn.Response.Result.Client
			case placed != nil:
				entry.Client = placed(turn.Request.TurnID)
			}
			agents = append(agents, entry)
		}
	}
	return agents, nil
}

func (s *Service) statusList() StatusResponse {
	state, _ := s.effective()
	profiles := s.effectiveProfiles(state)
	budget := s.dailyBudgetStatus()
	diagnostics := []Diagnostic{}
	streaks, err := s.failureStreaks()
	if err != nil {
		diagnostics = append(diagnostics, Diagnostic{Field: "failure_streaks", Code: Internal, Message: "cannot read the turn attempts of the active project; check the trace repository"})
	}
	diagnostics = append(diagnostics, s.notifier.diagnostics()...)
	diagnostics = append(diagnostics, s.reporter.diagnostics()...)
	usage, unread := s.providerUsage(state, profiles)
	if unread != nil {
		diagnostics = append(diagnostics, *unread)
	}
	checking, cancel := context.WithTimeout(context.Background(), jjCheckTimeout)
	workspaces, err := s.newWorkspaces(checking, s.current())
	cancel()
	if err != nil {
		diagnostics = append(diagnostics, Diagnostic{Field: "workspaces", Code: Unavailable, Message: workspaces.Problem})
	}
	list, unreadable, api := s.statuses()
	if api != nil {
		list = []WorkstreamStatus{}
	}
	capacity := s.capacityStatus(list)
	if api != nil {
		return StatusResponse{Workstreams: list, Profiles: displayProfiles(profiles), ProviderLimits: state.ProviderLimits, DailyBudget: budget, Capacity: capacity, ProviderUsage: usage, FailureStreaks: streaks, Diagnostics: append(diagnostics, Diagnostic{Field: "workstreams", Code: api.Code, Message: api.Message}), Workspaces: workspaces}
	}
	for _, w := range list {
		if d, ok := unreadable[w.Workstream]; ok {
			diagnostics = append(diagnostics, d)
		}
	}
	return StatusResponse{Workstreams: list, Profiles: displayProfiles(profiles), ProviderLimits: state.ProviderLimits, DailyBudget: budget, Capacity: capacity, ProviderUsage: usage, FailureStreaks: streaks, Diagnostics: diagnostics, Workspaces: workspaces}
}

func (s *Service) failureStreaks() ([]FailureStreak, error) {
	cfg, projects := s.runtimes()
	type attempt struct {
		role string
		trace.TurnAttempt
	}
	var attempts []attempt
	for _, active := range projects {
		if !cfg.Active(active.id) {
			continue
		}
		streams, err := active.repository.Workstreams()
		if err != nil {
			return nil, err
		}
		for _, stream := range streams {
			threads, err := active.repository.Threads(stream)
			if err != nil {
				return nil, err
			}
			for _, th := range threads {
				for _, q := range th.Turns {
					for _, a := range q.Attempts {
						if a.Result != nil && !a.Result.Cancelled {
							attempts = append(attempts, attempt{th.Identity.Role, a})
						}
					}
				}
			}
		}
	}
	slices.SortStableFunc(attempts, func(a, b attempt) int { return a.At.Compare(b.At) })
	streaks := map[[2]string]FailureStreak{}
	for _, a := range attempts {
		key := [2]string{a.role, a.Profile.Name}
		if a.FailureClass != coreadapter.Infrastructure {
			delete(streaks, key)
			continue
		}
		streak := streaks[key]
		clients := streak.Clients
		if a.Result != nil && a.Result.Client != "" && !slices.Contains(clients, a.Result.Client) {
			clients = append(slices.Clone(clients), a.Result.Client)
		}
		streaks[key] = FailureStreak{Role: trace.DisplayRole(a.role), Profile: a.Profile.Name, Consecutive: streak.Consecutive + 1, LastFailure: a.Failure, LastAt: a.At, Clients: clients}
	}
	var out []FailureStreak
	for _, key := range slices.SortedFunc(maps.Keys(streaks), func(a, b [2]string) int { return strings.Compare(a[0]+"\x00"+a[1], b[0]+"\x00"+b[1]) }) {
		out = append(out, streaks[key])
	}
	return out, nil
}

func (s *Service) workstreamStatus(raw string) (WorkstreamStatus, *APIError) {
	id, err := config.ParseWorkstreamID(raw)
	if err != nil {
		return WorkstreamStatus{}, &APIError{Code: Validation, Message: "workstream must be a workstream ID: w_ followed by 32 lowercase hexadecimal digits"}
	}
	if len(s.current().Projects) == 0 {
		return WorkstreamStatus{}, &APIError{Code: NoProject, Message: "no project is configured; add one with osmia project add"}
	}
	list, unreadable, api := s.statuses()
	if api != nil {
		return WorkstreamStatus{}, api
	}
	if !slices.ContainsFunc(list, func(w WorkstreamStatus) bool { return w.Workstream == id }) {
		cfg, projects := s.runtimes()
		for _, active := range projects {
			if !cfg.Active(active.id) {
				continue
			}
			streams, err := active.repository.Workstreams()
			if err != nil {
				return WorkstreamStatus{}, &APIError{Code: Internal, Message: fmt.Sprintf("cannot read the workstreams of project %s; check the trace repository", active.id)}
			}
			if slices.Contains(streams, id) {
				id, err = s.designStatusAddress(active.repository, id)
				if err != nil {
					return WorkstreamStatus{}, &APIError{Code: Internal, Message: err.Error()}
				}
				break
			}
		}
	}
	if d, ok := unreadable[id]; ok {
		return WorkstreamStatus{}, &APIError{Code: d.Code, Message: d.Message}
	}
	for _, w := range list {
		if w.Workstream == id {
			return w, nil
		}
	}
	return WorkstreamStatus{}, &APIError{Code: NotFound, Message: fmt.Sprintf("workstream %s is not in an active project; list workstreams with osmia status", id)}
}

func (s *Service) designStatusAddress(repo *trace.Repository, stream config.WorkstreamID) (config.WorkstreamID, error) {
	id, err := repo.CrossRepoWorkgroupOf(stream)
	if err != nil || id == "" {
		return stream, err
	}
	g, _, err := repo.CrossRepoWorkgroup(id)
	if err != nil {
		return stream, err
	}
	if g.Conversation != nil && g.Conversation.Workstream == stream && len(g.Members) > 1 {
		leader, err := s.firstLiveWorkgroupMember(g)
		if err != nil {
			return "", err
		}
		if leader != "" {
			return leader, nil
		}
		return g.Members[1], nil
	}
	return stream, nil
}

func WorkstreamStatusView(project config.ProjectID, mode bundle.Mode, w trace.WorkstreamStatus, design bool) WorkstreamStatus {
	kind := w.Kind
	if kind == "" && design {
		kind = "design"
	}
	out := WorkstreamStatus{Workstream: w.Workstream, Project: project, Workspaces: w.Workspaces, Kind: kind, Profile: w.Profile, Base: w.Base, Branch: w.Branch, Title: w.Title,
		Units: []UnitStatus{}, Advisories: []OverlapAdvisory{}, OpenQuestions: w.OpenQuestions, Gates: append([]trace.OwnerGate{}, w.Gates...), ContextMode: mode}
	if w.WorkKind != "" && w.WorkKind != trace.FeatureKind {
		out.WorkKind = w.WorkKind
	}
	if w.State != "" {
		state := w.State
		out.State = &state
	}
	if st := w.Status; st != nil {
		out.Status = &StatusView{Goal: st.Goal, Attention: st.Attention, Note: st.Note, Agents: st.Agents, Revision: st.Revision, UpdatedAt: st.At}
	}
	return out
}

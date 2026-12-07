package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/trace"
)

const assemblyWaitSubject = "assembly-wait"

type assemblyDiscoveryBlocker struct {
	workDiscovery
	Episode int `json:"episode"`
}

type assemblyBlockers struct {
	Discoveries []assemblyDiscoveryBlocker `json:"discoveries"`
	Amendments  []trace.Amendment          `json:"amendments"`
}

func (b assemblyBlockers) blocked() bool { return len(b.Discoveries)+len(b.Amendments) > 0 }

func discoveryCondition(d workDiscovery) string {
	if d.Disposition == "assigned" {
		return "assigned:" + d.Unit
	}
	if d.Disposition == "" {
		return "open"
	}
	return d.Disposition
}

func (b assemblyBlockers) identity() string {
	if !b.blocked() {
		return "clear"
	}
	var keys []string
	for _, d := range b.Discoveries {
		keys = append(keys, fmt.Sprintf("%s:%s:%d", d.ID, discoveryCondition(d.workDiscovery), d.Episode))
	}
	for _, a := range b.Amendments {
		keys = append(keys, a.ID)
	}
	return fmt.Sprintf("blocked-%x", sha256.Sum256([]byte(strings.Join(keys, "\n"))))
}

func (b assemblyBlockers) reason() string {
	var reasons []string
	for _, d := range b.Discoveries {
		reasons = append(reasons, fmt.Sprintf("discovery %s (%s): %s", d.ID, d.Criterion, d.Description))
	}
	for _, a := range b.Amendments {
		reasons = append(reasons, "pending amendment "+a.ID+": "+a.Change)
	}
	return "Assembly waits on necessary work: " + strings.Join(reasons, "; ")
}

func (s *Service) completedPlan(repo *trace.Repository, stream config.WorkstreamID) (bool, error) {
	b, found, err := execution.NewMasons(nil, nil, repo).ReadSealed(stream)
	return found && delivery.AllMerged(b), err
}

func (s *Service) assemblyBlockers(repo *trace.Repository, stream config.WorkstreamID) (assemblyBlockers, error) {
	state, err := repo.Workflow(stream, trace.FeatureSubject)
	if err != nil || state.Value != BuildingState {
		return assemblyBlockers{}, err
	}
	done, err := s.completedPlan(repo, stream)
	if err != nil || !done {
		return assemblyBlockers{}, err
	}
	blockers, err := blockingAssemblyWork(repo, stream)
	if err != nil {
		return assemblyBlockers{}, err
	}
	for i, d := range blockers.Discoveries {
		history, err := trace.DocumentRevisions(repo, stream, "discoveries/"+d.ID+".json")
		if err != nil {
			return assemblyBlockers{}, err
		}
		previous := ""
		for _, doc := range history {
			var recorded workDiscovery
			if err := json.Unmarshal([]byte(doc.Content), &recorded); err != nil {
				return assemblyBlockers{}, err
			}
			key := discoveryCondition(recorded)
			if key != previous {
				blockers.Discoveries[i].Episode++
				previous = key
			}
		}
	}
	return blockers, nil
}

func (s *Service) assemblyWaitPass(ctx context.Context, repo *trace.Repository) error {
	streams, err := repo.Workstreams()
	if err != nil {
		return err
	}
	for _, stream := range streams {
		blockers, err := s.assemblyBlockers(repo, stream)
		if err != nil {
			return err
		}
		state, err := repo.Workflow(stream, assemblyWaitSubject)
		if err != nil {
			return err
		}
		next := blockers.identity()
		if state.Value == next || state.Value == "" && !blockers.blocked() {
			continue
		}
		id := fmt.Sprintf("assembly-wait-%d", state.Version+1)
		h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: id, Revision: 1, Project: repo.Project(), Workstream: stream, At: s.now(), Actor: serviceActor, Cause: assemblyWaitSubject}
		reason := "Necessary work no longer holds assembly"
		var events []trace.Event
		if blockers.blocked() {
			reason = blockers.reason()
			body := fmt.Sprintf("Workstream %s: all units in the current sealed plan have merged. %s. Decide how to settle the blocking discoveries and amendments within approved intent. Assign necessary work to eligible units and wait for their merge, or record an authorized decline or suggestion; settle pending amendments. If approved intent cannot settle a necessary discovery, use escalate_discovery to ask the owner. A manager returning or an owner answer alone does not satisfy the work.", stream, reason)
			events = []trace.Event{trace.Notice(id, "assembly-decision", body)}
		}
		data, err := json.Marshal(blockers)
		if err != nil {
			return err
		}
		dh := h
		dh.Schema = "osmia.trace.document"
		dh.ID = assemblyWaitSubject
		dh.Revision = int(state.Version + 1)
		_, err = repo.RecordDocumentsWith(ctx, []trace.Document{{Header: dh, Path: "assembly/wait.json", Content: string(data) + "\n"}}, trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: h, Subject: assemblyWaitSubject, From: state.Value, To: next, Reason: reason}, Events: events})
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) presentAssemblyPhase(repo *trace.Repository, w *WorkstreamStatus) error {
	if w.State == nil || *w.State != BuildingState && *w.State != AssembledState {
		return nil
	}
	done, err := s.completedPlan(repo, w.Workstream)
	if err != nil || !done {
		return err
	}
	blockers, err := s.assemblyBlockers(repo, w.Workstream)
	if err != nil {
		return err
	}
	if blockers.blocked() {
		reasons := blockers.reason()
		if w.Wait != "" {
			reasons = w.Wait + "; " + reasons
		}
		w.Wait = reasons
	}
	running := slices.ContainsFunc(w.Agents, func(a AgentStatus) bool { return a.State == "running" })
	if running && !blockers.blocked() {
		return nil
	}
	phase, note := "assembling", "All units have merged; assembly is next"
	if *w.State == AssembledState {
		phase, note = "final review", "All units have merged; final review is next"
		review, err := repo.Workflow(w.Workstream, delivery.FinalReviewSubject)
		if err != nil {
			return err
		}
		if strings.HasPrefix(review.Value, "failed-") {
			w.Wait = "Final review needs a manager decision"
		}
		if strings.HasPrefix(review.Value, "reviewed-") {
			phase, note = "delivery", "Final review is complete; delivery is next"
		}
	} else if w.Wait == "" {
		if due, err := lifecycle.DependencyUpdateDue(repo, w.Workstream); err != nil {
			return err
		} else if due {
			w.Wait = "Assembly waits on dependency updates"
		}
		if held, err := lifecycle.ReopenHeld(repo, w.Workstream); err != nil {
			return err
		} else if held {
			w.Wait = "Assembly waits on the commissioned revision"
		}
	}
	st := StatusView{}
	if w.Status != nil {
		st = *w.Status
	}
	st.Note, st.Agents = note, nil
	if len(w.Gates) == 0 && w.OpenQuestions == 0 {
		st.Attention = ""
	}
	if w.Wait != "" {
		st.Note = w.Wait
	}
	if blockers.blocked() {
		st.Attention = "The manager must settle the necessary work holding assembly"
	}
	w.Status = &st
	if w.Wait != "" {
		w.DisplayState = "blocked"
	} else if w.DisplayState == "building" {
		w.DisplayState = phase
	}
	return nil
}

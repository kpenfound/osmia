package router

import (
	"fmt"
	"time"

	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/trace"
)

type summary struct {
	Task           string            `json:"task"`
	Table          string            `json:"table"`
	Trigger        string            `json:"trigger"`
	Machine        string            `json:"machine"`
	Subject        string            `json:"subject"`
	State          string            `json:"state"`
	MinutesInState int               `json:"minutes_in_state"`
	Default        string            `json:"default"`
	Targets        []summaryTarget   `json:"targets"`
	Facts          map[string]any    `json:"facts,omitempty"`
	History        []historyEntry    `json:"history,omitempty"`
	Note           string            `json:"note,omitempty"`
	Proposed       string            `json:"proposed,omitempty"`
	Authority      *summaryAuthority `json:"authority,omitempty"`
}

type summaryAuthority struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
	Ref    string `json:"ref"`
}

type summaryTarget struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Bar         string `json:"bar"`
}

type historyEntry struct {
	ID         string `json:"id"`
	Revision   int    `json:"revision"`
	From       string `json:"from"`
	To         string `json:"to"`
	Reason     string `json:"reason"`
	DecidedBy  string `json:"decided_by,omitempty"`
	MinutesAgo int    `json:"minutes_ago"`
}

func minutes(from, to time.Time) int {
	if from.IsZero() || to.Before(from) {
		return 0
	}
	return int(to.Sub(from) / time.Minute)
}

func buildSummary(x Exit, legal []Target, transitions []trace.Transition, now time.Time) summary {
	s := summary{Task: jev.TransitionTask, Table: TableVersion, Trigger: x.Trigger, Machine: x.Machine, Subject: x.Subject, State: x.From, Default: x.Default,
		Facts: x.Evidence.Facts, Note: x.Note, Proposed: x.Proposed}
	if x.Authority != nil {
		s.Authority = &summaryAuthority{Kind: x.Authority.Kind, Target: x.Authority.Target, Ref: x.Authority.Ref}
	}
	for _, t := range legal {
		bar := "default"
		if t.Name != x.Default {
			bar = string(BarModest)
			if t.Bar == BarStrict {
				bar = string(BarStrict)
			}
		}
		s.Targets = append(s.Targets, summaryTarget{Name: t.Name, Description: t.Description, Bar: bar})
	}
	for _, t := range transitions {
		if t.Subject != x.Subject {
			continue
		}
		s.MinutesInState = minutes(t.At, now)
		s.History = append(s.History, historyEntry{ID: t.ID, Revision: t.Revision, From: t.From, To: t.To, Reason: t.Reason, DecidedBy: trace.DisplayRole(t.DecidedBy), MinutesAgo: minutes(t.At, now)})
	}
	return s
}

func evidenceInput(x Exit) decisioncontext.Input {
	in := decisioncontext.Input{
		Purpose:   "Judge the narrow questions of this exit using the current state and only the legal targets supplied by Go.",
		Authority: decisioncontext.DecisionAuthority(true),
		Criteria: []string{"Go alone filters legal targets and applies the decision table, hard prerequisites, departure bars and corroboration. A transition answer grants no owner or reviewer authority.",
			"Judge fit, progress and intent against the supplied records. Missing evidence is not authorization to depart. The legal default remains the existing fallback."},
		Sections: append([]decisioncontext.Section{}, x.Evidence.Sections...),
	}
	if x.Evidence.Intent != "" {
		in.Sections = append(in.Sections, decisioncontext.Section{Label: "Caller purpose", Source: decisioncontext.Source{Kind: "exit", ID: OccurrenceKey(x)}, Required: true, Availability: decisioncontext.Available, Content: x.Evidence.Intent,
			Detail: "Caller description of the work; independently recorded owner intent and governing documents take precedence."})
	}
	for i, e := range x.Evidence.Records {
		source := decisioncontext.Source{Kind: e.Kind, ID: e.ID, Revision: e.Revision}
		for _, s := range x.Evidence.Sources {
			if s.Kind == e.Kind && s.ID == e.ID && source.Revision == 0 {
				source.Revision = s.Revision
			}
		}
		detail := e.Detail
		if source.ID == "" || source.Revision == 0 {
			detail += fmt.Sprintf(" Caller identifies %s %q without a document revision.", e.Kind, e.ID)
			source = decisioncontext.Source{Kind: "exit", ID: fmt.Sprintf("%s/evidence/%d", OccurrenceKey(x), i+1)}
			detail += " Derived evidence supplied by this exit, not an independently persisted record."
		}
		availability := e.Availability
		if availability == "" {
			availability = decisioncontext.Available
		}
		content := e.Text
		if availability == decisioncontext.Empty || availability == decisioncontext.Inapplicable {
			detail += " " + content
			content = ""
		}
		in.Sections = append(in.Sections, decisioncontext.Section{Label: fmt.Sprintf("Caller evidence %d: %s", i+1, e.Kind), Source: source, Required: true, Availability: availability, Content: content, Detail: detail})
	}
	return in
}

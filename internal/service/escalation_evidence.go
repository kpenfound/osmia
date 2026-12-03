package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/review"
	"github.com/kpenfound/osmia/internal/trace"
)

func escalationRecord(label, kind string, h trace.Header, value any) (decisioncontext.Section, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return decisioncontext.Section{}, err
	}
	return decisioncontext.Section{Label: label, Source: decisioncontext.Source{Kind: kind, ID: h.ID, Revision: h.Revision}, Required: true, Availability: decisioncontext.Available, Content: string(body)}, nil
}

func (s *Service) composeEscalation(repository *trace.Repository, g intake.Gate, purpose string, sections []decisioncontext.Section) (string, []jev.Source, error) {
	kind, err := intake.StreamKind(repository, g.Stream)
	if err != nil {
		return "", nil, err
	}
	req, _, err := jev.ComposeDecision(s.current().Jev.Model, jev.DecisionRequest{Kind: g.Kind, Options: g.Options}, decisioncontext.Input{
		Purpose: purpose, Authority: decisioncontext.DecisionAuthority(kind.Documents.Planned()),
		Criteria: []string{"Evaluate the legal options against independent recorded intent, standing charter constraints, current owner rulings and explicit holds. Recommendations do not grant authority.", "Use current dissent dispositions and their reasons. Use offered deferral or the existing confidence-based fallback for substantive uncertainty or unresolved binding concerns through the existing owner path; a pick does not lift an explicit hold."}, Sections: sections})
	if err != nil {
		return "", nil, err
	}
	return req.State, req.Sources, nil
}

func (s *Service) contestEvidence(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, unit string, contest trace.Transition) ([]decisioncontext.Section, error) {
	sections, err := s.intake().GoverningEvidence(ctx, repository, stream, true)
	if err != nil {
		return nil, err
	}
	transitions, err := trace.Read[trace.Transition](repository, stream)
	if err != nil {
		return nil, err
	}
	for _, tr := range transitions {
		if tr.Subject != trace.UnitSubject(unit) {
			continue
		}
		section, err := escalationRecord("Unit attempt transition "+tr.ID, "transition", tr.Header, tr)
		if err != nil {
			return nil, err
		}
		sections = append(sections, section)
	}
	docs, err := trace.Read[trace.Document](repository, stream)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		if !strings.HasPrefix(d.Path, "units/"+unit+"/") && !strings.HasPrefix(d.Path, trace.ContestDecisionPrefix(trace.UnitSubject(unit))) {
			continue
		}
		section := decisioncontext.Section{Label: fmt.Sprintf("Attempt, check, review or manager record %s revision %d", d.Path, d.Revision), Source: decisioncontext.Source{Kind: "unit-record", ID: d.ID, Revision: d.Revision}, Required: true, Availability: decisioncontext.Available, Content: d.Content,
			Detail: "Authoritative recorded history for this unit. Candidate, check and review identities remain attached to their own attempt and revision; a manager note cannot replace these records."}
		if execution.CheckPathPattern.MatchString(d.Path) {
			var run execution.UnitCheckRun
			if err := json.Unmarshal([]byte(d.Content), &run); err != nil {
				section.Availability, section.Detail = decisioncontext.Unreadable, err.Error()
			}
			if run.Truncated {
				section.Availability, section.Detail = decisioncontext.Truncated, "The check record reports truncated output. Its excerpt cannot establish complete failure evidence; recover the full check evidence or leave this decision to the owner."
			}
		}
		sections = append(sections, section)
	}
	responses, err := trace.Read[trace.TurnResponse](repository, stream)
	if err != nil {
		return nil, err
	}
	requests, err := trace.Read[trace.TurnRequest](repository, stream)
	if err != nil {
		return nil, err
	}
	attempts := 0
	for _, response := range responses {
		if response.Unit != unit {
			continue
		}
		section, err := escalationRecord("Completed unit turn "+response.ID, "turn-response", response.Header, response)
		if err != nil {
			return nil, err
		}
		sections = append(sections, section)
		attempts++
	}
	if attempts == 0 {
		sections = append(sections, decisioncontext.Section{Label: "Contest attempt results", Source: decisioncontext.Source{Kind: "contest", ID: contest.ID, Revision: contest.Revision}, Required: true, Availability: decisioncontext.Missing, Detail: "No completed unit attempt results are available. Recover the attempt history before judging repeated failure."})
	}
	sections = append(sections, contestReferences(docs, requests, responses, transitions, unit, contest)...)
	return sections, nil
}

func contestReferences(docs []trace.Document, requests []trace.TurnRequest, responses []trace.TurnResponse, transitions []trace.Transition, unit string, contest trace.Transition) []decisioncontext.Section {
	var sections []decisioncontext.Section
	problem := func(kind, id string, revision int, availability decisioncontext.Availability, detail string) {
		sections = append(sections, decisioncontext.Section{Label: "Referenced contest evidence " + id, Source: decisioncontext.Source{Kind: kind, ID: id, Revision: revision}, Required: true, Availability: availability, Detail: detail})
	}
	requireDocument := func(kind, id, path string, revision int, at time.Time) {
		for _, d := range docs {
			if (id == "" || d.ID == id) && (path == "" || d.Path == path) && (revision == 0 || d.Revision == revision) && !d.At.After(at) {
				return
			}
		}
		if id == "" {
			id = path
		}
		problem(kind, id, revision, decisioncontext.Missing, "Recover the referenced document at its recorded revision and time; other attempts or later revisions cannot replace it. Revision zero means the reference did not pin a revision.")
	}
	requireTurn := func(turn string, at time.Time) {
		for _, response := range responses {
			if response.Unit == unit && response.TurnID == turn && !response.At.After(at) {
				return
			}
		}
		problem("unit-turn", turn, 0, decisioncontext.Missing, "Recover the completed response for this recorded turn; another unit attempt cannot replace it.")
	}
	causeFound := false
	for _, response := range responses {
		if response.Unit != unit || response.ID != contest.Cause || response.At.After(contest.At) {
			continue
		}
		causeFound = true
		if execution.FailedReview(contest, unit) {
			sections = append(sections, contestReviewInput(docs, requests, response)...)
			if response.Result.Outcome == nil || response.Result.Outcome.Status != execution.VerdictOutcome {
				sections = append(sections, decisioncontext.Section{Label: "Current review verdict", Source: decisioncontext.Source{Kind: "turn-response", ID: response.ID, Revision: response.Revision}, Availability: decisioncontext.Inapplicable, Detail: "This review turn ended without a verdict. Its completed response and prepared review identity are required; a verdict from this turn is not."})
			}
		}
	}
	for _, d := range docs {
		if !strings.HasPrefix(d.Path, "units/"+unit+"/") {
			continue
		}
		causeFound = causeFound || d.ID == contest.Cause && !d.At.After(contest.At)
		var err error
		switch {
		case d.ID == execution.ReportDocument(unit):
			var report execution.UnitReport
			err = json.Unmarshal([]byte(d.Content), &report)
			if err == nil {
				if report.Turn == "" {
					err = fmt.Errorf("report lacks its completed mason turn reference")
				} else {
					requireTurn(report.Turn, d.At)
				}
			}
		case execution.CheckPathPattern.MatchString(d.Path):
			var run execution.UnitCheckRun
			err = json.Unmarshal([]byte(d.Content), &run)
			if err == nil {
				if run.Report < 1 {
					err = fmt.Errorf("check run lacks its report revision")
				} else {
					requireDocument("unit-report", execution.ReportDocument(unit), "", run.Report, d.At)
				}
				if run.OutputPath != "" {
					if run.OutputRevision < 1 {
						err = fmt.Errorf("check run lacks its captured output revision")
					} else {
						requireDocument("check-output", "", run.OutputPath, run.OutputRevision, d.At)
					}
				}
			}
		case d.ID == execution.ReviewDocument(unit):
			var result execution.UnitReviewResult
			err = json.Unmarshal([]byte(d.Content), &result)
			identity := result.Identity
			if err == nil && identity.Subject == "" {
				err = json.Unmarshal([]byte(d.Content), &identity)
			}
			if err == nil {
				path, version, ok := strings.Cut(identity.Report, " revision ")
				revision, parseErr := strconv.Atoi(version)
				if !ok || parseErr != nil || revision < 1 || path != fmt.Sprintf(execution.ReportPath, unit) {
					err = fmt.Errorf("review identity has an unreadable report reference %q", identity.Report)
				} else {
					requireDocument("unit-report", execution.ReportDocument(unit), path, revision, d.At)
				}
				if result.Checks > 0 {
					requireDocument("unit-check", execution.CheckDocumentID(unit, result.Checks), "", 0, d.At)
				} else if result.Turn != "" {
					requireTurn(result.Turn, d.At)
				}
			}
		}
		if err != nil {
			problem("unit-record", d.ID, d.Revision, decisioncontext.Unreadable, err.Error())
		}
	}
	for _, tr := range transitions {
		if tr.Subject == trace.UnitSubject(unit) && (tr.Cause == execution.ReviewDocument(unit) || tr.Cause == execution.ReportDocument(unit) || strings.HasPrefix(tr.Cause, trace.UnitSubject(unit)+"-checks-")) {
			requireDocument("unit-record", tr.Cause, "", 0, tr.At)
		}
		causeFound = causeFound || tr.ID == contest.Cause && tr.Subject == trace.UnitSubject(unit) && !tr.At.After(contest.At)
	}
	if !causeFound {
		problem("contest-cause", contest.Cause, 0, decisioncontext.Missing, "Recover the current contest's referenced response, review, check or transition. Its reference does not pin a revision. Older unit evidence cannot establish the current failure.")
	}
	return sections
}

func contestReviewInput(docs []trace.Document, requests []trace.TurnRequest, response trace.TurnResponse) []decisioncontext.Section {
	section := decisioncontext.Section{Label: "Current review input identity", Source: decisioncontext.Source{Kind: "review-input", ID: response.RequestID, Revision: response.RequestRevision}, Required: true, Availability: decisioncontext.Missing, Detail: "Recover the exact request referenced by the current review response to establish its prepared candidate identity."}
	for _, request := range requests {
		if request.ID != response.RequestID || request.Revision != response.RequestRevision || request.Unit != response.Unit {
			continue
		}
		identity, err := review.IdentityInPrompt(request.Prompt)
		if err != nil {
			section.Availability, section.Detail = decisioncontext.Unreadable, err.Error()
			return []decisioncontext.Section{section}
		}
		input, err := escalationRecord(section.Label, section.Source.Kind, request.Header, identity)
		if err != nil {
			section.Availability, section.Detail = decisioncontext.Unreadable, err.Error()
			return []decisioncontext.Section{section}
		}
		section = input
		section.Detail = "Candidate identity selected from the exact request referenced by the current review response. Other prompt instructions are omitted."
		for _, d := range docs {
			if d.ID != execution.ReviewDocument(response.Unit) || d.At.After(request.At) {
				continue
			}
			var prepared execution.UnitReviewIdentity
			if json.Unmarshal([]byte(d.Content), &prepared) == nil && prepared == identity {
				return []decisioncontext.Section{section}
			}
		}
		return []decisioncontext.Section{section, {Label: "Current prepared review identity", Source: decisioncontext.Source{Kind: "unit-review", ID: execution.ReviewDocument(response.Unit)}, Required: true, Availability: decisioncontext.Missing, Detail: "Recover the prepared review identity matching the current response's pinned request. A different attempt's review cannot replace it."}}
	}
	return []decisioncontext.Section{section}
}

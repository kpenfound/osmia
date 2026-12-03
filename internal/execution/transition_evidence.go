package execution

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/followup"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/trace"
)

func unitRoutingEvidence(repo *trace.Repository, stream config.WorkstreamID, unit string, pending []trace.Document, records []router.Entry) ([]decisioncontext.Section, error) {
	docs, err := trace.Read[trace.Document](repo, stream)
	if err != nil {
		return nil, err
	}
	docs = append(docs, pending...)
	seen := map[decisioncontext.Source]bool{}
	var out []decisioncontext.Section
	for _, d := range docs {
		if d.ID == followup.DocumentID {
			var units []followup.Unit
			if err := json.Unmarshal([]byte(d.Content), &units); err != nil {
				return nil, err
			}
			for _, u := range units {
				if u.Unit.ID != unit {
					continue
				}
				out = append(out, decisioncontext.Section{Label: fmt.Sprintf("Follow-up assignment revision %d", d.Revision), Source: decisioncontext.Source{Kind: "follow-up", ID: d.ID, Revision: d.Revision}, Required: true, Availability: decisioncontext.Available, Content: d.Content,
					Detail: "Supplemental unit scope, criterion and review/amendment origin. The governing sealed spec and plan remain independent inputs."})
				break
			}
		}
		if d.Unit != unit || !(strings.HasPrefix(d.Path, "units/"+unit+"/") && (strings.Contains(d.Path, "/checks-") || strings.HasSuffix(d.Path, "/report.json") || strings.Contains(d.Path, "/review"))) {
			continue
		}
		source := decisioncontext.Source{Kind: "unit-record", ID: d.ID, Revision: d.Revision}
		if seen[source] {
			continue
		}
		seen[source] = true
		out = append(out, decisioncontext.Section{Label: fmt.Sprintf("Unit record %s revision %d", d.ID, d.Revision), Source: source, Required: true, Availability: decisioncontext.Available, Content: d.Content,
			Detail: "Unit report, check diagnostics or review at its recorded candidate and revision. Earlier attempts support progress and repeated-failure judgments. A pending record is supplied by the exit that will commit it."})
	}
	for _, e := range records {
		if e.ID == "" || e.Kind != "report" && e.Kind != "verdict" && e.Kind != "check run" {
			continue
		}
		found := false
		for _, d := range docs {
			if d.ID == e.ID {
				found = true
				break
			}
		}
		if !found {
			out = append(out, decisioncontext.Section{Label: "Current " + e.Kind + " " + e.ID, Source: decisioncontext.Source{Kind: e.Kind, ID: e.ID, Revision: e.Revision}, Required: true, Availability: decisioncontext.Missing, Detail: "The exit summary cites this record, but its full report, verdict or check evidence is unavailable."})
		}
	}
	responses, err := trace.Read[trace.TurnResponse](repo, stream)
	if err != nil {
		return nil, err
	}
	for _, r := range responses {
		if r.Unit != unit {
			continue
		}
		body, err := json.Marshal(map[string]any{
			"turn": r.TurnID, "at": r.At, "failure": r.Failure, "failure_class": r.FailureClass,
			"final_response": r.Result.FinalResponse, "refusal": r.Result.Refusal, "outcome": r.Result.Outcome,
			"exit_code": r.Result.ExitCode, "signal": r.Result.Signal, "timed_out": r.Result.TimedOut,
			"cancelled": r.Result.Cancelled, "is_error": r.Result.IsError, "records": r.Result.Records,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, decisioncontext.Section{Label: "Unit turn " + r.ID, Source: decisioncontext.Source{Kind: "turn-response", ID: r.ID, Revision: r.Revision}, Required: true, Availability: decisioncontext.Available, Content: string(body),
			Detail: "Turn outcome, failure and final response; prompts, session transcripts, usage and tool payloads are intentionally excluded."})
	}
	return out, nil
}

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/trace"
)

func (s *Service) transitionEvidence(ctx context.Context, x router.Exit) ([]decisioncontext.Section, error) {
	sections, err := s.intake().TransitionEvidence(ctx, x.Repo, x.Workstream, x.Trigger == intake.TriggerShedConcluded)
	if err != nil {
		return nil, err
	}
	if x.Machine == lifecycle.DependencyMachine {
		spec, group, found, err := x.Repo.ProjectSpecOf(x.Workstream)
		if err != nil {
			return nil, err
		}
		section := decisioncontext.Section{Label: "Effective shared project contracts and graph", Source: decisioncontext.Source{Kind: "exit", ID: router.OccurrenceKey(x) + "/project-spec"}, Required: true, Availability: decisioncontext.Empty, Detail: "No shared project spec is recorded for this workstream."}
		if found {
			body, err := json.Marshal(spec)
			if err != nil {
				return nil, err
			}
			section.Availability, section.Content = decisioncontext.Available, string(body)
			section.Detail = fmt.Sprintf("Effective project spec selected by Go ProjectSpecOf for workgroup %s, including approved shared revisions where applicable. This is a derived view; no independent document revision is claimed.", group)
		}
		sections = append(sections, section)
	}
	if x.Machine != lifecycle.DriftMachine && x.Trigger != intake.TriggerStalled {
		return sections, nil
	}
	docs, err := trace.Read[trace.Document](x.Repo, x.Workstream)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		if x.Machine == lifecycle.DriftMachine && strings.HasPrefix(d.Path, "drift/") ||
			x.Trigger == intake.TriggerStalled && d.ID == delivery.FinalReportDocument {
			sections = append(sections, decisioncontext.Section{Label: fmt.Sprintf("Routing history %s revision %d", d.ID, d.Revision), Source: decisioncontext.Source{Kind: "document", ID: d.ID, Revision: d.Revision}, Required: true, Availability: decisioncontext.Available, Content: d.Content})
		}
	}
	if x.Machine == lifecycle.DriftMachine {
		responses, err := trace.Read[trace.TurnResponse](x.Repo, x.Workstream)
		if err != nil {
			return nil, err
		}
		for _, r := range responses {
			if r.AgentID != intake.DriftMasonAgent && r.AgentID != intake.DriftReviewerAgent {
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
			sections = append(sections, decisioncontext.Section{Label: "Drift turn " + r.ID, Source: decisioncontext.Source{Kind: "turn-response", ID: r.ID, Revision: r.Revision}, Required: true, Availability: decisioncontext.Available, Content: string(body),
				Detail: "Failure and final outcome support repeated-failure judgments. Prompts and session transcripts are intentionally excluded."})
		}
	}
	return sections, nil
}

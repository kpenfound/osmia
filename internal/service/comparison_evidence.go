package service

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/trace"
)

var comparisonFields = []string{"Queue time", "Owner waiting", "First PR", "First CI", "Merge", "Cost and coverage", "Owner interactions", "Review changes", "Diff size", "Model", "Skills provenance", "Starting commits", "Cross-references", "Connection"}

func emptyComparisonAttempt(status string) api.ComparisonAttempt {
	out := api.ComparisonAttempt{State: status, Evidence: []api.ComparisonEvidence{}}
	for _, field := range comparisonFields {
		out.Evidence = append(out.Evidence, api.ComparisonEvidence{Field: field})
	}
	return out
}

func comparisonFact(out *api.ComparisonAttempt, field, value, source string, at time.Time) {
	if value == "" {
		return
	}
	item := api.ComparisonEvidence{Field: field, Value: value, Source: source}
	if !at.IsZero() {
		item.At = &at
	}
	for i, prior := range out.Evidence {
		if prior.Field == field && prior.Value == "" {
			out.Evidence[i] = item
			return
		}
	}
	out.Evidence = append(out.Evidence, item)
}

func comparisonJSON(value any) string {
	body, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(body)
}

func comparisonTiming(at, start time.Time) string {
	if at.Before(start) {
		return at.Format(time.RFC3339) + " (before this submission)"
	}
	return at.Format(time.RFC3339) + " (" + at.Sub(start).Round(time.Second).String() + " after acceptance)"
}

func kitchenComparisonEvidence(view state.OrderView) api.ComparisonAttempt {
	out := emptyComparisonAttempt("accepted; execution unavailable")
	var firstStart time.Time
	facts := map[string]state.Entry{}
	entries := append(append([]state.Entry{}, view.Activity...), view.Conversation...)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Sequence < entries[j].Sequence })
	for _, entry := range entries {
		obs := entry.Event.Observation
		if obs == nil {
			continue
		}
		source := string(entry.Event.ID) + " " + comparisonJSON(obs.Source)
		at := entry.Event.At
		switch obs.Kind {
		case state.TurnStarted:
			out.State = "last observed running"
			if firstStart.IsZero() || at.Before(firstStart) {
				firstStart = at
			}
		case state.TurnEnded:
			out.State = "last observed quiet"
		}
		comparisonFact(&out, "Model", obs.Model, source, at)
		if obs.Cost != nil {
			amount := "Amount unavailable"
			if obs.Cost.USD != nil {
				amount = fmt.Sprintf("USD %g", *obs.Cost.USD)
			}
			comparisonFact(&out, "Cost and coverage", amount+"; "+string(obs.Cost.Coverage)+"; "+obs.Cost.Helpers, source+" "+comparisonJSON(obs.Cost.Source), at)
		}
		if obs.Skills != nil {
			comparisonFact(&out, "Skills provenance", strings.TrimSpace(obs.Skills.Source+" "+obs.Skills.Revision+" "+obs.Skills.Artifact), source+" "+comparisonJSON(obs.Skills), at)
		}
		for _, commit := range obs.StartingCommits {
			comparisonFact(&out, "Starting commits", commit.Repository+" "+commit.Commit, source, at)
		}
		if obs.Kind == "cross-reference" {
			comparisonFact(&out, "Cross-references", obs.Text, source, at)
		}
		if obs.PullRequest != nil {
			pr := obs.PullRequest
			key := fmt.Sprintf("%s#%d", pr.Repository, pr.Number)
			if pr.Details != nil || pr.Detached {
				facts[key] = entry
			}
		}
	}
	if !firstStart.IsZero() {
		comparisonFact(&out, "Queue time", firstStart.Sub(view.Order.AcceptedAt).Round(time.Second).String()+" until first observed turn", "order acceptance and turn-started observation", firstStart)
	}
	interactions := 0
	for _, entry := range view.Conversation {
		if entry.Event.Message != nil && entry.Event.Message.Author == state.Owner {
			interactions++
		}
	}
	comparisonFact(&out, "Owner interactions", fmt.Sprint(interactions)+" accepted owner messages; initial brief excluded", "server conversation", time.Time{})
	keys := make([]string, 0, len(facts))
	for key := range facts {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var firstPR, firstCI api.ComparisonEvidence
	var firstPRAt, firstCIAt time.Time
	for _, key := range keys {
		entry := facts[key]
		pr := entry.Event.Observation.PullRequest
		if pr.Detached {
			continue
		}
		detail := pr.Details
		provenance := key + " " + string(entry.Event.ID) + " association " + comparisonJSON(pr.Association)
		if !pr.Confirmed {
			provenance += " (association unconfirmed)"
		}
		if detail.CreatedAt != nil {
			if firstPRAt.IsZero() || detail.CreatedAt.Before(firstPRAt) {
				firstPRAt = *detail.CreatedAt
				at := pr.ObservedAt
				firstPR = api.ComparisonEvidence{Value: key + " " + comparisonTiming(firstPRAt, view.Order.AcceptedAt), Source: provenance, At: &at}
			}
		}
		if detail.MergedAt != nil {
			comparisonFact(&out, "Merge", key+" "+comparisonTiming(*detail.MergedAt, view.Order.AcceptedAt), provenance, pr.ObservedAt)
		}
		if detail.Additions != nil && detail.Deletions != nil {
			comparisonFact(&out, "Diff size", fmt.Sprintf("%s head %s: +%d / -%d", key, pr.Head, *detail.Additions, *detail.Deletions), provenance, pr.ObservedAt)
		}
		for _, check := range detail.Checks {
			if check.Head == pr.Head && !check.At.IsZero() && (firstCIAt.IsZero() || check.At.Before(firstCIAt)) {
				firstCIAt = check.At
				at := pr.ObservedAt
				firstCI = api.ComparisonEvidence{Value: key + " " + check.Name + ": " + check.State + " " + comparisonTiming(check.At, view.Order.AcceptedAt) + " (current head)", Source: provenance + " " + check.ID, At: &at}
			}
		}
		for _, comment := range detail.Comments {
			comparisonFact(&out, "Review changes", comment.Author+" "+comment.Kind+" "+comment.State+" head "+comment.Head+": "+comment.Text, provenance+" "+comment.ID, comment.At)
		}
	}
	for field, evidence := range map[string]api.ComparisonEvidence{"First PR": firstPR, "First CI": firstCI} {
		if evidence.At != nil {
			comparisonFact(&out, field, evidence.Value, evidence.Source, *evidence.At)
		}
	}
	return out
}

func comparisonCrossReferences(out *api.ComparisonResponse, view state.OrderView) {
	for _, evidence := range out.WorkgroupAttempt.Evidence {
		if evidence.Field != "First PR" || evidence.Value == "" {
			continue
		}
		url := strings.Fields(evidence.Value)[0]
		if !strings.HasPrefix(url, "https://") {
			continue
		}
		for _, entry := range view.Conversation {
			text := ""
			if entry.Event.Message != nil {
				text = entry.Event.Message.Text
			}
			if entry.Event.Observation != nil {
				text = entry.Event.Observation.Text
			}
			if strings.Contains(text, url) {
				comparisonFact(&out.KitchenAttempt, "Cross-references", "Supplied conversation references workgroup PR "+url, string(entry.Event.ID), entry.Event.At)
			}
		}
	}
	seen := map[string]bool{}
	for _, entry := range view.Activity {
		obs := entry.Event.Observation
		if obs == nil || obs.PullRequest == nil || obs.PullRequest.Details == nil {
			continue
		}
		url := obs.PullRequest.Details.Pull.URL
		if url == "" || seen[url] {
			continue
		}
		seen[url] = true
		for _, message := range out.WorkgroupConversation {
			if strings.Contains(message.Text, url) {
				comparisonFact(&out.WorkgroupAttempt, "Cross-references", "Supplied conversation references kitchen PR "+url, message.Turn, message.At)
			}
		}
	}
}

func (s *Service) comparedWorkgroupEvidence(pin state.Comparison) api.ComparisonAttempt {
	out := emptyComparisonAttempt("pending")
	repo, err := s.repository(pin.Design.Project)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	streams, err := repo.Workstreams()
	if err != nil {
		out.Error = err.Error()
		return out
	}
	exists := false
	for _, stream := range streams {
		if stream == pin.Workstream {
			exists = true
		}
	}
	if !exists {
		return out
	}
	feature, err := repo.Workflow(pin.Workstream, trace.FeatureSubject)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	if feature.Value != "" {
		out.State = feature.Value
	}
	selected, found, err := intake.DesignSelectionOf(repo, pin.Workstream)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	if found {
		var states []string
		for _, member := range selected.Members {
			memberRepo, err := s.repository(member.Repo)
			if err != nil {
				out.Error = err.Error()
				continue
			}
			if err := workgroupComparisonEvidence(&out, memberRepo, member.Workstream, pin.PinnedAt); err != nil {
				out.Error = err.Error()
			}
			feature, err := memberRepo.Workflow(member.Workstream, trace.FeatureSubject)
			if err != nil {
				out.Error = err.Error()
			} else {
				value := feature.Value
				if value == "" {
					value = "starting"
				}
				states = append(states, string(member.Repo)+": "+value)
			}
		}
		if len(states) > 0 {
			out.State = strings.Join(states, "; ")
		}
	} else if err := workgroupComparisonEvidence(&out, repo, pin.Workstream, pin.PinnedAt); err != nil {
		out.Error = err.Error()
	}
	if conversation, refusal := s.conversationList(string(pin.Workstream)); refusal == nil {
		count := 0
		for _, entry := range conversation.Entries {
			if entry.Kind == "message" {
				count++
			}
		}
		comparisonFact(&out, "Owner interactions", fmt.Sprint(count)+" owner messages; design transcript excluded", "workgroup conversation", time.Time{})
	}
	return out
}

func workgroupComparisonEvidence(out *api.ComparisonAttempt, repo *trace.Repository, stream config.WorkstreamID, pinned time.Time) error {
	source := string(repo.Project()) + "/" + string(stream) + "/"
	sealed, doc, found, err := seal.Latest(repo, stream)
	if err != nil {
		return err
	}
	if found {
		comparisonFact(out, "Starting commits", sealed.Base.Commit+" (base pinned at ratification)", source+doc.Path, doc.At)
	}
	costs, err := trace.Read[trace.Cost](repo, stream)
	if err != nil {
		return err
	}
	for _, cost := range costs {
		value := "Unavailable amount; recorded factory turn only"
		if cost.Entry.Usage.CostKnown {
			value = fmt.Sprintf("USD %g; known; recorded factory turn only", cost.Entry.Usage.CostUSD)
		}
		comparisonFact(out, "Cost and coverage", value, source+cost.ID, cost.At)
	}
	turns, err := trace.Read[trace.TurnRequest](repo, stream)
	if err != nil {
		return err
	}
	for _, turn := range turns {
		comparisonFact(out, "Model", turn.Profile.Model+" ("+turn.Profile.Backend+")", source+turn.ID, turn.At)
	}
	responses, err := trace.Read[trace.TurnResponse](repo, stream)
	if err != nil {
		return err
	}
	var firstTurn *trace.TurnResponse
	for i := range responses {
		if firstTurn == nil || responses[i].Result.StartedAt.Before(firstTurn.Result.StartedAt) {
			firstTurn = &responses[i]
		}
	}
	if firstTurn != nil {
		comparisonFact(out, "Queue time", "First recorded factory turn "+comparisonTiming(firstTurn.Result.StartedAt, pinned), source+firstTurn.ID, firstTurn.At)
	}
	questions, err := repo.Questions(stream)
	if err != nil {
		return err
	}
	rulings, err := trace.Read[trace.Ruling](repo, stream)
	if err != nil {
		return err
	}
	for _, question := range questions {
		if question.Latest.SentToOwner == "" {
			continue
		}
		value := "Escalated question " + question.Latest.ID + " waiting since " + question.Latest.At.Format(time.RFC3339)
		var ownerRuling *trace.Ruling
		for i := range rulings {
			ruling := &rulings[i]
			if ruling.QuestionID == question.Latest.ID && ruling.Decision == trace.DecisionRuling && ruling.Actor.Kind == "owner" && (ownerRuling == nil || ruling.At.Before(ownerRuling.At)) {
				ownerRuling = ruling
			}
		}
		if ownerRuling != nil {
			value = "Escalated question " + question.Latest.ID + ": " + ownerRuling.At.Sub(question.Latest.At).Round(time.Second).String() + " until owner ruling"
		} else if question.State != trace.QuestionEscalated {
			continue
		}
		comparisonFact(out, "Owner waiting", value, source+question.Latest.ID, question.Latest.At)
	}
	pushes, err := delivery.Pushes(repo, stream)
	if err != nil {
		return err
	}
	if len(pushes) > 0 {
		first := pushes[0]
		comparisonFact(out, "First PR", first.URL+" first recorded push "+comparisonTiming(first.At, pinned), source+first.Operation, first.At)
	}
	documents, err := trace.Read[trace.Document](repo, stream)
	if err != nil {
		return err
	}
	var firstChecks *trace.Document
	for _, d := range documents {
		switch {
		case strings.HasPrefix(d.ID, "final-checks-"):
			if firstChecks == nil || d.At.Before(firstChecks.At) {
				copied := d
				firstChecks = &copied
			}
		case d.ID == delivery.FinalReportDocument:
			var report api.FinalReport
			if err := json.Unmarshal([]byte(d.Content), &report); err != nil {
				return err
			}
			comparisonFact(out, "Review changes", report.Summary+" "+comparisonJSON(report.Findings), source+d.Path+fmt.Sprintf(" revision %d", d.Revision), d.At)
		case d.ID == delivery.MergeDocument:
			comparisonFact(out, "Merge", "merge observed "+comparisonTiming(d.At, pinned), source+d.Path, d.At)
		case d.ID == delivery.LandingDocument:
			comparisonFact(out, "Merge", "landed "+comparisonTiming(d.At, pinned), source+d.Path, d.At)
		}
	}
	if firstChecks != nil {
		var run delivery.FinalCheckRun
		if err := json.Unmarshal([]byte(firstChecks.Content), &run); err != nil {
			return err
		}
		kind := "local factory checks"
		if run.Source == api.CheckSourcePullRequest {
			kind = "pull request CI"
		}
		comparisonFact(out, "First CI", run.Status+" on "+run.Commit+" (first recorded "+kind+")", source+firstChecks.Path+fmt.Sprintf(" revision %d", firstChecks.Revision), firstChecks.At)
	}
	return nil
}

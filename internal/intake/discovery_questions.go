package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/trace"
)

// The states of an owner question about a discovery. A question is pending
// from the moment the manager raises it until the owner rules, ruled until a
// disposition of the discovery is recorded, and settled from then on.
const (
	DiscoveryQuestionPending = "pending"
	DiscoveryQuestionRuled   = "ruled"
	DiscoveryQuestionSettled = "settled"
)

// DiscoveryQuestion is a revision of owner-questions/<discovery>.json: the
// owner question a manager raised about a necessary discovery that approved
// intent cannot settle. Workstream is the member workstream that holds the
// discovery and Manager the workstream of the manager conversation that raised
// it, which differ when a shared manager acts for a member. Number is the
// project's inbox number the owner answers it by. Ruling is the owner's text
// once State is ruled, and Settled says which disposition settled the question.
type DiscoveryQuestion struct {
	Discovery      string              `json:"discovery"`
	Workstream     config.WorkstreamID `json:"workstream"`
	Manager        config.WorkstreamID `json:"manager"`
	Number         int                 `json:"number"`
	Criterion      string              `json:"criterion"`
	Question       string              `json:"question"`
	Conflict       string              `json:"conflict"`
	Blocked        string              `json:"blocked"`
	Options        []string            `json:"options"`
	Recommendation string              `json:"recommendation"`
	RaisedBy       string              `json:"raised_by"`
	RaisedAt       time.Time           `json:"raised_at"`
	State          string              `json:"state"`
	Ruling         string              `json:"ruling,omitempty"`
	RuledAt        time.Time           `json:"ruled_at,omitzero"`
	Settled        string              `json:"settled,omitempty"`
}

// RecordedDiscoveryQuestion is the latest revision of a discovery's owner
// question with the document that holds it.
type RecordedDiscoveryQuestion struct {
	DiscoveryQuestion
	Document trace.Document
}

// DiscoveryQuestionPath is the document path of the owner question about the
// discovery id.
func DiscoveryQuestionPath(id string) string { return "owner-questions/" + id + ".json" }

// DiscoveryQuestionID is the document ID, and the workflow subject, of the
// owner question about the discovery id.
func DiscoveryQuestionID(id string) string { return "owner-question-" + id }

// LatestDiscoveryQuestion returns the latest revision of the owner question
// about the discovery id of stream, and whether one is recorded.
func LatestDiscoveryQuestion(repo *trace.Repository, stream config.WorkstreamID, id string) (RecordedDiscoveryQuestion, bool, error) {
	docs, err := trace.DocumentsByID(repo, stream, DiscoveryQuestionID(id))
	if err != nil {
		return RecordedDiscoveryQuestion{}, false, err
	}
	var latest trace.Document
	for _, d := range docs {
		if d.Path == DiscoveryQuestionPath(id) && d.Revision > latest.Revision {
			latest = d
		}
	}
	if latest.Revision == 0 {
		return RecordedDiscoveryQuestion{}, false, nil
	}
	return decodeDiscoveryQuestion(latest)
}

// DiscoveryQuestions returns the latest revision of every owner question
// about a discovery of stream, by discovery ID.
func DiscoveryQuestions(repo *trace.Repository, stream config.WorkstreamID) ([]RecordedDiscoveryQuestion, error) {
	docs, err := trace.Documents(repo, stream, false, "owner-questions/")
	if err != nil {
		return nil, err
	}
	latest := map[string]trace.Document{}
	for _, d := range docs {
		if strings.HasPrefix(d.Path, "owner-questions/") && d.Revision > latest[d.ID].Revision {
			latest[d.ID] = d
		}
	}
	var out []RecordedDiscoveryQuestion
	for _, id := range slices.Sorted(maps.Keys(latest)) {
		q, _, err := decodeDiscoveryQuestion(latest[id])
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, nil
}

func decodeDiscoveryQuestion(d trace.Document) (RecordedDiscoveryQuestion, bool, error) {
	var q DiscoveryQuestion
	if err := json.Unmarshal([]byte(d.Content), &q); err != nil {
		return RecordedDiscoveryQuestion{}, false, fmt.Errorf("%s revision %d: %w", d.Path, d.Revision, err)
	}
	return RecordedDiscoveryQuestion{DiscoveryQuestion: q, Document: d}, true, nil
}

// DiscoveryQuestionRevision returns the next revision of the recorded owner
// question q holding next, and the transition that moves its workflow subject
// from q's state to next's in the same commit. The transition carries no
// event; the caller adds the notice its move needs.
func DiscoveryQuestionRevision(repo *trace.Repository, q RecordedDiscoveryQuestion, next DiscoveryQuestion, actor trace.Actor, cause string, reason string, at time.Time) (trace.Document, trace.Transaction, error) {
	stream := next.Workstream
	subject := DiscoveryQuestionID(next.Discovery)
	state, err := repo.Workflow(stream, subject)
	if err != nil {
		return trace.Document{}, trace.Transaction{}, err
	}
	content, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return trace.Document{}, trace.Transaction{}, err
	}
	revision := q.Document.Revision + 1
	h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: subject, Revision: revision, Project: repo.Project(), Workstream: stream, At: at, Actor: actor, Cause: cause}
	doc := trace.Document{Header: h, Path: DiscoveryQuestionPath(next.Discovery), Content: string(content) + "\n"}
	h.Schema, h.ID, h.Revision = "osmia.trace.transition", fmt.Sprintf("%s-%d", subject, revision), 1
	tx := trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: h, Subject: subject, From: state.Value, To: next.State, Reason: reason}}
	return doc, tx, nil
}

// RuleDiscoveryQuestion records text as the owner's ruling on the pending
// owner question about a discovery whose inbox number is number, in one of
// repository's workstreams, and raises one notice for the manager in the
// same commit, which delivers the ruling with its discovery and member
// workstream to the manager that workstream's events reach. Only the owner
// rules: an actor other than an owner fails and writes nothing, because these
// questions are raised when approved intent cannot settle the discovery and
// no agent or automatic decision answers them. A number no such question
// carries fails with trace.ErrInboxEntry; a question of an abandoned
// workstream with trace.ErrFeatureState; and a question already ruled or
// settled with trace.ErrRuled, unless it was ruled with this same text, which
// returns the recorded question and writes nothing again.
func RuleDiscoveryQuestion(ctx context.Context, repository *trace.Repository, number int, text string, owner trace.Actor, at time.Time) (DiscoveryQuestion, error) {
	if owner.Kind != "owner" {
		return DiscoveryQuestion{}, errors.New("only the owner rules on an owner question about a discovery")
	}
	if strings.TrimSpace(text) == "" || at.IsZero() {
		return DiscoveryQuestion{}, errors.New("a ruling needs text and a timestamp")
	}
	streams, err := repository.Workstreams()
	if err != nil {
		return DiscoveryQuestion{}, err
	}
	for _, stream := range streams {
		if err := ctx.Err(); err != nil {
			return DiscoveryQuestion{}, err
		}
		recorded, err := DiscoveryQuestions(repository, stream)
		if err != nil {
			return DiscoveryQuestion{}, err
		}
		i := slices.IndexFunc(recorded, func(q RecordedDiscoveryQuestion) bool { return q.Number == number })
		if i < 0 {
			continue
		}
		q := recorded[i]
		if q.State != DiscoveryQuestionPending {
			if q.State == DiscoveryQuestionRuled && q.Ruling == text {
				return q.DiscoveryQuestion, nil
			}
			return q.DiscoveryQuestion, fmt.Errorf("%w: %d", trace.ErrRuled, number)
		}
		feature, err := repository.Workflow(stream, trace.FeatureSubject)
		if err != nil {
			return DiscoveryQuestion{}, err
		}
		if feature.Value == AbandonedState {
			return q.DiscoveryQuestion, trace.ErrFeatureState
		}
		next := q.DiscoveryQuestion
		next.State, next.Ruling, next.RuledAt = DiscoveryQuestionRuled, text, at
		doc, tx, err := DiscoveryQuestionRevision(repository, q, next, owner, fmt.Sprintf("inbox-%d", number), fmt.Sprintf("The owner ruled on inbox entry %d, the owner question about discovery %s", number, q.Discovery), at)
		if err != nil {
			return DiscoveryQuestion{}, err
		}
		tx.Events = []trace.Event{trace.Notice(tx.Transition.ID, "owner-ruling", DiscoveryRulingNotice(next))}
		if _, err := repository.RecordDocumentsWith(ctx, []trace.Document{doc}, tx); err != nil {
			return DiscoveryQuestion{}, err
		}
		return next, nil
	}
	return DiscoveryQuestion{}, fmt.Errorf("%w: %d", trace.ErrInboxEntry, number)
}

// DiscoveryRulingNotice is the notice that delivers the owner's ruling on q to
// the manager: the discovery, its member workstream and criterion, the ruling,
// and how the manager carries it out.
func DiscoveryRulingNotice(q DiscoveryQuestion) string {
	return fmt.Sprintf("The owner ruled on inbox entry %d, the owner question about necessary discovery %s of workstream %s (criterion %s). The question was: %s\nThe owner's ruling: %s\n"+
		"The ruling is recorded as the owner's authority for this discovery and is not a disposition by itself: the discovery stays open and blocks assembly until a disposition is recorded. "+
		"Carry the ruling out. To decline the discovery, retain it as a suggestion or assign it as the ruling says, call record_discovery with workstream %s, its id and revision, that disposition, a reason quoting the ruling, and owner_ruling %d; it needs no decide call. "+
		"When the ruling calls for a spec or plan revision first, such as adding a project or new units, commission it with route_amendment and record the disposition once that revision is decided. Tell the owner what you did.",
		q.Number, q.Discovery, q.Workstream, q.Criterion, strings.TrimSpace(q.Question), strings.TrimSpace(q.Ruling), q.Workstream, q.Number)
}

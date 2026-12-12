package initiative

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

var noArgs = json.RawMessage(`{"type":"object","properties":{}}`)

func (run *activation) tools() []turns.Tool {
	return []turns.Tool{
		{Name: "list_work", Description: "List all queued designs and live workgroups naming this project. Each gives its id, title, projects, status and proposing initiative if any. Queue positions start at 1. Each workgroup includes its original projects and the states of all remaining members. Its status is this project's state or that of a remaining member.", Schema: noArgs, Call: run.list},
		{Name: "read_brief", Description: "Give a design or workgroup id from list_work to read its full current Markdown brief.", Schema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`), Call: run.brief},
		{Name: "read_suggestions", Description: "Read all suggestions for this project, including those from deleted initiatives. Each gives the original design id, initiative, title, submitted brief and dated history of statuses, designs and workgroups. Use the original id for repeats.", Schema: noArgs, Call: run.memory},
		{Name: "propose", Description: "Submit one design for this project. Give a one-line title, problem or opportunity, proposed work, why_now and project goal. Cite observation ids in observations or view-relative paths in documents (charter.md for the charter). Optional links support the brief; monitor says what to track after a fix. For a repeat give the suggestion id in repeat, what changed in changed and, after a merge, evidence the fix was running in running. Returns the queued design id or a refusal reason.", Schema: proposalSchema, Call: run.propose},
		{Name: "finish", Description: "End without proposing. Give your findings and the reason for the outcome. For overlap name the list_work id in work; for repeat-suppressed name the read_suggestions id in suggestion. Returns confirmation or a refusal reason.", Schema: json.RawMessage(`{"type":"object","properties":{"outcome":{"type":"string","enum":["nothing-actionable","overlap","repeat-suppressed","insufficient-evidence"]},"reason":{"type":"string"},"findings":{"type":"string"},"work":{"type":"string"},"suggestion":{"type":"string"}},"required":["outcome","reason","findings"]}`), Call: run.finish},
	}
}

type work struct {
	ID         string            `json:"id"`
	Title      string            `json:"title"`
	Projects   []string          `json:"projects"`
	Status     string            `json:"status"`
	Position   int               `json:"position,omitempty"`
	Initiative string            `json:"initiative,omitempty"`
	States     map[string]string `json:"states,omitempty"`
}

func existing(reader *store.Reader, project string) ([]work, error) {
	queue, err := flow.ReadQueue(reader)
	if err != nil {
		return nil, err
	}
	entries := []work{}
	for _, item := range queue {
		if slices.Contains(item.Projects, project) {
			entries = append(entries, work{ID: item.ID, Title: item.Title, Projects: item.Projects, Status: item.Status, Position: item.Position})
		}
	}
	groups, err := reader.ByKind(string(machine.Workgroup))
	if err != nil {
		return nil, err
	}
	for _, group := range groups {
		var data flow.WorkgroupData
		if err := group.Decode(&data); err != nil {
			return nil, err
		}
		if !slices.Contains(data.Projects, project) {
			continue
		}
		members, err := reader.Members(group.ID)
		if err != nil {
			return nil, err
		}
		entry := work{ID: group.ID, Title: group.Name, Projects: data.Projects, States: map[string]string{}}
		for _, member := range members {
			if member.State == string(machine.Gone) {
				continue
			}
			entry.States[member.Project] = member.State
			if entry.Status == "" || member.Project == project {
				entry.Status = member.State
			}
		}
		if entry.Status != "" {
			entries = append(entries, entry)
		}
	}
	for index, entry := range entries {
		entries[index].Initiative, err = reader.Proposer(entry.ID)
		if err != nil {
			return nil, err
		}
	}
	return entries, nil
}

func (run *activation) list(ctx context.Context, _ json.RawMessage) (string, error) {
	var entries []work
	if err := run.factory.Store.View(ctx, func(reader *store.Reader) (err error) { entries, err = existing(reader, run.turn.Project); return }); err != nil {
		return "", err
	}
	if err := run.log(ctx, "input", "work", fmt.Sprintf("Listed %d designs and workgroups", len(entries))); err != nil {
		return "", err
	}
	run.listed = map[string]bool{}
	for _, entry := range entries {
		run.listed[entry.ID] = true
	}
	data, err := json.Marshal(entries)
	return string(data), err
}

func (run *activation) brief(ctx context.Context, raw json.RawMessage) (string, error) {
	var in struct{ ID string }
	if json.Unmarshal(raw, &in) != nil || !run.listed[in.ID] {
		return "", refused("give an ID returned by list_work")
	}
	var doc store.Document
	if err := run.factory.Store.View(ctx, func(reader *store.Reader) (err error) { doc, err = reader.Document(in.ID, "brief.md", 0); return }); err != nil {
		return "", refused(err.Error())
	}
	return doc.Content, run.log(ctx, "input", "brief", "Read the brief of "+in.ID)
}

func (run *activation) memory(ctx context.Context, _ json.RawMessage) (string, error) {
	var items []store.Suggestion
	if err := run.factory.Store.View(ctx, func(reader *store.Reader) (err error) {
		items, err = flow.Suggestions(reader, run.turn.Project)
		return
	}); err != nil {
		return "", err
	}
	if err := run.log(ctx, "input", "suggestions", fmt.Sprintf("Read %d suggestions", len(items))); err != nil {
		return "", err
	}
	run.suggestions = map[string]bool{}
	for _, item := range items {
		run.suggestions[item.ID] = true
	}
	if items == nil {
		return "[]", nil
	}
	data, err := json.Marshal(items)
	return string(data), err
}

func (run *activation) check(tx *store.Tx) error {
	turn, err := tx.Reader().Turn(run.turn.ID)
	if err != nil {
		return err
	}
	if turn.State != store.TurnRunning || turn.Attempt != run.turn.Attempt {
		return refused("this attempt has ended")
	}
	if turn.Outcome != "" {
		return refused("this activation already ended as " + turn.Outcome)
	}
	return nil
}

func (run *activation) finish(ctx context.Context, raw json.RawMessage) (string, error) {
	var result conclusion
	if json.Unmarshal(raw, &result) != nil || strings.TrimSpace(result.Reason) == "" {
		return "", refused("give a quiet outcome and a reason")
	}
	switch result.Outcome {
	case "nothing-actionable", "insufficient-evidence":
	case "overlap":
		if !run.listed[result.Work] {
			return "", refused("name the covering work returned by list_work")
		}
	case "repeat-suppressed":
		if !run.suggestions[result.Suggestion] {
			return "", refused("name the suggestion returned by read_suggestions")
		}
	default:
		return "", refused("choose a quiet outcome")
	}
	result.Design = ""
	err := run.factory.Store.Update(ctx, func(tx *store.Tx) error {
		if err := run.check(tx); err != nil {
			return err
		}
		return turns.Record(tx, run.turn.ID, result.Outcome, result)
	})
	return "Outcome recorded. End the turn.", err
}

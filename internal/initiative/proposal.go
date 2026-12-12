package initiative

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

var proposalSchema = json.RawMessage(`{
 "type":"object","properties":{
 "title":{"type":"string"},"problem":{"type":"string"},"work":{"type":"string"},
 "why_now":{"type":"string"},"goal":{"type":"string"},
 "observations":{"type":"array","items":{"type":"string"}},
 "documents":{"type":"array","items":{"type":"string"}},
 "links":{"type":"array","items":{"type":"string"}},"monitor":{"type":"string"},
 "repeat":{"type":"string"},"changed":{"type":"string"},"running":{"type":"string"}
 },"required":["title","problem","work","why_now","goal"]}`)

type proposal struct {
	Title        string
	Problem      string
	Work         string
	WhyNow       string `json:"why_now"`
	Goal         string
	Observations []string
	Documents    []string
	Links        []string
	Monitor      string
	Repeat       string
	Changed      string
	Running      string
}

func (run *activation) document(path string) bool {
	if path == "charter.md" && run.charter != "" {
		return true
	}
	if !fs.ValidPath(path) {
		return false
	}
	file, err := os.OpenInRoot(run.view, path)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	return err == nil && info.Mode().IsRegular()
}

func (run *activation) support(in proposal) (string, time.Time, error) {
	if len(in.Observations)+len(in.Documents) == 0 {
		return "", time.Time{}, refused("cite at least one observation or project document")
	}
	var evidence strings.Builder
	var latest time.Time
	for _, id := range in.Observations {
		item, ok := run.observations[id]
		if !ok {
			return "", time.Time{}, refused(fmt.Sprintf("observation %q was not returned by this activation", id))
		}
		start := item.At
		if item.Window != nil {
			start = item.Window.Start
		}
		if start.After(latest) {
			latest = start
		}
		body, err := json.MarshalIndent(item, "", "  ")
		if err != nil {
			return "", time.Time{}, err
		}
		fmt.Fprintf(&evidence, "\n```json\n%s\n```\n", body)
	}
	for _, path := range in.Documents {
		if !run.document(path) {
			return "", time.Time{}, refused(fmt.Sprintf("%q is not the charter or a file in the project view", path))
		}
		fmt.Fprintf(&evidence, "\nProject document: `%s`\n", path)
	}
	return evidence.String(), latest, nil
}

func (in proposal) repeat(reader *store.Reader, project string, latest time.Time) (string, error) {
	if in.Repeat == "" {
		return "", nil
	}
	earlier, err := flow.ReadSuggestion(reader, project, in.Repeat)
	if errors.Is(err, store.ErrNotFound) {
		return "", refused("repeat must name a suggestion of this project")
	}
	if err != nil {
		return "", err
	}
	last := earlier.History[len(earlier.History)-1]
	switch last.Status {
	case "discarded", "abandoned", "closed", "merged":
	default:
		return "", refused("that suggestion is already covered in the queue, design or work")
	}
	if strings.TrimSpace(in.Changed) == "" {
		return "", refused("state what changed since that suggestion")
	}
	if last.Status == "merged" {
		if strings.TrimSpace(in.Running) == "" {
			return "", refused("state what shows the merged fix was running when observed")
		}
		if !latest.After(last.At) {
			return "", refused("cite an event or a complete observation window starting after the merge")
		}
	}
	note := fmt.Sprintf("\n## Earlier suggestion\n\n%s (%s), %s at %s.\n\nWhat changed: %s\n", earlier.Title, earlier.ID, last.Status, last.At.Format(time.RFC3339Nano), in.Changed)
	if in.Running != "" {
		note += "\nEvidence the fix was running: " + in.Running + "\n"
	}
	return note, nil
}

func (in proposal) write(name, support, repeat string) string {
	var brief strings.Builder
	fmt.Fprintf(&brief, "# %s\n\nProposed by the %s initiative.\n\n## Problem or opportunity\n\n%s\n\n## Support\n%s", in.Title, name, in.Problem, support)
	for _, link := range in.Links {
		fmt.Fprintf(&brief, "\n- %s\n", link)
	}
	fmt.Fprintf(&brief, "%s\n## Proposed work\n\n%s\n\n## Why now\n\n%s\n\n## Project goal\n\n%s\n", repeat, in.Work, in.WhyNow, in.Goal)
	if in.Monitor != "" {
		fmt.Fprintf(&brief, "\n## What to monitor\n\n%s\n", in.Monitor)
	}
	return brief.String()
}

func (run *activation) propose(ctx context.Context, raw json.RawMessage) (string, error) {
	if run.listed == nil {
		return "", refused("call list_work before proposing")
	}
	if run.suggestions == nil {
		return "", refused("call read_suggestions before proposing")
	}
	var in proposal
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", refused(err.Error())
	}
	if strings.TrimSpace(in.Goal) == "" {
		return "", refused("name the project goal this proposal serves")
	}
	if strings.TrimSpace(in.Problem) == "" || strings.TrimSpace(in.Work) == "" || strings.TrimSpace(in.WhyNow) == "" {
		return "", refused("give the problem, proposed work and why it makes sense now")
	}
	support, latest, err := run.support(in)
	if err != nil {
		return "", err
	}
	var item flow.QueueItem
	err = run.factory.Store.Update(ctx, func(tx *store.Tx) error {
		if err := run.check(tx); err != nil {
			return err
		}
		repeat, err := in.repeat(tx.Reader(), run.turn.Project, latest)
		if err != nil {
			return err
		}
		brief := in.write(run.def.Name, support, repeat)
		item, err = run.factory.Propose(tx, flow.Proposal{Title: in.Title, Brief: brief, Projects: []string{run.turn.Project}})
		if err != nil {
			return err
		}
		if err := flow.RememberSuggestion(tx, run.def.Name, item, brief); err != nil {
			return err
		}
		result := conclusion{Outcome: "proposed", Design: item.ID, Reason: item.Title, Findings: in.Problem}
		return turns.Record(tx, run.turn.ID, result.Outcome, result)
	})
	if err != nil {
		return "", err
	}
	return "Proposed " + item.ID + ". End the turn.", nil
}

package flow

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

// CorrectionContext gives a builder or reviewer the original request and
// earlier attempts on this workstream alongside the current specification.
func (f *Factory) CorrectionContext(r *store.Reader, ws store.Subject, b *strings.Builder) error {
	brief, err := r.Document(ws.Workgroup, briefPath, 0)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	section(b, "The workgroup's brief", brief.Content)
	history, err := f.correctionHistory(r, ws)
	if err != nil {
		return err
	}
	section(b, "Earlier work on this branch", history)
	return nil
}

func (f *Factory) correctionHistory(r *store.Reader, ws store.Subject) (string, error) {
	subjects, err := r.SubjectsOf(ws.ID)
	if err != nil {
		return "", err
	}
	type entry struct {
		at   time.Time
		text string
		unit bool
	}
	var entries []entry
	names := map[string]string{}
	for _, s := range subjects {
		names[s.ID] = s.Name
		if s.Kind != string(machine.Revision) || (s.State != string(machine.Applied) && s.State != string(machine.Rejected)) {
			continue
		}
		d, err := decode[RevisionData](s)
		if err != nil {
			return "", err
		}
		title := "Applied revision: " + s.Name
		if s.State == string(machine.Rejected) {
			title = fmt.Sprintf("Rejected revision %s (not approved): %s", s.ID, s.Name)
			answers, err := r.AnsweredDecisionsOn(s.ID)
			if err != nil {
				return "", err
			}
			for _, decision := range answers {
				if a := decision.Answer; a.Option == "reject" {
					title += fmt.Sprintf("\nRejected by %s: %s", a.By, firstNonEmpty(a.Text, "No written reason given."))
				}
			}
			if len(d.Objections) > 0 {
				title += "\nCommittee objections:\n" + renderObjections(d.Objections)
			}
		}
		entries = append(entries, entry{at: s.Updated, text: fmt.Sprintf("%s\n%s\nReason: %s\nArchitect: %s", title, openedBy(d), d.Reason, d.RenderAccount())})
	}
	completed, err := r.CompletedTurns(ws.ID)
	if err != nil {
		return "", err
	}
	data, err := Workstream(ws)
	if err != nil {
		return "", err
	}
	if data.DeliveryRounds > data.Reviews {
		number := data.Reviews
		for i, turn := range slices.Backward(completed) {
			if turn.Type == "review-final" && turn.Outcome == "reviewed" {
				completed[i].Cause = reviewCause(number)
				number--
			}
		}
	}
	for _, t := range completed {
		recap := f.Turns.Types[t.Type].Recap
		if recap == nil {
			continue
		}
		text, err := recap(t)
		if err != nil {
			return "", fmt.Errorf("read report of turn %s: %w", t.ID, err)
		}
		if text == "" {
			continue
		}
		if t.Subject != ws.ID {
			text = firstNonEmpty(names[t.Subject], t.Subject) + " — " + text
		}
		entries = append(entries, entry{at: t.Ended, text: text, unit: t.Subject != ws.ID})
	}
	if len(entries) == 0 {
		return "", nil
	}
	slices.SortStableFunc(entries, func(a, b entry) int { return b.at.Compare(a.at) })
	var b strings.Builder
	b.WriteString("Most recent first. These reports describe earlier attempts, not additional requirements. A suggested fix is not a decision.\n")
	const limit = 32 << 10
	unitBudget := limit / 2
	omitted := false
	for _, e := range entries {
		n := min(8<<10, limit-b.Len())
		if e.unit {
			n = min(n, unitBudget)
		}
		if n <= 0 {
			omitted = true
			continue
		}
		text := strings.TrimSpace(e.text)
		if len(text) > n {
			text = strings.ToValidUTF8(text[:n], "") + " [excerpt]"
		}
		fmt.Fprintf(&b, "\n%s\n", text)
		if e.unit {
			unitBudget -= len(text)
		}
	}
	if omitted {
		b.WriteString("\n[older reports omitted]\n")
	}
	return b.String(), nil
}

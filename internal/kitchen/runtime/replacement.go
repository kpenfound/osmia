package runtime

import (
	"errors"
	"strings"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// SelectReplacement applies an explicit owner choice after a proven unavailable native resume.
// It retains the same directory, original native identity and locally observed transcript.
func (r *Runtime) SelectReplacement(order state.OrderID, attempt string, conversation state.ConversationID, evidence state.EventID) error {
	if attempt == "" || conversation == "" || evidence == "" {
		return errors.New("replacement requires an explicit owner choice and unavailable-resume evidence")
	}
	lock, err := localstate.TryOpen(r.options.Directory, "invocation:"+string(order))
	if err != nil {
		return err
	}
	defer lock.Close()
	return r.update(order, func(record *Record) error {
		if record.Conversation == conversation && record.ReplacementEvidence == evidence {
			return nil
		}
		s := record.Attempt.Submission
		if record.Attempt.ID != attempt || record.Attempt.Mode != "resume" || s.Acceptance != NotStarted || !s.ResumeUnavailable || record.Phase != Quiet || record.NativeSession == "" {
			return errors.New("native continuation is not proven unavailable before new work")
		}
		for _, stop := range record.Stops {
			if stop.Result.Stage != "confirmed" {
				return errors.New("stop outcome remains unresolved")
			}
		}
		record.Originals = append(record.Originals, Original{Conversation: record.Conversation, NativeSession: record.NativeSession, Task: record.Task, Attempt: attempt, Evidence: evidence, PendingInputIncluded: true})
		var transcript strings.Builder
		transcript.WriteString("This is an owner-chosen replacement conversation in the same directory. The prior transcript below is context; it does not restore hidden native state. Inspect the existing work before acting.\n\nOriginal request:\n")
		transcript.WriteString(record.Task)
		for _, a := range append(append([]Attempt{}, record.History...), record.Attempt) {
			if a.Conversation != record.Conversation {
				continue
			}
			if a.Mode == "resume" && a.Submission.Acceptance == Accepted {
				transcript.WriteString("\n\nOwner input:\n")
				transcript.WriteString(a.Input)
			}
			for _, e := range record.Events {
				if e.Attempt == a.ID && e.Observation.Kind == Narration {
					transcript.WriteString("\n\nChef:\n")
					transcript.WriteString(e.Observation.Text)
				}
			}
		}
		transcript.WriteString("\n\nPending owner input for this replacement:\n")
		transcript.WriteString(record.Attempt.Input)
		record.Conversation, record.NativeSession = conversation, ""
		record.ReplacementEvidence, record.Task = evidence, transcript.String()
		record.Begun, record.Phase = false, Prepared
		return nil
	})
}

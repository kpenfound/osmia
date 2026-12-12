package flow

import (
	"fmt"

	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

// RememberSuggestion records the item returned by Propose and the brief
// submitted to it in the same transaction. The item's ID identifies the
// suggestion for its lifetime.
func RememberSuggestion(tx *store.Tx, initiative string, item QueueItem, brief string) error {
	return tx.InsertSuggestion(store.Suggestion{
		ID: item.ID, Project: item.Projects[0], Initiative: initiative, Title: item.Title, Brief: brief,
		History: []store.SuggestionChange{{At: tx.Now(), Status: string(machine.Proposed), Design: item.ID}},
	})
}

// Suggestions lists the project's suggestions in submission order, including
// those whose initiatives, designs or work have been deleted.
func Suggestions(reader *store.Reader, project string) ([]store.Suggestion, error) {
	return reader.Suggestions(project, "")
}

// ReadSuggestion looks up a suggestion by its original design ID within
// the project. Its last history entry gives its current status and time.
func ReadSuggestion(reader *store.Reader, project, id string) (store.Suggestion, error) {
	if id != "" {
		found, err := reader.Suggestions(project, id)
		if err != nil {
			return store.Suggestion{}, err
		}
		if len(found) != 0 {
			return found[0], nil
		}
	}
	return store.Suggestion{}, fmt.Errorf("suggestion %q: %w", id, store.ErrNotFound)
}

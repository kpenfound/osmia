// Package initiative runs recurring project advocates. An advocate can add
// one proposal to the queue and cannot make it ready.
package initiative

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

// Settings names the fields the owner can change.
type Settings struct {
	Name     *string  `json:"name,omitempty"`
	Concern  *string  `json:"concern,omitempty"`
	Interval *string  `json:"interval,omitempty"`
	Inputs   []string `json:"inputs,omitzero"`
}

func refused(reason string) error { return &core.Refused{Reason: reason} }

// Create registers an initiative due immediately.
func Create(tx *store.Tx, project string, settings Settings) (store.Initiative, error) {
	projects, err := tx.Reader().ByKind(string(machine.Project))
	if err != nil {
		return store.Initiative{}, err
	}
	for _, registered := range projects {
		if project == registered.ID || project == registered.Name {
			return save(tx, store.Initiative{ID: core.NewID("i"), Project: registered.ID, Next: tx.Now(), Inputs: []string{}}, settings)
		}
	}
	return store.Initiative{}, refused("an initiative needs a registered project")
}

// Change updates the definition. An interval runs from the last start.
func Change(tx *store.Tx, id string, settings Settings) (store.Initiative, error) {
	def, err := tx.Reader().Initiative(id)
	if err != nil {
		return def, err
	}
	return save(tx, def, settings)
}

func save(tx *store.Tx, def store.Initiative, settings Settings) (store.Initiative, error) {
	if settings.Name != nil {
		def.Name = *settings.Name
	}
	if settings.Concern != nil {
		def.Concern = *settings.Concern
	}
	if settings.Interval != nil {
		def.Interval = *settings.Interval
	}
	if settings.Inputs != nil {
		def.Inputs = settings.Inputs
	}
	if strings.TrimSpace(def.Name) == "" || strings.ContainsAny(def.Name, "\n\r\v\f\u0085\u2028\u2029") {
		return def, refused("the initiative name must be one non-blank line")
	}
	def.Name = strings.TrimSpace(def.Name)
	if strings.TrimSpace(def.Concern) == "" {
		return def, refused("the concern must not be blank")
	}
	interval, err := time.ParseDuration(def.Interval)
	if err != nil || interval < time.Hour || interval > 30*24*time.Hour {
		return def, refused("the interval must be from 1h to 720h (30 days)")
	}
	if !def.Last.IsZero() {
		def.Next = def.Last.Add(interval)
	}
	for index, input := range def.Inputs {
		switch input {
		case "telemetry", "issues", "reviews", "flakes":
		default:
			return def, refused(fmt.Sprintf("unknown input %q: choose telemetry, issues, reviews or flakes", input))
		}
		if slices.Contains(def.Inputs[:index], input) {
			return def, refused("each input can be selected only once")
		}
	}
	all, err := tx.Reader().Initiatives()
	if err != nil {
		return def, err
	}
	for _, other := range all {
		if other.Project == def.Project && other.Name == def.Name && other.ID != def.ID {
			return def, refused("this project already has an initiative with that name")
		}
	}
	if def.Next.After(tx.Now()) {
		active, err := tx.Reader().ActiveTurnsOn(def.ID)
		if err != nil {
			return def, err
		}
		for _, turn := range active {
			if turn.State == store.TurnQueued && turn.Note == "" {
				turn.State, turn.Ended = store.TurnCancelled, tx.Now()
				if err := tx.SaveTurn(turn, store.TurnQueued); err != nil {
					return def, err
				}
			}
		}
	}
	return def, tx.SaveInitiative(def)
}

// Queue adds the due definitions to the scheduler's current pass. A definition
// can be rescheduled or deleted between the read and this transaction.
func Queue(tx *store.Tx, ids []string) ([]store.Turn, error) {
	var queued []store.Turn
	for _, id := range ids {
		def, err := tx.Reader().Initiative(id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if def.Next.After(tx.Now()) {
			continue
		}
		activation := core.NewID("t")
		turn, err := tx.QueueTurn(store.Turn{ID: activation, Thread: activation, Subject: id, Project: def.Project, Type: "initiative", Role: "advocate"})
		if err != nil {
			return nil, err
		}
		queued = append(queued, turn)
	}
	return queued, nil
}

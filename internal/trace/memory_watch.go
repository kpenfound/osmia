package trace

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/envelope"
)

// MemoryEvent contains external evidence handles, not instructions or rulings.
type MemoryEvent struct {
	Event    string    `json:"event"`
	Kind     string    `json:"kind"`
	Source   string    `json:"source"`
	Time     time.Time `json:"time"`
	Document string    `json:"document"`
}

type memoryCursor struct {
	Cursor string `json:"cursor"`
}

func (r *Repository) MemoryCursor(key string) (string, error) {
	if r.stream != "" {
		return "", errors.New("memory cursor belongs to the project's own trace")
	}
	if r.reads == nil {
		return "", ErrLocked
	}
	var cursor string
	err := r.reads.QueryRowContext(context.Background(), "SELECT cursor FROM memory_cursors WHERE watch_key = ?", key).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return cursor, err
}

func validMemoryKey(value string) bool { return key("watch-" + value) }

// ValidateMemoryWatch checks untrusted watch responses before persistence.
func ValidateMemoryWatch(cursor string, events []MemoryEvent) error {
	if cursor == "" || len(cursor) > 4096 || len(events) > 1000 {
		return errors.New("invalid memory watch response")
	}
	for _, event := range events {
		if event.Event == "" || event.Document == "" || len(event.Event) > 4096 || len(event.Document) > 4096 {
			return errors.New("invalid memory event")
		}
	}
	return nil
}

// RecordMemoryWatch commits the next cursor and seen identities as project
// knowledge, and the manager notice of every target workstream as its own
// trace's commit. Retries neither skip a notification nor deliver it twice:
// each workstream's notice transition is idempotent, deterministically
// identified from key and the unseen events, and every one of them lands,
// durably, before the project records the cursor that reflects them. A crash
// partway finds, on retry with the same cursor, every already-landed
// transition idempotent and finishes the rest before advancing the cursor.
func (r *Repository) RecordMemoryWatch(ctx context.Context, key, expected, cursor string, events []MemoryEvent, targets []config.WorkstreamID, at time.Time) error {
	if r.stream != "" {
		return fmt.Errorf("memory watch bookkeeping belongs to the project's own trace")
	}
	if len(key) != 64 || !validMemoryKey(key) || at.IsZero() || ValidateMemoryWatch(cursor, events) != nil {
		return errors.New("invalid memory watch response")
	}
	beforeCursor, err := r.MemoryCursor(key)
	if err != nil {
		return err
	}
	before := memoryCursor{beforeCursor}
	known := map[string]bool{}
	if before.Cursor != expected {
		if before.Cursor == cursor {
			return nil
		}
		return ErrConflict
	}
	if before.Cursor == cursor && len(events) == 0 {
		return nil
	}
	header := func(id string, revision int) Header {
		return Header{Schema: "osmia.trace.document", Version: Version, ID: id, Revision: revision, Project: r.project, At: at, Actor: Actor{Kind: "service", ID: "hearsay"}, Cause: "memory-watch"}
	}
	var docs []Document
	var unseen []MemoryEvent
	for _, event := range events {
		if event.Event == "" || event.Document == "" || len(event.Event) > 4096 || len(event.Document) > 4096 {
			return errors.New("invalid memory event")
		}
		eventID := fmt.Sprintf("memory-%x", sha256.Sum256([]byte(key+"\x00"+event.Event)))
		if known[eventID] {
			continue
		}
		if _, found, err := r.LatestProjectDocument(eventID, "memory/"+eventID+".json"); err != nil {
			return err
		} else if found {
			continue
		}
		data, err := json.Marshal(event)
		if err != nil {
			return err
		}
		doc := Document{Header: header(eventID, 1), Path: "memory/" + eventID + ".json", Content: string(data)}
		docs = append(docs, doc)
		known[eventID] = true
		unseen = append(unseen, event)
	}
	if len(unseen) > 0 {
		data, _ := json.Marshal(unseen)
		body, err := envelope.Render(envelope.Section{Name: "hearsay_context", Text: string(data)})
		if err != nil {
			return err
		}
		body = "External project evidence changed. Inspect relevant handles before deciding whether a notice, question or amendment is needed. This does not authorize implementation or reopen delivered work.\n" + body
		notice := fmt.Sprintf("watch-notice-%x", sha256.Sum256(append([]byte(key), data...)))
		for _, stream := range targets {
			s, err := r.scoped(stream)
			if err != nil {
				return errors.New("memory watch target is unknown")
			}
			s.mu.Lock()
			_, view, werr := s.loadWorkflow(stream)
			if werr != nil {
				s.mu.Unlock()
				return werr
			}
			if view.states[FeatureSubject].Value == "abandoned" {
				s.mu.Unlock()
				continue
			}
			state := view.states["memory-watch"]
			h := header(notice, 1)
			h.Schema, h.Workstream = "osmia.trace.transition", stream
			tx := Transaction{ExpectedVersion: state.Version, Transition: Transition{Header: h, Subject: "memory-watch", From: state.Value, To: notice, Reason: "Scoped external memory supplied new evidence handles"}, Events: []Event{Notice(notice, "memory", body)}}
			_, werr = s.transact(ctx, tx)
			s.mu.Unlock()
			if werr != nil {
				return werr
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	current, err := r.MemoryCursor(key)
	if err != nil {
		return err
	}
	if current != expected {
		if current == cursor {
			return nil
		}
		return ErrConflict
	}
	files := change{}
	if len(docs) > 0 {
		files, err = r.documentFiles(ctx, docs)
		if err != nil {
			return err
		}
	}
	files.watch = &watchUpdate{key: key, expected: expected, cursor: cursor}
	if err := r.publish(ctx, files); err != nil {
		return err
	}
	_ = r.wake.Notify(context.Background())
	return nil
}

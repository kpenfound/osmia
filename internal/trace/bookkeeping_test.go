package trace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestMemoryCursorUpdatesDoNotAppendRecords(t *testing.T) {
	r, _, _ := create(t)
	defer r.Close()
	before, err := Read[Record](r, "")
	if err != nil {
		t.Fatal(err)
	}
	key, previous := strings.Repeat("a", 64), ""
	for i := 0; i < 100; i++ {
		next := fmt.Sprint(i)
		if err := r.RecordMemoryWatch(t.Context(), key, previous, next, nil, nil, at); err != nil {
			t.Fatal(err)
		}
		previous = next
	}
	after, err := Read[Record](r, "")
	if err != nil || len(before) != len(after) {
		t.Fatalf("records %d -> %d: %v", len(before), len(after), err)
	}
}

func TestMemoryWatchRetriesPublicationBoundaries(t *testing.T) {
	for _, boundary := range []string{boundaryBeforeCommit, boundaryCommitted} {
		t.Run(boundary, func(t *testing.T) {
			r, _, _ := create(t)
			defer r.Close()
			key := strings.Repeat("b", 64)
			failure := errors.New("interrupted")
			r.failPublication = func(step string) error {
				if step == boundary {
					return failure
				}
				return nil
			}
			events := []MemoryEvent{{Event: "event", Document: "doc"}}
			if err := r.RecordMemoryWatch(t.Context(), key, "", "next", events, nil, at); !errors.Is(err, failure) {
				t.Fatal(err)
			}
			r.failPublication = nil
			if err := r.RecordMemoryWatch(t.Context(), key, "", "next", events, nil, at); err != nil {
				t.Fatal(err)
			}
			docs, err := Documents(r, "", false, "memory/")
			if err != nil || len(docs) != 1 {
				t.Fatalf("docs %v: %v", docs, err)
			}
			if got, err := r.MemoryCursor(key); err != nil || got != "next" {
				t.Fatalf("cursor %s: %v", got, err)
			}
		})
	}
}

func TestBookkeepingMigrationIsAtomicAndDurable(t *testing.T) {
	for _, boundary := range []string{boundaryBeforeCommit, boundaryCommitted, ""} {
		t.Run(boundary, func(t *testing.T) {
			r, root, p := create(t)
			key := strings.Repeat("c", 64)
			posted := PostedRecord{Source: "work", Key: "artifact", Digest: "latest", UpdatedAt: at}
			body, _ := json.Marshal(posted)
			for revision := 1; revision <= 2; revision++ {
				for _, item := range []struct{ id, path, body string }{
					{"watch-" + key, "memory/watch-" + key + ".json", fmt.Sprintf(`{"cursor":"cursor-%d"}`, revision)},
					{PostedID(posted.Source, posted.Key), "hearsay/" + PostedID(posted.Source, posted.Key) + ".json", string(body)},
				} {
					h := header("document", item.id)
					h.Workstream = ""
					h.Revision = revision
					if err := r.RecordDocuments(t.Context(), []Document{{Header: h, Path: item.path, Content: item.body}}); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err := r.db.ExecContext(t.Context(), "DROP TRIGGER files_insert; DROP TRIGGER files_update; DROP TRIGGER files_delete; DROP TABLE file_generation; DROP TABLE memory_cursors; DROP TABLE hearsay_posted; PRAGMA user_version=1"); err != nil {
				t.Fatal(err)
			}
			failure := errors.New("migration interrupted")
			r.failPublication = func(step string) error {
				if step == boundary {
					return failure
				}
				return nil
			}
			err := r.migrateBookkeeping(context.Background())
			if boundary != "" && !errors.Is(err, failure) {
				t.Fatalf("migration: %v", err)
			}
			r.failPublication = nil
			if err := r.Close(); err != nil {
				t.Fatal(err)
			}
			r, err = Open(root, p)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if got, err := r.MemoryCursor(key); err != nil || got != "cursor-2" {
				t.Fatalf("cursor %s: %v", got, err)
			}
			got, err := r.HearsayPosted()
			if err != nil || got[PostedID(posted.Source, posted.Key)].Digest != "latest" {
				t.Fatalf("posted %v: %v", got, err)
			}
			docs, err := Documents(r, "", false, "memory/", "hearsay/")
			if err != nil || len(docs) != 0 {
				t.Fatalf("revisions %v: %v", docs, err)
			}
			posted.Digest = ""
			if err := r.RecordHearsayPosted(t.Context(), []PostedRecord{posted}, at); err != nil {
				t.Fatal(err)
			}
			got, err = r.HearsayPosted()
			if err != nil || got[PostedID(posted.Source, posted.Key)].Digest != "" {
				t.Fatalf("clear %v: %v", got, err)
			}
		})
	}
}

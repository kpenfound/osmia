package trace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// PostedRecord is what the service last successfully posted for one
// artifact: the digest of its content and the update time it carried. Source
// and Key identify the artifact. An empty Digest is a cleared entry, which
// the next pass posts again.
type PostedRecord struct {
	Source    string    `json:"source"`
	Key       string    `json:"key"`
	Digest    string    `json:"digest"`
	UpdatedAt time.Time `json:"updated_at"`
}

// PostedID is the document ID holding the PostedRecord of one artifact.
func PostedID(source, key string) string {
	sum := sha256.Sum256([]byte(source + "\x00" + key))
	return "hearsay-posted-" + hex.EncodeToString(sum[:16])
}

func hearsayPostedPath(parts []string) bool {
	return len(parts) == 2 && parts[0] == "hearsay" && strings.HasSuffix(parts[1], ".json") && strings.HasPrefix(parts[1], "hearsay-posted-") && key(strings.TrimSuffix(parts[1], ".json"))
}

// HearsayPosted returns the latest PostedRecord of every artifact the
// service has posted, keyed by PostedID. The digests live in the project's
// own trace and are never themselves posted. r must be the project's own
// repository.
func decodePosted(id, body string) (PostedRecord, error) {
	var p PostedRecord
	if err := json.Unmarshal([]byte(body), &p); err != nil || PostedID(p.Source, p.Key) != id {
		return p, fmt.Errorf("%s: invalid posted record", id)
	}
	return p, nil
}

func (r *Repository) HearsayPosted() (map[string]PostedRecord, error) {
	if r.stream != "" {
		return nil, errors.New("posted digests belong to the project's own trace")
	}
	if r.reads == nil {
		return nil, ErrLocked
	}
	rows, err := r.reads.QueryContext(context.Background(), "SELECT id, body FROM hearsay_posted")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	posted := map[string]PostedRecord{}
	for rows.Next() {
		var id, body string
		if err := rows.Scan(&id, &body); err != nil {
			return nil, err
		}
		entry, err := decodePosted(id, body)
		if err != nil {
			return nil, err
		}
		posted[id] = entry
	}
	return posted, rows.Err()
}

// RecordHearsayPosted commits entries as the artifacts' latest posted digests.
// Unchanged entries write nothing; an empty digest clears the entry.
func (r *Repository) RecordHearsayPosted(ctx context.Context, entries []PostedRecord, at time.Time) error {
	if r.stream != "" {
		return errors.New("posted digests belong to the project's own trace")
	}
	if len(entries) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	previous, err := r.HearsayPosted()
	if err != nil {
		return err
	}
	latest := map[string]PostedRecord{}
	for _, entry := range entries {
		if entry.Source == "" || entry.Key == "" {
			continue
		}
		latest[PostedID(entry.Source, entry.Key)] = entry
	}
	for id, entry := range latest {
		if prior, ok := previous[id]; ok && prior.Digest == entry.Digest && prior.UpdatedAt.Equal(entry.UpdatedAt) {
			delete(latest, id)
		}
	}
	if len(latest) == 0 {
		return nil
	}
	if at.IsZero() {
		return errors.New("posted digest requires a recording time")
	}
	return r.publish(ctx, change{posted: latest, message: "Record Hearsay posted digests"})
}

package store

import (
	"cmp"
	"encoding/json"
	"time"
)

const suggestionSchema = `
CREATE TABLE IF NOT EXISTS suggestions (
  id TEXT PRIMARY KEY,
  project TEXT NOT NULL,
  initiative TEXT NOT NULL,
  title TEXT NOT NULL,
  brief TEXT NOT NULL,
  following TEXT UNIQUE,
  history TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS suggestions_project ON suggestions (project);
`

// Suggestion keeps the submitted proposal under its original design ID,
// even when a redesign gives the work a different design ID.
type Suggestion struct {
	ID         string             `json:"id"`
	Project    string             `json:"project"`
	Initiative string             `json:"initiative"`
	Title      string             `json:"title"`
	Brief      string             `json:"brief"`
	History    []SuggestionChange `json:"history"`
}

// SuggestionChange records a move and the design or workgroup to follow
// after it. Both identifiers are empty for a final outcome.
type SuggestionChange struct {
	At        time.Time `json:"at"`
	Status    string    `json:"status"`
	Design    string    `json:"design,omitempty"`
	Workgroup string    `json:"workgroup,omitempty"`
}

// InsertSuggestion keeps a proposal and starts following its design.
func (tx *Tx) InsertSuggestion(proposal Suggestion) error {
	history, err := encode(proposal.History)
	if err != nil {
		return err
	}
	_, err = tx.tx.ExecContext(tx.ctx, `INSERT INTO suggestions (id, project, initiative, title, brief, following, history)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, proposal.ID, proposal.Project, proposal.Initiative, proposal.Title, proposal.Brief, proposal.ID, history)
	tx.touch(proposal.Project)
	return err
}

// AdvanceSuggestion appends a change only if the project has a suggestion
// following subject. A final outcome ends tracking without removing the record.
func (tx *Tx) AdvanceSuggestion(project, subject string, change SuggestionChange) error {
	change.At = tx.Now()
	body, err := encode(change)
	if err != nil {
		return err
	}
	next := cmp.Or(change.Design, change.Workgroup)
	_, err = tx.tx.ExecContext(tx.ctx, `UPDATE suggestions SET following = nullif(?, ''), history = json_insert(history, '$[#]', json(?))
		WHERE project = ? AND following = ?`, next, body, project, subject)
	return err
}

// Suggestions returns a project's proposals in submission order, restricted
// to one original design ID when id is nonempty.
func (reader *Reader) Suggestions(project, id string) ([]Suggestion, error) {
	query := `SELECT id, initiative, title, brief, history FROM suggestions WHERE project = ?`
	args := []any{project}
	if id != "" {
		query += ` AND id = ?`
		args = append(args, id)
	}
	rows, err := reader.q.QueryContext(reader.ctx, query+` ORDER BY rowid`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Suggestion
	for rows.Next() {
		proposal := Suggestion{Project: project}
		var history []byte
		if err := rows.Scan(&proposal.ID, &proposal.Initiative, &proposal.Title, &proposal.Brief, &history); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(history, &proposal.History); err != nil {
			return nil, err
		}
		out = append(out, proposal)
	}
	return out, rows.Err()
}

// Proposer identifies the initiative behind a design or workgroup, even
// when a different project in the same design asks.
func (reader *Reader) Proposer(id string) (string, error) {
	var name string
	err := reader.q.QueryRowContext(reader.ctx, `SELECT coalesce((SELECT initiative FROM suggestions WHERE following=?1),
		(SELECT initiative FROM suggestions WHERE following IS NULL AND json_extract(history,'$[#-2].workgroup')=?1),'')`, id).Scan(&name)
	return name, err
}

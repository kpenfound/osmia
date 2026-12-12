package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const initiativeSchema = `
CREATE TABLE IF NOT EXISTS initiatives (
 id TEXT PRIMARY KEY,
 project TEXT NOT NULL,
 name TEXT NOT NULL,
 due INTEGER NOT NULL,
 body TEXT NOT NULL,
 UNIQUE(project, name)
);
CREATE INDEX IF NOT EXISTS initiatives_due ON initiatives(due);
CREATE INDEX IF NOT EXISTS initiative_feed ON history(subject,seq) WHERE kind='initiative';
`

// Initiative is a project's recurring advocate and its start-based schedule.
type Initiative struct {
	ID       string    `json:"id"`
	Project  string    `json:"project"`
	Name     string    `json:"name"`
	Concern  string    `json:"concern"`
	Interval string    `json:"interval"`
	Inputs   []string  `json:"inputs"`
	Last     time.Time `json:"last,omitzero"`
	Next     time.Time `json:"next"`
}

// SaveInitiative stores the definition and its next due time together.
func (tx *Tx) SaveInitiative(def Initiative) error {
	body, err := encode(def)
	if err != nil {
		return err
	}
	_, err = tx.tx.ExecContext(tx.ctx, `INSERT INTO initiatives(id,project,name,due,body) VALUES(?,?,?,?,?)
 ON CONFLICT(id) DO UPDATE SET name=excluded.name,due=excluded.due,body=excluded.body`, def.ID, def.Project, def.Name, stamp(def.Next), body)
	tx.touch(def.Project)
	return err
}

// Initiative reads one definition by ID.
func (reader *Reader) Initiative(id string) (Initiative, error) {
	var def Initiative
	var body []byte
	err := reader.q.QueryRowContext(reader.ctx, `SELECT body FROM initiatives WHERE id=?`, id).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return def, ErrNotFound
	}
	if err != nil {
		return def, err
	}
	err = json.Unmarshal(body, &def)
	return def, err
}

// Initiatives lists definitions by project and name.
func (reader *Reader) Initiatives() ([]Initiative, error) {
	rows, err := reader.q.QueryContext(reader.ctx, `SELECT body FROM initiatives ORDER BY project,name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	defs := []Initiative{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var def Initiative
		if err := json.Unmarshal(body, &def); err != nil {
			return nil, err
		}
		defs = append(defs, def)
	}
	return defs, rows.Err()
}

// DueInitiatives lists initiatives due without a queued or running activation.
func (reader *Reader) DueInitiatives(now time.Time) ([]string, error) {
	rows, err := reader.q.QueryContext(reader.ctx, `SELECT id FROM initiatives WHERE due<=? AND NOT EXISTS
 (SELECT 1 FROM turns WHERE subject=initiatives.id AND state IN (?,?)) ORDER BY due,rowid`, stamp(now), TurnQueued, TurnRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// DeleteInitiative removes a definition and its feed, cancelling its active turns.
func (tx *Tx) DeleteInitiative(id string) error {
	def, err := tx.Reader().Initiative(id)
	if err != nil {
		return err
	}
	active, err := tx.Reader().ActiveTurnsOn(id)
	if err != nil {
		return err
	}
	for _, turn := range active {
		from := turn.State
		turn.State, turn.Ended = TurnCancelled, tx.Now()
		if err := tx.SaveTurn(turn, from); err != nil {
			return err
		}
	}
	if _, err := tx.tx.ExecContext(tx.ctx, `DELETE FROM initiatives WHERE id=?`, id); err != nil {
		return err
	}
	tx.touch(def.Project)
	_, err = tx.tx.ExecContext(tx.ctx, `DELETE FROM history WHERE kind='initiative' AND subject=?`, id)
	return err
}

// AppendActivity keeps the latest 500 initiative events for this subject.
func (tx *Tx) AppendActivity(event Event) error {
	event.Kind = "initiative"
	if err := tx.Append(event); err != nil {
		return err
	}
	_, err := tx.tx.ExecContext(tx.ctx, `DELETE FROM history WHERE kind='initiative' AND subject=? AND seq <=
 (SELECT seq FROM history WHERE kind='initiative' AND subject=? ORDER BY seq DESC LIMIT 1 OFFSET 500)`, event.Subject, event.Subject)
	return err
}

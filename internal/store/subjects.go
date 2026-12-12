package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const backfillWorkgroupProjects = `
UPDATE subjects AS groups SET data = json_set(data, '$.projects', json(coalesce(
  (SELECT json_extract(design.data, '$.projects') FROM subjects AS design
   WHERE design.kind = 'design' AND json_extract(design.data, '$.workgroup') = groups.id),
  (SELECT json_group_array(project) FROM (
    SELECT groups.project AS project
    UNION ALL
    SELECT member.project FROM subjects AS member
    WHERE member.workgroup = groups.id AND member.kind = 'workstream' AND member.project != groups.project
  ))
))) WHERE kind = 'workgroup' AND json_type(data, '$.projects') IS NULL;`

// Subject is one row of current state: anything that has a state. Data holds
// the fields its kind owns.
type Subject struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	Project    string          `json:"project,omitempty"`
	Workgroup  string          `json:"workgroup,omitempty"`
	Workstream string          `json:"workstream,omitempty"`
	Name       string          `json:"name,omitempty"`
	State      string          `json:"state"`
	Version    int             `json:"version"`
	Data       json.RawMessage `json:"data,omitempty"`
	// Wait is the deadline of an external event the subject waits for, and
	// WaitFor what that event is. The zero time is no wait.
	Wait    time.Time `json:"wait,omitzero"`
	WaitFor string    `json:"wait_for,omitempty"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
}

// Scopes lists what a change to the subject touches.
func (s Subject) Scopes() []string { return []string{s.Workstream, s.Workgroup, s.Project} }

// Decode reads the subject's data into v.
func (s Subject) Decode(v any) error {
	if len(s.Data) == 0 {
		return nil
	}
	return json.Unmarshal(s.Data, v)
}

func encode(v any) (string, error) {
	if v == nil {
		return "{}", nil
	}
	if raw, ok := v.(json.RawMessage); ok {
		if len(raw) == 0 {
			return "{}", nil
		}
		return string(raw), nil
	}
	data, err := json.Marshal(v)
	return string(data), err
}

// Create inserts a subject at version 1.
func (t *Tx) Create(s Subject, data any) (Subject, error) {
	body, err := encode(data)
	if err != nil {
		return Subject{}, err
	}
	s.Version, s.Created, s.Updated, s.Data = 1, t.at, t.at, json.RawMessage(body)
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO subjects (id, kind, project, workgroup, workstream, name, state, version, data, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?)`,
		s.ID, s.Kind, s.Project, s.Workgroup, s.Workstream, s.Name, s.State, body, stamp(t.at), stamp(t.at))
	if err != nil {
		return Subject{}, fmt.Errorf("create %s %s: %w", s.Kind, s.ID, err)
	}
	t.touch(s.Scopes()...)
	return s, nil
}

// SetState moves the subject at the expected version to a state, increments
// its version and clears its wait.
func (t *Tx) SetState(s Subject, state string) (Subject, error) {
	res, err := t.tx.ExecContext(t.ctx, `UPDATE subjects SET state = ?, version = version + 1, wait_until = 0, wait_for = '', updated_at = ? WHERE id = ? AND version = ?`, state, stamp(t.at), s.ID, s.Version)
	if err != nil {
		return Subject{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Subject{}, fmt.Errorf("%s %s: %w", s.Kind, s.ID, ErrConflict)
	}
	s.State, s.Version, s.Updated, s.Wait, s.WaitFor = state, s.Version+1, t.at, time.Time{}, ""
	t.touch(s.Scopes()...)
	return s, nil
}

// SetData replaces the subject's data without changing its state or version.
func (t *Tx) SetData(s Subject, data any) (Subject, error) {
	body, err := encode(data)
	if err != nil {
		return Subject{}, err
	}
	res, err := t.tx.ExecContext(t.ctx, `UPDATE subjects SET data = ?, updated_at = ? WHERE id = ?`, body, stamp(t.at), s.ID)
	if err != nil {
		return Subject{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Subject{}, fmt.Errorf("%s %s: %w", s.Kind, s.ID, ErrNotFound)
	}
	s.Data, s.Updated = json.RawMessage(body), t.at
	t.touch(s.Scopes()...)
	return s, nil
}

// Rename sets the subject's name.
func (t *Tx) Rename(s Subject, name string) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE subjects SET name = ?, updated_at = ? WHERE id = ?`, name, stamp(t.at), s.ID)
	t.touch(s.Scopes()...)
	return err
}

// SetWait records that the subject waits for an external event until a
// deadline. The zero time clears the wait.
func (t *Tx) SetWait(s Subject, until time.Time, what string) error {
	if until.IsZero() {
		what = ""
	}
	_, err := t.tx.ExecContext(t.ctx, `UPDATE subjects SET wait_until = ?, wait_for = ?, updated_at = ? WHERE id = ?`, stamp(until), what, stamp(t.at), s.ID)
	t.touch(s.Scopes()...)
	return err
}

const subjectColumns = `id, kind, project, workgroup, workstream, name, state, version, data, wait_until, wait_for, created_at, updated_at`

func scanSubject(row interface{ Scan(...any) error }) (Subject, error) {
	var s Subject
	var data string
	var wait, created, updated int64
	err := row.Scan(&s.ID, &s.Kind, &s.Project, &s.Workgroup, &s.Workstream, &s.Name, &s.State, &s.Version, &data, &wait, &s.WaitFor, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return s, ErrNotFound
	}
	s.Data, s.Wait, s.Created, s.Updated = json.RawMessage(data), unstamp(wait), unstamp(created), unstamp(updated)
	return s, err
}

// Subject reads one subject.
func (r *Reader) Subject(id string) (Subject, error) {
	s, err := scanSubject(r.q.QueryRowContext(r.ctx, `SELECT `+subjectColumns+` FROM subjects WHERE id = ?`, id))
	if err != nil {
		return s, fmt.Errorf("subject %s: %w", id, err)
	}
	return s, nil
}

func (r *Reader) subjects(where string, args ...any) ([]Subject, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT `+subjectColumns+` FROM subjects WHERE `+where+` ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Subject
	for rows.Next() {
		s, err := scanSubject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SubjectsOf lists the subjects that belong to a workstream, the workstream's
// own row included.
func (r *Reader) SubjectsOf(workstream string) ([]Subject, error) {
	return r.subjects(`workstream = ?`, workstream)
}

// Members lists the workstream rows of a workgroup.
func (r *Reader) Members(workgroup string) ([]Subject, error) {
	return r.subjects(`workgroup = ? AND kind = 'workstream'`, workgroup)
}

// ByKind lists every subject of a kind.
func (r *Reader) ByKind(kind string) ([]Subject, error) {
	return r.subjects(`kind = ?`, kind)
}

// All lists every subject.
func (r *Reader) All() ([]Subject, error) { return r.subjects(`1`) }

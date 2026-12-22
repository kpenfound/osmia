package store

import (
	"database/sql"
	"errors"
	"fmt"
)

const teamSchema = `
CREATE TABLE IF NOT EXISTS team_messages (
 seq INTEGER PRIMARY KEY AUTOINCREMENT,
 workgroup TEXT NOT NULL,
 sender TEXT NOT NULL,
 recipient TEXT NOT NULL,
 message TEXT NOT NULL,
 consultation INTEGER NOT NULL,
 reply INTEGER NOT NULL,
 request TEXT NOT NULL,
 UNIQUE(workgroup,sender,request)
);
CREATE INDEX IF NOT EXISTS team_mail ON team_messages(workgroup,recipient,seq);
CREATE UNIQUE INDEX IF NOT EXISTS team_answer ON team_messages(workgroup,reply) WHERE reply>0;
`

// Message is a communication between durable participants in a workgroup.
type Message struct {
	Seq     int64  `json:"id"`
	From    string `json:"from"`
	To      string `json:"to"`
	Text    string `json:"text"`
	Consult bool   `json:"consult,omitempty"`
	Reply   int64  `json:"reply,omitempty"`
	Answer  int64  `json:"answer,omitempty"`
}

const messages = `SELECT m.seq,m.sender,m.recipient,m.message,m.consultation,m.reply,coalesce(a.seq,0)
 FROM team_messages m LEFT JOIN team_messages a ON a.workgroup=m.workgroup AND a.reply=m.seq AND a.reply>0
 WHERE m.workgroup=? `

func scanMessage(row interface{ Scan(...any) error }) (Message, error) {
	var m Message
	err := row.Scan(&m.Seq, &m.From, &m.To, &m.Text, &m.Consult, &m.Reply, &m.Answer)
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	return m, err
}

// Mail returns a page of correspondence or the outstanding requests for a participant.
func (r *Reader) Mail(group, to string, after int64, pending bool) ([]Message, error) {
	query := messages + `AND (m.recipient=? OR m.sender=?) AND m.seq>? `
	if pending {
		query += `AND m.consultation AND m.recipient=? AND a.seq IS NULL `
	}
	args := []any{group, to, to, after}
	if pending {
		args = append(args, to)
	}
	rows, err := r.q.QueryContext(r.ctx, query+`ORDER BY m.seq LIMIT 20`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// LatestMail is the newest message addressed to the participant.
func (r *Reader) LatestMail(group, to string) (int64, error) {
	var n int64
	err := r.q.QueryRowContext(r.ctx, "SELECT coalesce(max(seq),0) FROM team_messages WHERE workgroup=? AND recipient=?", group, to).Scan(&n)
	return n, err
}

// Send records a message once per sender and key. Only the addressee can answer a consultation.
func (t *Tx) Send(group, key string, m Message) (int64, bool, error) {
	r := t.Reader()
	old, err := scanMessage(r.q.QueryRowContext(t.ctx, messages+"AND m.sender=? AND m.request=?", group, m.From, key))
	if err == nil {
		if old.To != m.To || old.Text != m.Text || old.Consult != m.Consult || old.Reply != m.Reply {
			return 0, false, fmt.Errorf("key already used for a different message: %w", ErrConflict)
		}
		return old.Seq, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return 0, false, err
	}
	if m.Reply != 0 {
		question, err := scanMessage(r.q.QueryRowContext(t.ctx, messages+"AND m.seq=?", group, m.Reply))
		if err != nil && !errors.Is(err, ErrNotFound) {
			return 0, false, err
		}
		if !question.Consult || question.To != m.From || question.From != m.To || question.Answer != 0 || m.Consult {
			return 0, false, fmt.Errorf("no matching open consultation: %w", ErrConflict)
		}
	}
	result, err := t.tx.ExecContext(t.ctx, "INSERT INTO team_messages(workgroup,sender,recipient,message,consultation,reply,request) VALUES(?,?,?,?,?,?,?)", group, m.From, m.To, m.Text, m.Consult, m.Reply, key)
	if err != nil {
		return 0, false, err
	}
	seq, err := result.LastInsertId()
	t.touch(group)
	return seq, true, err
}

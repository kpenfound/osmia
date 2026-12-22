package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// The states of a decision.
const (
	DecisionOpen     = "open"
	DecisionAnswered = "answered"
	DecisionVoid     = "void"
)

// Option is one answer a decision offers.
type Option struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	// Needs is the least authority that may pick the option.
	Needs string `json:"needs,omitempty"`
	// Text marks an option whose answer carries written words.
	Text bool `json:"text,omitempty"`
	// Optional lets a Text option be answered with its words left blank.
	Optional bool `json:"optional,omitempty"`
	// Move is the state the option moves the subject to, for an option
	// that stands for a move.
	Move string `json:"move,omitempty"`
}

// Answer is how a decision was answered.
type Answer struct {
	Option string `json:"option"`
	Text   string `json:"text,omitempty"`
	// By is the answerer: architect, jev, manager or owner.
	By string `json:"by"`
	// Confidence is Jev's confidence in its pick.
	Confidence float64 `json:"confidence,omitempty"`
}

// Decision is a durable record that a subject is blocked until someone
// answers.
type Decision struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Subject    string `json:"subject"`
	Project    string `json:"project,omitempty"`
	Workgroup  string `json:"workgroup,omitempty"`
	Workstream string `json:"workstream,omitempty"`
	State      string `json:"state"`
	// Answerer is who the decision currently waits on.
	Answerer string `json:"answerer"`
	// Question is what is being asked, and Detail the raw detail the card
	// shows beneath it: what the agents behind the decision wrote.
	Question string `json:"question"`
	Detail   string `json:"detail,omitempty"`
	// Departures lists, one line each, what a revision of intent changes
	// that rests on neither the brief nor the owner, and the objections
	// raised on the brief's grounds.
	Departures []string `json:"departures,omitempty"`
	// Spend says what ratifying spends.
	Spend   string   `json:"spend,omitempty"`
	Options []Option `json:"options,omitempty"`
	// Recommendation is the option the previous answerer recommends, with
	// its reason. On a decision about documents it is the manager's
	// summary for the owner.
	Recommendation string `json:"recommendation,omitempty"`
	// RecommendationBy is the answerer who wrote Recommendation: jev,
	// manager or owner. It is empty when the service wrote it or there is
	// none.
	RecommendationBy string `json:"recommendation_by,omitempty"`
	// Recommended is the name of the option the previous answerer
	// recommends, when its recommendation is one of the options.
	Recommended string `json:"recommended,omitempty"`
	// Asker is the thread that asked, for a question.
	Asker string `json:"asker,omitempty"`
	// Passed lists the answerers that passed the decision on, with why.
	Passed []Pass  `json:"passed,omitempty"`
	Answer *Answer `json:"answer,omitempty"`
	// Opened is when the decision was opened and Held when it reached its
	// current answerer.
	Opened time.Time `json:"opened"`
	Held   time.Time `json:"held"`
	Closed time.Time `json:"closed,omitzero"`
}

// Pass records an answerer handing a decision to the next one.
type Pass struct {
	By  string `json:"by"`
	Why string `json:"why,omitempty"`
	// Option is the option the passer recommended, when it named one.
	Option string    `json:"option,omitempty"`
	At     time.Time `json:"at"`
}

// Scopes lists what a change to the decision touches.
func (d Decision) Scopes() []string { return []string{d.Workstream, d.Workgroup, d.Project} }

type decisionBody struct {
	Question         string   `json:"question"`
	Detail           string   `json:"detail,omitempty"`
	Departures       []string `json:"departures,omitempty"`
	Spend            string   `json:"spend,omitempty"`
	Options          []Option `json:"options,omitempty"`
	Recommendation   string   `json:"recommendation,omitempty"`
	RecommendationBy string   `json:"recommendation_by,omitempty"`
	Recommended      string   `json:"recommended,omitempty"`
	Asker            string   `json:"asker,omitempty"`
	Passed           []Pass   `json:"passed,omitempty"`
	Answer           *Answer  `json:"answer,omitempty"`
}

func (d Decision) body() (string, error) {
	return encode(decisionBody{d.Question, d.Detail, d.Departures, d.Spend, d.Options, d.Recommendation, d.RecommendationBy, d.Recommended, d.Asker, d.Passed, d.Answer})
}

// OpenDecision inserts an open decision.
func (t *Tx) OpenDecision(d Decision) (Decision, error) {
	d.State, d.Opened, d.Held = DecisionOpen, t.at, t.at
	body, err := d.body()
	if err != nil {
		return d, err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO decisions (id, kind, subject, project, workgroup, workstream, state, answerer, body, opened_at, held_since) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.Kind, d.Subject, d.Project, d.Workgroup, d.Workstream, d.State, d.Answerer, body, stamp(t.at), stamp(t.at))
	if err != nil {
		return d, fmt.Errorf("open decision %s: %w", d.ID, err)
	}
	t.touch(d.Scopes()...)
	return d, nil
}

// SaveDecision writes an open decision's state, answerer and body. It refuses
// a decision that is no longer open in the database.
func (t *Tx) SaveDecision(d Decision) error {
	body, err := d.body()
	if err != nil {
		return err
	}
	res, err := t.tx.ExecContext(t.ctx, `UPDATE decisions SET state = ?, answerer = ?, body = ?, held_since = ?, closed_at = ? WHERE id = ? AND state = 'open'`,
		d.State, d.Answerer, body, stamp(d.Held), stamp(d.Closed), d.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("decision %s is no longer open: %w", d.ID, ErrConflict)
	}
	t.touch(d.Scopes()...)
	return nil
}

const decisionColumns = `id, kind, subject, project, workgroup, workstream, state, answerer, body, opened_at, held_since, closed_at`

func scanDecision(row interface{ Scan(...any) error }) (Decision, error) {
	var d Decision
	var body string
	var opened, held, closed int64
	err := row.Scan(&d.ID, &d.Kind, &d.Subject, &d.Project, &d.Workgroup, &d.Workstream, &d.State, &d.Answerer, &body, &opened, &held, &closed)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	if err != nil {
		return d, err
	}
	var b decisionBody
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		return d, err
	}
	d.Question, d.Detail, d.Departures, d.Spend, d.Options = b.Question, b.Detail, b.Departures, b.Spend, b.Options
	d.Recommendation, d.RecommendationBy, d.Recommended, d.Asker, d.Passed, d.Answer = b.Recommendation, b.RecommendationBy, b.Recommended, b.Asker, b.Passed, b.Answer
	d.Opened, d.Held, d.Closed = unstamp(opened), unstamp(held), unstamp(closed)
	return d, nil
}

// Decision reads one decision.
func (r *Reader) Decision(id string) (Decision, error) {
	d, err := scanDecision(r.q.QueryRowContext(r.ctx, `SELECT `+decisionColumns+` FROM decisions WHERE id = ?`, id))
	if err != nil {
		return d, fmt.Errorf("decision %s: %w", id, err)
	}
	return d, nil
}

func (r *Reader) decisions(where string, args ...any) ([]Decision, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT `+decisionColumns+` FROM decisions WHERE `+where+` ORDER BY opened_at, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Decision
	for rows.Next() {
		d, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// GroupAnswers lists the workgroup's answered decisions for the team's records.
func (r *Reader) GroupAnswers(group string) ([]Decision, error) {
	return r.decisions(`workgroup = ? AND state = 'answered'`, group)
}

// AnsweredDecisionsOn lists the answers on a subject in decision order.
func (r *Reader) AnsweredDecisionsOn(subject string) ([]Decision, error) {
	return r.decisions(`subject = ? AND state = 'answered'`, subject)
}

// OpenDecisions lists every open decision.
func (r *Reader) OpenDecisions() ([]Decision, error) { return r.decisions(`state = 'open'`) }

// OpenDecisionsOn lists the open decisions that name a subject.
func (r *Reader) OpenDecisionsOn(subject string) ([]Decision, error) {
	return r.decisions(`subject = ? AND state = 'open'`, subject)
}

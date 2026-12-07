package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/kpenfound/osmia/internal/config"
)

// Comparison pins two independent attempts before either starts.
type Comparison struct {
	ID              string              `json:"id"`
	Design          DesignPin           `json:"design"`
	Kitchen         KitchenID           `json:"kitchen"`
	OrderOperation  OperationID         `json:"order_operation"`
	Order           OrderID             `json:"order"`
	Workstream      config.WorkstreamID `json:"workstream"`
	Request         Request             `json:"request"`
	WorkgroupIntent json.RawMessage     `json:"workgroup_intent"`
	PinnedAt        time.Time           `json:"pinned_at"`
}

// ComparisonDecision is an explicit owner preference or synthesis request.
// It has no publication authority and never copies answers between attempts.
type ComparisonDecision struct {
	Operation  OperationID `json:"operation"`
	Revision   int         `json:"revision"`
	Preference string      `json:"preference"`
	Reason     string      `json:"reason"`
	Synthesis  string      `json:"synthesis"`
	Target     string      `json:"target"`
	At         time.Time   `json:"at"`
}

// ComparisonIdentity returns the stable comparison address of one design.
func ComparisonIdentity(design config.WorkstreamID) string {
	return identity("bc_", OperationID(design))
}

// OrderIdentity returns the reserved address of a retryable order operation.
func OrderIdentity(operation OperationID) OrderID { return OrderID(identity("ko_", operation)) }

// PinComparison records one immutable shared pin; changed retries conflict.
func (s *Store) PinComparison(ctx context.Context, input json.RawMessage, pin Comparison) error {
	body, err := json.Marshal(pin)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO comparisons(id,input,snapshot) VALUES(?,?,?) ON CONFLICT(id) DO NOTHING", pin.ID, []byte(input), body)
	if err != nil {
		return err
	}
	_, err = s.ComparisonSubmission(ctx, pin.ID, input)
	return err
}

// ComparisonSubmission checks an owner's retry against the accepted input.
func (s *Store) ComparisonSubmission(ctx context.Context, id string, input json.RawMessage) (Comparison, error) {
	var old, body []byte
	err := s.db.QueryRowContext(ctx, "SELECT input,snapshot FROM comparisons WHERE id = ?", id).Scan(&old, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return Comparison{}, ErrNotFound
	}
	if err != nil {
		return Comparison{}, err
	}
	if string(old) != string(input) {
		return Comparison{}, ErrConflict
	}
	var pin Comparison
	err = json.Unmarshal(body, &pin)
	return pin, err
}

// Comparison reads the retained pin independently of the design's lifetime.
func (s *Store) Comparison(ctx context.Context, id string) (Comparison, error) {
	return readJSON[Comparison](s.db.QueryRowContext(ctx, "SELECT snapshot FROM comparisons WHERE id = ?", id))
}

// Comparisons lists retained pins, including interrupted starts without orders.
func (s *Store) Comparisons(ctx context.Context) ([]Comparison, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT snapshot FROM comparisons ORDER BY rowid DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return readRows[Comparison](rows)
}

// ComparisonDecision reads the latest explicit choice, or an empty undecided value.
func (s *Store) ComparisonDecision(ctx context.Context, id string) (ComparisonDecision, error) {
	d, err := readJSON[ComparisonDecision](s.db.QueryRowContext(ctx, "SELECT body FROM comparison_decisions WHERE comparison = ? ORDER BY revision DESC LIMIT 1", id))
	if errors.Is(err, ErrNotFound) {
		return ComparisonDecision{}, nil
	}
	return d, err
}

// DecideComparison records a revision-checked owner choice with retry recovery.
func (s *Store) DecideComparison(ctx context.Context, id string, decision ComparisonDecision) (ComparisonDecision, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ComparisonDecision{}, err
	}
	defer tx.Rollback()
	old, err := readJSON[ComparisonDecision](tx.QueryRowContext(ctx, "SELECT body FROM comparison_decisions WHERE comparison = ? AND operation = ?", id, decision.Operation))
	if err == nil {
		if old.Preference != decision.Preference || old.Reason != decision.Reason || old.Synthesis != decision.Synthesis || old.Target != decision.Target {
			return ComparisonDecision{}, ErrConflict
		}
		return old, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return ComparisonDecision{}, err
	}
	var revision int
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(revision),0) FROM comparison_decisions WHERE comparison = ?", id).Scan(&revision); err != nil {
		return ComparisonDecision{}, err
	}
	if revision != decision.Revision {
		return ComparisonDecision{}, ErrConflict
	}
	decision.Revision++
	body, err := json.Marshal(decision)
	if err != nil {
		return ComparisonDecision{}, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO comparison_decisions(comparison,revision,operation,body) VALUES(?,?,?,?)", id, decision.Revision, decision.Operation, body); err != nil {
		return ComparisonDecision{}, err
	}
	return decision, tx.Commit()
}

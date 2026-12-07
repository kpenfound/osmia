package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// Submission reads an independently owned intake pin, checking retry identity.
func (s *Store) Submission(ctx context.Context, operation OperationID, input json.RawMessage) (json.RawMessage, error) {
	var old, snapshot []byte
	err := s.db.QueryRowContext(ctx, "SELECT input, snapshot FROM submissions WHERE operation = ?", operation).Scan(&old, &snapshot)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if string(old) != string(input) {
		return nil, ErrConflict
	}
	return snapshot, nil
}

// PinSubmission durably binds intake before external repository creation.
func (s *Store) PinSubmission(ctx context.Context, operation OperationID, input, snapshot json.RawMessage) error {
	if operation == "" || !json.Valid(input) || !json.Valid(snapshot) {
		return errors.New("submission requires an operation and JSON input/snapshot")
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO submissions(operation,input,snapshot) VALUES(?,?,?) ON CONFLICT(operation) DO NOTHING", operation, []byte(input), []byte(snapshot))
	if err != nil {
		return err
	}
	old, err := s.Submission(ctx, operation, input)
	if err == nil && string(old) != string(snapshot) {
		return ErrConflict
	}
	return err
}

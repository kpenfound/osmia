package trace

import (
	"context"
	"database/sql"
)

func (r *Repository) readStatement(query string) (*sql.Stmt, error) {
	r.statementsMu.Lock()
	defer r.statementsMu.Unlock()
	if r.reads == nil {
		return nil, ErrLocked
	}
	if stmt := r.statements[query]; stmt != nil {
		return stmt, nil
	}
	stmt, err := r.reads.PrepareContext(context.Background(), query)
	if err != nil {
		return nil, err
	}
	if r.statements == nil {
		r.statements = map[string]*sql.Stmt{}
	}
	r.statements[query] = stmt
	return stmt, nil
}

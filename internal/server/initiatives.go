package server

import (
	"net/http"

	"github.com/kpenfound/osmia/internal/initiative"
	"github.com/kpenfound/osmia/internal/store"
)

// InitiativeRequest selects a project and defines its advocate.
type InitiativeRequest struct {
	Project string `json:"project"`
	initiative.Settings
}

// Initiatives lists the factory's recurring advocates.
type Initiatives struct {
	Initiatives []store.Initiative `json:"initiatives"`
}

// InitiativeActivity is the retained feed, in recording order.
type InitiativeActivity struct {
	Events []store.Event `json:"events"`
}

func (s *Server) createInitiative(w http.ResponseWriter, r *http.Request) error {
	var in InitiativeRequest
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	var def store.Initiative
	if err := s.commit(r, func(tx *store.Tx) (err error) { def, err = initiative.Create(tx, in.Project, in.Settings); return }); err != nil {
		return err
	}
	reply(w, http.StatusCreated, def)
	return nil
}

func (s *Server) listInitiatives(w http.ResponseWriter, r *http.Request) error {
	var out Initiatives
	if err := s.Store.View(r.Context(), func(reader *store.Reader) (err error) { out.Initiatives, err = reader.Initiatives(); return }); err != nil {
		return err
	}
	reply(w, http.StatusOK, out)
	return nil
}

func (s *Server) changeInitiative(w http.ResponseWriter, r *http.Request) error {
	var in initiative.Settings
	if err := decodeBody(r, &in); err != nil {
		return err
	}
	var def store.Initiative
	if err := s.commit(r, func(tx *store.Tx) (err error) { def, err = initiative.Change(tx, r.PathValue("id"), in); return }); err != nil {
		return err
	}
	reply(w, http.StatusOK, def)
	return nil
}

func (s *Server) deleteInitiative(w http.ResponseWriter, r *http.Request) error {
	if err := s.commit(r, func(tx *store.Tx) error { return tx.DeleteInitiative(r.PathValue("id")) }); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) initiativeActivity(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	var out InitiativeActivity
	if err := s.Store.View(r.Context(), func(reader *store.Reader) (err error) {
		if _, err = reader.Initiative(id); err != nil {
			return err
		}
		out.Events, err = reader.HistoryOf(id, "initiative", 0, 500)
		return err
	}); err != nil {
		return err
	}
	if out.Events == nil {
		out.Events = []store.Event{}
	}
	reply(w, http.StatusOK, out)
	return nil
}

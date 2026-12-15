package server

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/store"
)

const maxFlakes = 200

var flakeInstant = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.(\d+))?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$`)

func flakeTime(q url.Values, key string) (time.Time, error) {
	value := q.Get(key)
	match := flakeInstant.FindStringSubmatch(value)
	t, err := time.Parse(time.RFC3339, value)
	if len(q[key]) != 1 || match == nil || err != nil {
		return time.Time{}, &badInput{key + " must be one RFC3339 timestamp"}
	}
	if digits := match[1]; len(digits) > 9 && strings.Trim(digits[9:], "0") != "" {
		t = t.Add(time.Nanosecond)
	}
	return t, nil
}

func (s *Server) listProjectFlakes(w http.ResponseWriter, r *http.Request) error {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return &badInput{"invalid query"}
	}
	var since time.Time
	if q.Has("since") {
		since, err = flakeTime(q, "since")
		if err != nil {
			return err
		}
	}
	var after store.FlakeCursor
	if q.Has("after") {
		after, err = store.ParseFlakeCursor(q.Get("after"))
		if len(q["after"]) != 1 || err != nil {
			return &badInput{"invalid flake cursor"}
		}
	}
	limit := maxFlakes
	if q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
		if len(q["limit"]) != 1 || err != nil || limit < 1 || limit > maxFlakes {
			return &badInput{"limit must be one integer from 1 to 200"}
		}
	}
	var page store.FlakePage
	err = s.Store.View(r.Context(), func(rd *store.Reader) error {
		project, err := flow.FindProject(rd, r.PathValue("id"))
		if err != nil {
			return err
		}
		page, err = rd.FlakePage(project.ID, since, after, limit)
		return err
	})
	if err != nil {
		return err
	}
	reply(w, http.StatusOK, page)
	return nil
}

// DeletedFlakes counts the records removed by one request.
type DeletedFlakes struct {
	Deleted int64 `json:"deleted"`
}

func (s *Server) deleteProjectFlakes(w http.ResponseWriter, r *http.Request) error {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return &badInput{"invalid query"}
	}
	before, err := flakeTime(q, "before")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), writeBound)
	defer cancel()
	var project store.Subject
	var result DeletedFlakes
	err = s.Store.Update(ctx, func(tx *store.Tx) error {
		var err error
		project, err = flow.FindProject(tx.Reader(), r.PathValue("id"))
		if err != nil {
			return err
		}
		result.Deleted, err = tx.DeleteFlakes(project.ID, before)
		return err
	})
	if err != nil {
		return err
	}
	if err := s.Store.CleanFlakeOutputs(ctx, project.ID); err != nil {
		s.log.Error("cleanup of deleted flake output failed", "project", project.ID, "error", err)
	}
	reply(w, http.StatusOK, result)
	return nil
}

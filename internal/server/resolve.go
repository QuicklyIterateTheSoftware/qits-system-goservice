package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// resolveTarget is the target with this id or name. Names are unique. An id wins over a name that
// looks like one.
func (s *Server) resolveTarget(r *http.Request, idOrName string) (store.Target, error) {
	q := s.deps.Targets.Queries()
	if _, err := uuid.Parse(idOrName); err == nil {
		t, err := q.GetTarget(r.Context(), idOrName)
		if err == nil || !errors.Is(err, pgx.ErrNoRows) {
			return t, err
		}
	}
	t, err := q.GetTargetByName(r.Context(), idOrName)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.Target{}, syserr.NotFound("No target " + idOrName)
	}
	return t, err
}

func (s *Server) resolveTargetID(r *http.Request, idOrName string) (string, error) {
	t, err := s.resolveTarget(r, idOrName)
	return t.ID, err
}

// targetRef is the id of the target a caller names in a path, a query or a body. An unknown name is
// refused with 404. An unknown UUID stays as it is: what it means is for the operation to say (a
// filter finds nothing, a change answers 404).
func (s *Server) targetRef(r *http.Request, idOrName string) (string, error) {
	t, err := s.resolveTarget(r, idOrName)
	var refused *syserr.Error
	if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
		if _, perr := uuid.Parse(idOrName); perr == nil {
			return idOrName, nil
		}
	}
	return t.ID, err
}

// optionalTargetRef is targetRef for a field that may be left out; blank is left out.
func (s *Server) optionalTargetRef(r *http.Request, idOrName *string) (*string, error) {
	if idOrName == nil || strings.TrimSpace(*idOrName) == "" {
		return nil, nil
	}
	id, err := s.targetRef(r, strings.TrimSpace(*idOrName))
	if err != nil {
		return nil, err
	}
	return &id, nil
}

// withTarget puts the target's id in the place of the {id} the caller gave.
func (s *Server) withTarget(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := s.targetRef(r, r.PathValue("id"))
		if err != nil {
			syserr.WriteError(w, err)
			return
		}
		r.SetPathValue("id", id)
		next(w, r)
	}
}

package server

import (
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// reTargetID is the one spelling of an id that is taken: 8-4-4-4-12.
var reTargetID = regexp.MustCompile(`^[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// resolveTarget is the target with this id or name. Names are unique. What has the form of an id is
// only ever an id, so no name can stand for another target's id. What has neither form is refused
// without a query.
func (s *Server) resolveTarget(r *http.Request, idOrName string) (store.Target, error) {
	unknown := syserr.NotFound("No target " + idOrName)
	read := s.deps.Targets.Queries().GetTargetByName
	switch {
	case reTargetID.MatchString(idOrName):
		read = s.deps.Targets.Queries().GetTarget
	case !targets.IsTargetName(idOrName):
		return store.Target{}, unknown
	}
	t, err := read(r.Context(), idOrName)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.Target{}, unknown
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
		if reTargetID.MatchString(idOrName) {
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

// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http"

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// PutResult is the body of PUT /api/types/{name} and
// PUT /api/relationship-types/{name}.
type PutResult[T any] struct {
	Result     string `json:"result"` // created, updated or unchanged
	Definition T      `json:"definition"`
}

func (s *Server) listCITypes(w http.ResponseWriter, r *http.Request) {
	ts, err := s.store.ListCITypes(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ts)
}

func (s *Server) getCIType(w http.ResponseWriter, r *http.Request) {
	t, err := s.store.GetCIType(r.Context(), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) createCIType(w http.ResponseWriter, r *http.Request) {
	var def schema.CIType
	if !decode(w, r, &def) {
		return
	}
	a, _ := actor(r, "")
	t, _, err := s.store.PutCIType(r.Context(), a, def, true)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

func (s *Server) putCIType(w http.ResponseWriter, r *http.Request) {
	var def schema.CIType
	if !decode(w, r, &def) {
		return
	}
	if def.Name == "" {
		def.Name = r.PathValue("name")
	}
	if def.Name != r.PathValue("name") {
		writeError(w, http.StatusBadRequest, "name in body does not match the URL", nil)
		return
	}
	a, _ := actor(r, "")
	t, result, err := s.store.PutCIType(r.Context(), a, def, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	status := http.StatusOK
	if result == store.Created {
		status = http.StatusCreated
	}
	writeJSON(w, status, PutResult[schema.CIType]{Result: result, Definition: t})
}

func (s *Server) deleteCIType(w http.ResponseWriter, r *http.Request) {
	a, _ := actor(r, "")
	if err := s.store.DeleteCIType(r.Context(), a, r.PathValue("name")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) ciTypeHistory(w http.ResponseWriter, r *http.Request) {
	h, err := s.store.EntityHistory(r.Context(), store.EntityCIType, r.PathValue("name"), queryInt(r, "limit", 100))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, h)
}

func (s *Server) listRelTypes(w http.ResponseWriter, r *http.Request) {
	ts, err := s.store.ListRelationshipTypes(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ts)
}

func (s *Server) getRelType(w http.ResponseWriter, r *http.Request) {
	t, err := s.store.GetRelationshipType(r.Context(), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) createRelType(w http.ResponseWriter, r *http.Request) {
	var def schema.RelationshipType
	if !decode(w, r, &def) {
		return
	}
	a, _ := actor(r, "")
	t, _, err := s.store.PutRelationshipType(r.Context(), a, def, true)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

func (s *Server) putRelType(w http.ResponseWriter, r *http.Request) {
	var def schema.RelationshipType
	if !decode(w, r, &def) {
		return
	}
	if def.Name == "" {
		def.Name = r.PathValue("name")
	}
	if def.Name != r.PathValue("name") {
		writeError(w, http.StatusBadRequest, "name in body does not match the URL", nil)
		return
	}
	a, _ := actor(r, "")
	t, result, err := s.store.PutRelationshipType(r.Context(), a, def, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	status := http.StatusOK
	if result == store.Created {
		status = http.StatusCreated
	}
	writeJSON(w, status, PutResult[schema.RelationshipType]{Result: result, Definition: t})
}

func (s *Server) deleteRelType(w http.ResponseWriter, r *http.Request) {
	a, _ := actor(r, "")
	if err := s.store.DeleteRelationshipType(r.Context(), a, r.PathValue("name")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

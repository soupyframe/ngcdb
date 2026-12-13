// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// knownErrorRoutes registers known errors: create, read,
// patch and history. There is no DELETE: a known error is retired.
func (s *Server) knownErrorRoutes() {
	m := s.mux
	m.Handle("GET /api/known-errors", s.auth(s.listKnownErrors))
	m.Handle("POST /api/known-errors", s.auth(create[knownErrorBody](s, s.store.CreateKnownError, "/api/v1/known-errors/",
		func(k store.KnownError) string { return k.ID })))
	m.Handle("GET /api/known-errors/{id}", s.auth(get(s, s.store.GetKnownError)))
	m.Handle("PATCH /api/known-errors/{id}", s.auth(patch[knownErrorBody](s, s.store.UpdateKnownError)))
	m.Handle("GET /api/known-errors/{id}/history", s.auth(s.entityHistory(store.EntityKnownError)))
	m.Handle("GET /api/cis/{id}/known-errors", s.auth(s.ciKnownErrors))
}

type knownErrorBody struct {
	store.KnownErrorInput
	Source string `json:"source"`
}

func (b knownErrorBody) input() store.KnownErrorInput { return b.KnownErrorInput }
func (b knownErrorBody) source() string               { return b.Source }

var knownErrorParams = []string{"status", "ci", "q", "limit"}

// knownErrorFilter reads ?status=open,workaround (repeatable), ci, q and
// limit; an unknown parameter is a 422.
func knownErrorFilter(r *http.Request, allowed []string) (store.KnownErrorFilter, error) {
	var probs schema.Problems
	var unknown []string
	for k := range r.URL.Query() {
		if !slices.Contains(allowed, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		probs = append(probs, fmt.Sprintf("unknown parameter(s) %s; known: %s", strings.Join(unknown, ", "), strings.Join(allowed, ", ")))
	}
	f := store.KnownErrorFilter{Statuses: queryList(r, "status"), CIID: strings.ToLower(r.URL.Query().Get("ci")),
		Query: r.URL.Query().Get("q"), Limit: queryInt(r, "limit", 0)}
	if f.Statuses == nil {
		f.Statuses = []string{}
	}
	if len(probs) > 0 {
		return f, probs
	}
	return f, nil
}

func (s *Server) listKnownErrors(w http.ResponseWriter, r *http.Request) {
	f, err := knownErrorFilter(r, knownErrorParams)
	if err != nil {
		s.fail(w, err)
		return
	}
	out, err := s.store.ListKnownErrors(r.Context(), f)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// ciKnownErrors lists the known errors affecting a CI; by default the
// active ones (open, workaround), ?status= for others.
func (s *Server) ciKnownErrors(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	f, err := knownErrorFilter(r, []string{"status", "limit"})
	if err != nil {
		s.fail(w, err)
		return
	}
	if _, err := s.store.GetCI(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	if len(f.Statuses) == 0 {
		f.Statuses = store.KnownErrorActive
	}
	f.CIID = id
	out, err := s.store.ListKnownErrors(r.Context(), f)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

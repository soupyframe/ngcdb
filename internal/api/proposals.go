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

// proposalRoutes registers placement proposals (computed on request) and
// the dismissals review queues keep.
func (s *Server) proposalRoutes() {
	m := s.mux
	m.Handle("GET /api/proposals", s.auth(s.listProposals))
	m.Handle("GET /api/dismissals", s.auth(s.listDismissals))
	m.Handle("POST /api/dismissals", s.auth(s.postDismissal))
	m.Handle("DELETE /api/dismissals/{id}", s.auth(remove(s, s.store.Undismiss)))
}

// onlyParams is a 422 for any query parameter not in allowed.
func onlyParams(r *http.Request, allowed ...string) error {
	var unknown []string
	for k := range r.URL.Query() {
		if !slices.Contains(allowed, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	slices.Sort(unknown)
	return schema.Problems{fmt.Sprintf("unknown parameter(s) %s; known: %s", strings.Join(unknown, ", "), strings.Join(allowed, ", "))}
}

// listProposals answers GET /api/proposals[?ci=HOST]: the services hosts
// report that no component claims, by name; ?ci= one host's only.
func (s *Server) listProposals(w http.ResponseWriter, r *http.Request) {
	if err := onlyParams(r, "ci"); err != nil {
		s.fail(w, err)
		return
	}
	host := strings.ToLower(r.URL.Query().Get("ci"))
	if host != "" {
		if _, err := s.store.GetCI(r.Context(), host); err != nil {
			s.fail(w, err)
			return
		}
	}
	out, err := s.store.PlacementProposals(r.Context(), host)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) listDismissals(w http.ResponseWriter, r *http.Request) {
	if err := onlyParams(r, "queue"); err != nil {
		s.fail(w, err)
		return
	}
	out, err := s.store.ListDismissals(r.Context(), r.URL.Query().Get("queue"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type dismissalBody struct {
	store.NewDismissal
	Source string `json:"source"`
}

// postDismissal records a dismissal: 201, or 200 with the existing one.
func (s *Server) postDismissal(w http.ResponseWriter, r *http.Request) {
	var b dismissalBody
	if !decode(w, r, &b) {
		return
	}
	a, err := actor(r, b.Source)
	if err != nil {
		s.fail(w, err)
		return
	}
	d, created, err := s.store.Dismiss(r.Context(), a, b.NewDismissal)
	if err != nil {
		s.fail(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
		w.Header().Set("Location", "/api/v1/dismissals/"+d.ID)
	}
	writeJSON(w, status, d)
}

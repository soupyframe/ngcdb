// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// changeRequestRoutes registers change requests: create, read,
// patch, move along the lifecycle, history, conflicts and a CI's change
// requests. There is no DELETE: a change request is cancelled.
func (s *Server) changeRequestRoutes() {
	m := s.mux
	m.Handle("GET /api/change-requests", s.auth(s.listChangeRequests))
	m.Handle("POST /api/change-requests", s.auth(create[changeRequestBody](s, s.store.CreateChangeRequest, "/api/v1/change-requests/",
		func(c store.ChangeRequest) string { return c.ID })))
	m.Handle("GET /api/change-requests/conflicts", s.auth(s.changeRequestConflicts))
	m.Handle("GET /api/change-requests/{id}", s.auth(get(s, s.store.GetChangeRequest)))
	m.Handle("PATCH /api/change-requests/{id}", s.auth(patch[changeRequestBody](s, s.store.UpdateChangeRequest)))
	m.Handle("POST /api/change-requests/{id}/transition", s.auth(patch[crTransitionBody](s, s.store.TransitionChangeRequest)))
	m.Handle("GET /api/change-requests/{id}/history", s.auth(s.entityHistory(store.EntityChangeRequest)))
	m.Handle("GET /api/cis/{id}/change-requests", s.auth(s.ciChangeRequests))
}

type changeRequestBody struct {
	store.ChangeRequestInput
	Source string `json:"source"`
}

func (b changeRequestBody) input() store.ChangeRequestInput { return b.ChangeRequestInput }
func (b changeRequestBody) source() string                  { return b.Source }

type crTransitionBody struct {
	store.CRTransition
	Source string `json:"source"`
}

func (b crTransitionBody) input() store.CRTransition { return b.CRTransition }
func (b crTransitionBody) source() string            { return b.Source }

var changeRequestParams = []string{"status", "ci", "q", "from", "to", "limit"}

// unknownParams is a problem naming the parameters not in allowed, if any.
func unknownParams(r *http.Request, allowed []string) schema.Problems {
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

// queryTime reads a time parameter (RFC 3339, a date, or now±DUR); absent
// is the zero time.
func queryTime(r *http.Request, key string, probs *schema.Problems) time.Time {
	v := r.URL.Query().Get(key)
	if v == "" {
		return time.Time{}
	}
	t, ok := store.ParseTimeArg(v, time.Now())
	if !ok {
		*probs = append(*probs, fmt.Sprintf("%s: %q is not a time (RFC 3339, YYYY-MM-DD or now-24h)", key, v))
	}
	return t
}

func changeRequestFilter(r *http.Request, allowed []string) (store.ChangeRequestFilter, error) {
	probs := unknownParams(r, allowed)
	f := store.ChangeRequestFilter{Statuses: queryList(r, "status"), CIID: strings.ToLower(r.URL.Query().Get("ci")),
		Query: r.URL.Query().Get("q"), Limit: queryInt(r, "limit", 0)}
	f.From = queryTime(r, "from", &probs)
	f.To = queryTime(r, "to", &probs)
	if len(probs) > 0 {
		return f, probs
	}
	return f, nil
}

func (s *Server) listChangeRequests(w http.ResponseWriter, r *http.Request) {
	f, err := changeRequestFilter(r, changeRequestParams)
	if err != nil {
		s.fail(w, err)
		return
	}
	out, err := s.store.ListChangeRequests(r.Context(), f)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// ciChangeRequests lists the change requests touching a CI; by default the
// active ones (submitted, approved, in progress), ?status= for others.
func (s *Server) ciChangeRequests(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	f, err := changeRequestFilter(r, []string{"status", "limit"})
	if err != nil {
		s.fail(w, err)
		return
	}
	if _, err := s.store.GetCI(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	if len(f.Statuses) == 0 {
		f.Statuses = store.ChangeRequestActive
	}
	f.CIID = id
	out, err := s.store.ListChangeRequests(r.Context(), f)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// changeRequestConflicts answers the form before it saves: ?ci=a,b
// &start=&end= [&exclude=<the CR being edited>] lists the active change
// requests touching those CIs in an overlapping window.
func (s *Server) changeRequestConflicts(w http.ResponseWriter, r *http.Request) {
	probs := unknownParams(r, []string{"ci", "start", "end", "exclude"})
	ci := queryList(r, "ci")
	start := queryTime(r, "start", &probs)
	end := queryTime(r, "end", &probs)
	if len(ci) == 0 {
		probs = append(probs, "ci is required")
	}
	if start.IsZero() || end.IsZero() {
		probs = append(probs, "start and end are required")
	}
	if len(probs) > 0 {
		s.fail(w, probs)
		return
	}
	for i := range ci {
		ci[i] = strings.ToLower(ci[i])
	}
	out, err := s.store.ChangeRequestConflicts(r.Context(), strings.ToLower(r.URL.Query().Get("exclude")), ci, start, end)
	if err != nil {
		s.fail(w, err)
		return
	}
	if out == nil {
		out = []store.CRConflict{}
	}
	writeJSON(w, http.StatusOK, out)
}

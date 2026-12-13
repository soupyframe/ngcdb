// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

func (s *Server) auditRoutes() {
	s.mux.Handle("GET /api/audit-log", s.auth(s.auditLog))
}

var auditParams = []string{"actor", "entity", "entity_id", "op", "source", "since", "until", "before", "limit"}

// auditQuery reads and checks the audit log's parameters.
func auditQuery(r *http.Request) (store.AuditQuery, schema.Problems) {
	var probs schema.Problems
	v := r.URL.Query()
	var unknown []string
	for k := range v {
		if !slices.Contains(auditParams, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		probs = append(probs, fmt.Sprintf("unknown parameter(s) %s; known: %s",
			strings.Join(unknown, ", "), strings.Join(auditParams, ", ")))
	}
	for _, k := range []string{"entity_id", "since", "until", "before", "limit"} {
		if len(v[k]) > 1 {
			probs = append(probs, k+": give it once")
		}
	}
	oneOf := func(key string, allowed []string) []string {
		list := listParam(r, key)
		for _, x := range list {
			if !slices.Contains(allowed, x) {
				probs = append(probs, fmt.Sprintf("%s %q must be one of %s", key, x, strings.Join(allowed, ", ")))
			}
		}
		return list
	}
	number := func(key string, most int64) int64 {
		raw := v.Get(key)
		if raw == "" {
			return 0
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		switch {
		case err == nil && n >= 1 && (most == 0 || n <= most):
			return n
		case most == 0:
			probs = append(probs, key+" must be a whole number from 1 (the next of the page before)")
		default:
			probs = append(probs, fmt.Sprintf("%s must be a whole number from 1 to %d (default %d)", key, most, store.DefaultAuditLimit))
		}
		return 0
	}
	q := store.AuditQuery{
		Entities: oneOf("entity", store.AuditEntities),
		EntityID: v.Get("entity_id"),
		Ops:      oneOf("op", store.Ops),
		Sources:  listParam(r, "source"),
		Before:   number("before", 0),
		Limit:    int(number("limit", store.MaxAuditLimit)),
	}
	// Not comma-separated, unlike the others: a token's name may have one.
	for _, a := range v["actor"] {
		if a != "" {
			q.Actors = append(q.Actors, a)
		}
	}
	if uuidPattern.MatchString(q.EntityID) {
		q.EntityID = strings.ToLower(q.EntityID)
	}
	if q.EntityID != "" && len(q.Entities) != 1 {
		probs = append(probs, "entity_id needs one entity")
	}
	var timeProbs schema.Problems
	q.Since, q.Until, timeProbs = timeWindow(v, "")
	return q, append(probs, timeProbs...)
}

// auditLog is GET /api/audit-log[?actor=user:alice][&entity=ci,policy]
// [&entity_id=ID][&op=update][&source=ui][&since=7d][&until=…][&before=N]
// [&limit=100]: every change_log row that matches, newest first. actor (as
// stored: user:<handle>, token:<name>, cli, system) may be given several
// times, entity, op and source also as a comma-separated list; entity_id
// (with one entity) is one object. since and until are as in GET
// /api/changes, without a default. before is the next of the page before;
// a page may have fewer than limit rows, or none, and still have a next,
// with searched_to saying how far back it got.
//
// The history of tokens, people and sessions needs the admin scope, as GET
// /api/tokens/{id}/history does: without it their rows are left out
// (hidden names them), and asking for them is a 403.
func (s *Server) auditLog(w http.ResponseWriter, r *http.Request) {
	q, probs := auditQuery(r)
	if len(probs) > 0 {
		s.fail(w, probs)
		return
	}
	if tok, _ := r.Context().Value(ctxKey{}).(store.Token); !tok.HasScope(store.ScopeAdmin) {
		for _, e := range q.Entities {
			if slices.Contains(store.AdminEntities, e) {
				writeError(w, http.StatusForbidden, fmt.Sprintf("the history of %s needs the %q scope", e, store.ScopeAdmin), nil)
				return
			}
		}
		q.Hide = store.AdminEntities
	}
	page, err := s.store.AuditLog(r.Context(), q)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

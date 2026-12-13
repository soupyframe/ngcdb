// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http"
	"net/url"
	"strconv"

	"github.com/soupyframe/ngcdb/internal/store"
)

// Query parameters of GET /api/cis beyond type, status, name, tag, limit and
// offset. They work for any CI type and any attribute:
//
//	filter=[kind.]key:op[:value]   repeatable; op is eq, ne, lt, le, gt, ge,
//	                               contains, exists or missing. Times compare
//	                               chronologically; "now", "now+30d" and
//	                               "now-12h" are allowed as time values.
//	filter=[kind.]rel.name:op[:value]  the CIs linked by a relationship
//	                               (type name outgoing, inverse name
//	                               incoming): exists, missing, contains
//	                               (a linked CI's name) or a count (eq … ge)
//	filter=pkg.name:op[:version]   an installed package
//	filter=seen.source:op[:time]   when an ingest source last reported the
//	                               CI: exists, missing, lt … ge
//	drift=true|false               only CIs with (or without) drift
//	match=all|any                  combine filters and drift with AND (default) or OR
//	sort=[-][kind.]key             order by an attribute; missing values last
//	count=true                     answer how many CIs match, in all and by
//	                               type and status (store.CICounts), instead
//	                               of the CIs; limit, offset and sort are
//	                               ignored
//
// Example: VMs in drift, without a guest agent, or with no environment set:
//
//	GET /api/cis?type=vm&match=any&drift=true
//	    &filter=observed.guest_agent:eq:false&filter=intended.environment:missing
var ciQueryParams = []string{"filter", "drift", "match", "sort", "count"}

// hasCIQuery reports whether a GET /api/cis request uses attribute queries.
func hasCIQuery(q url.Values) bool {
	for _, p := range ciQueryParams {
		if q.Has(p) {
			return true
		}
	}
	return false
}

// parseCIQuery builds a store.CIQuery from the request, collecting every
// problem with the parameters.
func parseCIQuery(r *http.Request) (store.CIQuery, []string) {
	q := r.URL.Query()
	cq := store.CIQuery{CIFilter: store.CIFilter{
		Type: q.Get("type"), Status: q.Get("status"), Name: q.Get("name"), Tag: q.Get("tag"),
		Limit: queryInt(r, "limit", 500), Offset: queryInt(r, "offset", 0),
	}}
	var problems []string
	for _, s := range q["filter"] {
		f, err := store.ParseAttrFilter(s)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		cq.Attrs = append(cq.Attrs, f)
	}
	if q.Has("drift") {
		b, err := strconv.ParseBool(q.Get("drift"))
		if err != nil {
			problems = append(problems, `drift must be "true" or "false"`)
		} else {
			cq.Drift = &b
		}
	}
	switch q.Get("match") {
	case "", "all":
	case "any":
		cq.MatchAny = true
	default:
		problems = append(problems, `match must be "all" or "any"`)
	}
	if q.Has("sort") {
		k, err := store.ParseSortKey(q.Get("sort"))
		if err != nil {
			problems = append(problems, err.Error())
		} else {
			cq.Sort = &k
		}
	}
	return cq, problems
}

// queryCIs serves GET /api/cis when attribute query parameters are present.
// The response has the same shape as the plain list.
func (s *Server) queryCIs(w http.ResponseWriter, r *http.Request) {
	cq, problems := parseCIQuery(r)
	if len(problems) > 0 {
		writeError(w, http.StatusBadRequest, "invalid query", problems)
		return
	}
	if q := r.URL.Query(); q.Has("count") {
		count, err := strconv.ParseBool(q.Get("count"))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid query", []string{`count must be "true" or "false"`})
			return
		}
		if count {
			counts, err := s.store.CountCIs(r.Context(), cq)
			if err != nil {
				s.fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, counts)
			return
		}
	}
	cis, err := s.store.QueryCIs(r.Context(), cq)
	if err == nil {
		err = s.withLinks(r, cis)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cis)
}

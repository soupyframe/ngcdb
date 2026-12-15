// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/graph"
	"github.com/soupyframe/ngcdb/internal/reconcile"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// graphRoutes registers relationship traversal: impact, paths,
// roll-ups and edge drift.
func (s *Server) graphRoutes() {
	m := s.mux
	m.Handle("GET /api/impact", s.authorize(allowReadOrReport, s.impact))
	m.Handle("GET /api/cis/{id}/impact", s.authorize(allowReadOrReport, s.ciImpact))
	m.Handle("GET /api/path", s.auth(s.path))
	m.Handle("GET /api/rollups", s.auth(s.rollups))
	m.Handle("GET /api/edge-drift", s.auth(s.edgeDrift))
	m.Handle("GET /api/cis/{id}/edge-drift", s.auth(s.ciEdgeDrift))
	m.Handle("GET /api/changes", s.auth(s.changes))
	m.Handle("GET /api/cis/{id}/changes", s.auth(s.ciChanges))
	m.Handle("GET /api/cis/{id}/upstream", s.auth(s.ciUpstream))
}

var (
	graphKinds  = []string{string(schema.Intended), string(schema.Observed)}
	graphLayers = []string{"physical", "virtual", "network", "application", "service", "business"}
)

// listParam splits a repeatable, comma-separated query parameter.
func listParam(r *http.Request, key string) []string {
	var out []string
	for _, v := range r.URL.Query()[key] {
		for x := range strings.SplitSeq(v, ",") {
			if x = strings.TrimSpace(x); x != "" && !slices.Contains(out, x) {
				out = append(out, x)
			}
		}
	}
	return out
}

// graphQuery reads the options shared by the traversal endpoints (depth,
// kind, layer) and checks every parameter, so a typo is a 422 rather than
// a silently wider or empty answer. extra lists the endpoint's own
// parameters.
func graphQuery(r *http.Request, extra ...string) (store.GraphQuery, schema.Problems) {
	var probs schema.Problems
	known := append([]string{"depth", "kind", "layer"}, extra...)
	var unknown []string
	for k := range r.URL.Query() {
		if !slices.Contains(known, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		probs = append(probs, fmt.Sprintf("unknown parameter(s) %s; known: %s",
			strings.Join(unknown, ", "), strings.Join(known, ", ")))
	}
	var q store.GraphQuery
	if v := r.URL.Query().Get("depth"); v != "" {
		d, err := strconv.Atoi(v)
		if err != nil || d < 1 || d > graph.MaxDepth {
			probs = append(probs, fmt.Sprintf("depth must be a whole number from 1 to %d (default %d)", graph.MaxDepth, graph.DefaultMaxDepth))
		}
		q.Depth = d
	}
	switch v := r.URL.Query().Get("failures"); v {
	case "":
	case "count":
	case "ignore":
		q.IgnoreFailures = slices.Contains(extra, "failures")
	default:
		probs = append(probs, fmt.Sprintf("failures %q must be count (the default: reported failures count) or ignore", v))
	}
	switch v := r.URL.Query().Get("details"); v {
	case "", "omit":
	case "include":
		q.Details = slices.Contains(extra, "details")
	default:
		probs = append(probs, fmt.Sprintf("details %q must be omit (the default: CIs of x-ngcdb-detail types, such as ports, are left out) or include", v))
	}
	q.Filter.Kinds = listParam(r, "kind")
	for _, k := range q.Filter.Kinds {
		if !slices.Contains(graphKinds, k) {
			probs = append(probs, fmt.Sprintf("kind %q must be one of %s", k, strings.Join(graphKinds, ", ")))
		}
	}
	q.Filter.Layers = listParam(r, "layer")
	for _, l := range q.Filter.Layers {
		if !slices.Contains(graphLayers, l) {
			probs = append(probs, fmt.Sprintf("layer %q must be one of %s", l, strings.Join(graphLayers, ", ")))
		}
	}
	return q, probs
}

// impact is GET /api/impact?ci=ID[,ID…][&depth=N][&kind=…][&layer=…]: the
// CIs that a failure or change of the given CIs affects, following each
// relationship type's impact rule, with the way each was reached and a
// summary (counts by type, owners). The Zabbix blast-radius webhook and
// change requests use it.
//
// A monitoring system rarely knows a CI's ID, so instead of ci the start
// may be given as it knows it (reconcile.Locate): name=H (a CI's name, or
// a value of its type's identity keys or x-ngcdb-name-keys, such as an
// FQDN), or address=IP, each narrowed by type=T; with an address and a type
// that sets x-ngcdb-address-via, match.<key>=V picks the target (an
// endpoint by address and port: type=endpoint&match.port=5432). A match
// value is read as JSON if it parses (5432 is a number), else as a string.
// No such CI is a 404 and several a 409, with the candidates as details.
//
// on.ci, on.name or on.address (with on.type) asks about a CI that failed
// only as it runs on that one, as a failure entry's "on" does: name=S (or
// one ci=ID) with on.name=H is the application known as S on host H, down
// there only.
func (s *Server) impact(w http.ResponseWriter, r *http.Request) {
	q, probs := graphQuery(withoutMatch(r), "ci", "name", "address", "type", "on.ci", "on.name", "on.address", "on.type", "failures", "details")
	v := r.URL.Query()
	ids := listParam(r, "ci")
	loc := reconcile.Locator{Type: v.Get("type"), Name: v.Get("name"), Address: v.Get("address"), Match: matchParams(v)}
	byLocator := loc.Type != "" || loc.Name != "" || loc.Address != "" || len(loc.Match) > 0
	var on *FailureOn
	if o := (FailureOn{CI: v.Get("on.ci"), Name: v.Get("on.name"), Address: v.Get("on.address"), Type: v.Get("on.type")}); o != (FailureOn{}) {
		on = &o
	}
	for _, k := range []string{"name", "address", "type", "on.ci", "on.name", "on.address", "on.type"} {
		if len(v[k]) > 1 {
			probs = append(probs, k+": give it once")
		}
	}
	switch {
	case len(ids) > 0 && byLocator:
		probs = append(probs, "give ci, or name or address (with type and match), not both")
	case on != nil && len(ids) > 1:
		probs = append(probs, "on: give one ci")
	case len(ids) == 0 && !byLocator:
		probs = append(probs, "ci: give at least one CI ID, or a name or address")
	}
	if len(ids) > 1000 {
		probs = append(probs, "ci: at most 1000 CIs")
	}
	for i, id := range ids {
		if !uuidPattern.MatchString(id) {
			probs = append(probs, fmt.Sprintf("ci %q is not a UUID", id))
		}
		ids[i] = strings.ToLower(id)
	}
	if len(probs) > 0 {
		s.fail(w, probs)
		return
	}
	if byLocator || on != nil {
		e := FailureEntry{Type: loc.Type, Name: loc.Name, Address: loc.Address, Match: loc.Match, On: on}
		if len(ids) == 1 {
			e.CI = ids[0]
		}
		ci, host, un, err := s.locateFailure(r.Context(), e)
		if err != nil {
			s.fail(w, err)
			return
		}
		if un != nil {
			status, msg := http.StatusNotFound, "no CI matches"
			if un.Reason == ingest.UnresolvedAmbiguous {
				status, msg = http.StatusConflict, "several CIs match; narrow with type (or match)"
			}
			details := un.Candidates
			if details == nil {
				details = []string{}
			}
			switch {
			case on != nil && host == nil:
				msg = "on: " + msg
			case on != nil:
				msg += " on " + host.Type + "/" + host.Name
			}
			writeError(w, status, msg+" ("+un.Reason+")", details)
			return
		}
		s.writeImpact(w, r, []store.FailurePoint{FailureResult{CI: ci, On: host}.point()}, q)
		return
	}
	s.writeImpact(w, r, wholeCIs(ids), q)
}

func wholeCIs(ids []string) []store.FailurePoint {
	out := make([]store.FailurePoint, len(ids))
	for i, id := range ids {
		out[i] = store.FailurePoint{CI: id}
	}
	return out
}

// matchParams reads the match.<key>=V parameters of GET /api/impact. A
// value that parses as JSON is used as is (a number, true); any other is a
// JSON string.
func matchParams(v url.Values) map[string]json.RawMessage {
	var out map[string]json.RawMessage
	for k, vals := range v {
		key, ok := strings.CutPrefix(k, "match.")
		if !ok || len(vals) == 0 {
			continue
		}
		if out == nil {
			out = map[string]json.RawMessage{}
		}
		raw := json.RawMessage(vals[0])
		if !json.Valid(raw) {
			raw, _ = json.Marshal(vals[0])
		}
		out[key] = raw
	}
	return out
}

// withoutMatch returns r with its match.* parameters dropped, so the
// shared parameter check doesn't call them unknown.
func withoutMatch(r *http.Request) *http.Request {
	v := r.URL.Query()
	for k := range v {
		if strings.HasPrefix(k, "match.") {
			v.Del(k)
		}
	}
	r2 := r.Clone(r.Context())
	r2.URL.RawQuery = v.Encode()
	return r2
}

// ciImpact is GET /api/cis/{id}/impact: GET /api/impact for one CI.
func (s *Server) ciImpact(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	q, probs := graphQuery(r, "failures", "details")
	if len(probs) > 0 {
		s.fail(w, probs)
		return
	}
	s.writeImpact(w, r, wholeCIs([]string{id}), q)
}

func (s *Server) writeImpact(w http.ResponseWriter, r *http.Request, starts []store.FailurePoint, q store.GraphQuery) {
	res, err := s.store.Impact(r.Context(), starts, q)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// PathResult is the body of GET /api/path.
type PathResult struct {
	Found bool            `json:"found"`
	Hops  []store.PathHop `json:"hops"`
}

// path is GET /api/path?from=ID&to=ID[&depth=N][&kind=…][&layer=…]: a
// shortest chain of relationships between two CIs, following edges either
// way; each hop names the relationship as read in the direction of travel.
// found is false when there is none within depth.
func (s *Server) path(w http.ResponseWriter, r *http.Request) {
	q, probs := graphQuery(r, "from", "to")
	ends := map[string]string{}
	for _, k := range []string{"from", "to"} {
		v := r.URL.Query().Get(k)
		if !uuidPattern.MatchString(v) {
			probs = append(probs, fmt.Sprintf("%s must be a CI ID", k))
		}
		ends[k] = strings.ToLower(v)
	}
	if len(probs) > 0 {
		s.fail(w, probs)
		return
	}
	hops, found, err := s.store.Path(r.Context(), ends["from"], ends["to"], q)
	if err != nil {
		s.fail(w, err)
		return
	}
	if hops == nil {
		hops = []store.PathHop{}
	}
	writeJSON(w, http.StatusOK, PathResult{Found: found, Hops: hops})
}

// RollupsResult is the body of GET /api/rollups.
type RollupsResult struct {
	Relationships []RollupsSet `json:"relationships"`
}

// RollupsSet is one relationship type's roll-ups.
type RollupsSet struct {
	Relationship string                   `json:"relationship"`
	Rollups      []store.RolledDependency `json:"rollups"`
	Warnings     []string                 `json:"warnings"`
}

// EdgeDriftResult is the body of GET /api/edge-drift.
type EdgeDriftResult struct {
	Relationships []EdgeDriftSet `json:"relationships"`
}

// EdgeDriftSet is one relationship type's edge drift. Dismissed lists the
// undeclared pairs a person dismissed (dismissal queue "dependency"), which
// are not in Undeclared. Unmatched lists observed edges whose values (the
// processes a connection is from) name no CI they could be attributed to:
// not drift, but why a declared dependency may be unseen.
type EdgeDriftSet struct {
	Relationship string                      `json:"relationship"`
	Undeclared   []store.RolledDependency    `json:"undeclared"`
	Dismissed    []store.DismissedDependency `json:"dismissed"`
	Unseen       []store.DeclaredDependency  `json:"unseen"`
	Unmatched    []store.UnmatchedEdge       `json:"unmatched"`
	Warnings     []string                    `json:"warnings"`
}

// rollupQuery reads and checks the roll-up parameters; known lists the
// endpoint's parameters.
func rollupQuery(r *http.Request, known ...string) (store.RollupQuery, schema.Problems) {
	var probs schema.Problems
	var unknown []string
	for k := range r.URL.Query() {
		if !slices.Contains(known, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		probs = append(probs, fmt.Sprintf("unknown parameter(s) %s; known: %s",
			strings.Join(unknown, ", "), strings.Join(known, ", ")))
	}
	v := r.URL.Query()
	q := store.RollupQuery{Relationship: v.Get("relationship"), Rule: v.Get("rule"), CI: strings.ToLower(v.Get("ci"))}
	if q.Relationship != "" && !schema.NamePattern.MatchString(q.Relationship) {
		probs = append(probs, fmt.Sprintf("relationship %q is not a relationship type name", q.Relationship))
	}
	if q.CI != "" && !uuidPattern.MatchString(q.CI) {
		probs = append(probs, fmt.Sprintf("ci %q is not a UUID", q.CI))
	}
	return q, probs
}

// rollups is GET /api/rollups[?relationship=depends_on][&rule=host][&ci=ID]:
// the pairs of CIs that each relationship type's roll-up rules connect
// (host → host, application → application, service → service depends_on
// from observed endpoint edges, with the infra pack), each with one chain
// of edges as evidence and whether it is declared.
func (s *Server) rollups(w http.ResponseWriter, r *http.Request) {
	q, probs := rollupQuery(r, "relationship", "rule", "ci")
	if len(probs) > 0 {
		s.fail(w, probs)
		return
	}
	sets, err := s.store.Rollups(r.Context(), q)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := RollupsResult{Relationships: make([]RollupsSet, len(sets))}
	for i, set := range sets {
		out.Relationships[i] = RollupsSet{Relationship: set.Relationship, Rollups: set.Rollups, Warnings: set.Warnings}
	}
	writeJSON(w, http.StatusOK, out)
}

// edgeDrift is GET /api/edge-drift[?relationship=depends_on][&ci=ID]:
// roll-ups compared with declared (intended) edges.
// undeclared: seen, allowed by the relationship type, never declared
// (shadow dependencies). unseen: declared between end types a rule covers,
// never seen (stale documentation, or traffic no collector reports).
// dismissed: undeclared pairs a person dismissed (queue "dependency").
func (s *Server) edgeDrift(w http.ResponseWriter, r *http.Request) {
	q, probs := rollupQuery(r, "relationship", "ci")
	if len(probs) > 0 {
		s.fail(w, probs)
		return
	}
	s.writeEdgeDrift(w, r, q)
}

// ciEdgeDrift is GET /api/cis/{id}/edge-drift: GET /api/edge-drift?ci=ID.
func (s *Server) ciEdgeDrift(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	q, probs := rollupQuery(r, "relationship")
	if len(probs) > 0 {
		s.fail(w, probs)
		return
	}
	q.CI = id
	s.writeEdgeDrift(w, r, q)
}

func (s *Server) writeEdgeDrift(w http.ResponseWriter, r *http.Request, q store.RollupQuery) {
	sets, err := s.store.Rollups(r.Context(), q)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := EdgeDriftResult{Relationships: make([]EdgeDriftSet, len(sets))}
	for i, set := range sets {
		out.Relationships[i] = EdgeDriftSet{Relationship: set.Relationship, Undeclared: set.Undeclared,
			Dismissed: set.Dismissed, Unseen: set.Unseen, Unmatched: set.Unmatched, Warnings: set.Warnings}
	}
	writeJSON(w, http.StatusOK, out)
}

// changesQuery reads the parameters of the changes endpoints: the graph
// options, around (causes, the default, or all), since (default 24h
// before until), until (default now) and limit. since and until take an
// absolute time (RFC 3339 or YYYY-MM-DD), now±DUR, or a bare duration
// meaning that long ago ("24h", "7d"). A bare duration in since counts
// back from until, so an old alert's link (until alone) gets the day
// before the alert, not the day before now.
func changesQuery(r *http.Request, extra ...string) (store.ChangesQuery, schema.Problems) {
	gq, probs := graphQuery(r, append([]string{"around", "since", "until", "limit"}, extra...)...)
	q := store.ChangesQuery{Graph: gq}
	v := r.URL.Query()
	switch v.Get("around") {
	case "", "causes":
	case "all":
		q.All = true
	default:
		probs = append(probs, "around must be causes (what could affect these CIs, and their neighbours) or all (every CI within depth)")
	}
	since, until, timeProbs := timeWindow(v, "24h")
	q.Since, q.Until, probs = since, until, append(probs, timeProbs...)
	if s := v.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 1000 {
			probs = append(probs, "limit must be a whole number from 1 to 1000 (default 200)")
		}
		q.Limit = n
	}
	return q, probs
}

// timeWindow reads since and until as changesQuery describes them;
// defSince is since when it isn't given ("": no lower bound).
func timeWindow(v url.Values, defSince string) (since, until time.Time, probs schema.Problems) {
	now := time.Now()
	when := func(key, def string, base time.Time) time.Time {
		s := v.Get(key)
		if s == "" {
			s = def
		}
		if s == "" {
			return time.Time{}
		}
		if d, ok := store.ParseDuration(s); ok {
			return base.Add(-d)
		}
		t, ok := store.ParseTimeArg(s, now)
		if !ok {
			probs = append(probs, fmt.Sprintf("%s %q is not a time (2026-11-14T08:00:00Z, now-12h, or a duration such as 24h or 7d)", key, s))
		}
		return t
	}
	until = when("until", "", now)
	base := now
	if !until.IsZero() {
		base = until
	}
	since = when("since", defSince, base)
	if !until.IsZero() && !until.After(since) {
		probs = append(probs, "until must be after since")
	}
	return since, until, probs
}

// changes is GET /api/changes?ci=ID[,ID…][&since=24h][&until=…][&depth=3]
// [&around=causes|all][&kind=…][&layer=…][&limit=200]: the change_log
// entries in the window that touch the CIs or the CIs near them:
// everything whose failure or change reaches them by the impact
// rules, up to depth hops, and their direct neighbours. A Zabbix alert
// links here with until set to the event time.
func (s *Server) changes(w http.ResponseWriter, r *http.Request) {
	q, probs := changesQuery(r, "ci")
	ids := listParam(r, "ci")
	if len(ids) == 0 {
		probs = append(probs, "ci: give at least one CI ID")
	}
	if len(ids) > 1000 {
		probs = append(probs, "ci: at most 1000 CIs")
	}
	for i, id := range ids {
		if !uuidPattern.MatchString(id) {
			probs = append(probs, fmt.Sprintf("ci %q is not a UUID", id))
		}
		ids[i] = strings.ToLower(id)
	}
	if len(probs) > 0 {
		s.fail(w, probs)
		return
	}
	s.writeChanges(w, r, ids, q)
}

// ciChanges is GET /api/cis/{id}/changes: GET /api/changes for one CI.
func (s *Server) ciChanges(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	q, probs := changesQuery(r)
	if len(probs) > 0 {
		s.fail(w, probs)
		return
	}
	s.writeChanges(w, r, []string{id}, q)
}

func (s *Server) writeChanges(w http.ResponseWriter, r *http.Request, ids []string, q store.ChangesQuery) {
	res, err := s.store.ChangesAround(r.Context(), ids, q)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ciUpstream is GET /api/cis/{id}/upstream: what the CI is built from, the
// CIs whose failure reaches it (store.Upstream). Takes depth (default 4),
// kind, layer and details.
func (s *Server) ciUpstream(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	q, probs := graphQuery(r, "details")
	if len(probs) > 0 {
		s.fail(w, probs)
		return
	}
	res, err := s.store.Upstream(r.Context(), id, q)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http"
	"slices"
	"strings"

	"github.com/soupyframe/ngcdb/internal/config"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// configRoutes registers the config context, rendered config and inventory
// endpoints.
func (s *Server) configRoutes() {
	m := s.mux
	m.Handle("GET /api/config-contexts", s.auth(s.listConfigContexts))
	m.Handle("POST /api/config-contexts", s.auth(s.createConfigContext))
	m.Handle("GET /api/config-contexts/{name}", s.auth(s.getConfigContext))
	m.Handle("PUT /api/config-contexts/{name}", s.auth(s.putConfigContext))
	m.Handle("DELETE /api/config-contexts/{name}", s.auth(s.deleteConfigContext))
	m.Handle("GET /api/config-contexts/{name}/history", s.auth(s.configContextHistory))
	m.Handle("GET /api/cis/{id}/config", s.auth(s.ciConfig))
	m.Handle("GET /api/inventory", s.auth(s.inventory))
}

// ConfigContextRequest is the body of POST /api/config-contexts and
// PUT /api/config-contexts/{name}: the definition plus an optional source
// for change_log (default "api"; ngcdbctl sends "ngcdbctl").
type ConfigContextRequest struct {
	config.Context
	Source string `json:"source,omitempty"`
}

func (s *Server) listConfigContexts(w http.ResponseWriter, r *http.Request) {
	cs, err := s.store.ListConfigContexts(r.Context(), config.CanonicalScopeKind(r.URL.Query().Get("scope_kind")))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cs)
}

func (s *Server) getConfigContext(w http.ResponseWriter, r *http.Request) {
	c, err := s.store.GetConfigContext(r.Context(), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) createConfigContext(w http.ResponseWriter, r *http.Request) {
	var req ConfigContextRequest
	if !decode(w, r, &req) {
		return
	}
	a, err := actor(r, req.Source)
	if err != nil {
		s.fail(w, err)
		return
	}
	c, _, err := s.store.PutConfigContext(r.Context(), a, req.Context, true)
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/config-contexts/"+c.Name)
	writeJSON(w, http.StatusCreated, c)
}

func (s *Server) putConfigContext(w http.ResponseWriter, r *http.Request) {
	var req ConfigContextRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Name == "" {
		req.Name = r.PathValue("name")
	}
	if req.Name != r.PathValue("name") {
		writeError(w, http.StatusBadRequest, "name in body does not match the URL", nil)
		return
	}
	a, err := actor(r, req.Source)
	if err != nil {
		s.fail(w, err)
		return
	}
	c, result, err := s.store.PutConfigContext(r.Context(), a, req.Context, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	status := http.StatusOK
	if result == store.Created {
		status = http.StatusCreated
	}
	writeJSON(w, status, PutResult[config.Context]{Result: result, Definition: c})
}

// deleteConfigContext removes a context; its last definition stays in
// change_log. An optional ?source= names the source recorded there.
func (s *Server) deleteConfigContext(w http.ResponseWriter, r *http.Request) {
	a, err := actor(r, r.URL.Query().Get("source"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if err = s.store.DeleteConfigContext(r.Context(), a, r.PathValue("name")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) configContextHistory(w http.ResponseWriter, r *http.Request) {
	c, err := s.store.GetConfigContext(r.Context(), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	h, err := s.store.EntityHistory(r.Context(), store.EntityConfigContext, c.ID, queryInt(r, "limit", 100))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, h)
}

// CIConfig is the body of GET /api/cis/{id}/config: the CI's rendered
// variables (exactly its inventory hostvars), with provenance per leaf and
// the contexts applied, in merge order.
type CIConfig struct {
	CI struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Name string `json:"name"`
	} `json:"ci"`
	config.Result
}

func (s *Server) ciConfig(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	rels := !queryFalse(r, "relationships")
	snap, err := s.store.ConfigSnapshot(r.Context(), store.SnapshotFilter{IDs: []string{id}, Relationships: rels})
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(snap.CIs) == 0 {
		writeError(w, http.StatusNotFound, "not found", nil)
		return
	}
	set, err := config.NewSet(snap.Contexts)
	if err != nil {
		s.fail(w, err)
		return
	}
	c := &snap.CIs[0]
	var out CIConfig
	out.CI.ID, out.CI.Type, out.CI.Name = c.ID, c.Type, c.Name
	out.Result = set.Render(store.ConfigTarget(c), true)
	out.Vars[config.ReservedVar] = ngcdbVar(c, !queryFalse(r, "observed"), rels)
	out.Provenance["/"+config.ReservedVar] = config.ReservedVar
	writeJSON(w, http.StatusOK, out)
}

// inventory is GET /api/inventory: Ansible's JSON inventory for every CI of
// the inventory host types (x-ngcdb-inventory: true), or of ?type=.
//
// Query parameters (each repeatable or comma-separated):
//
//	type      CI types to include (default: the inventory host types)
//	status    CI statuses to include (default: active)
//	group_by  attributes to group on, as "<key>_<value>" (default: environment,role)
//	observed       "false" leaves observed values out of the ngcdb hostvar
//	relationships  "false" leaves relationships out of the ngcdb hostvar
func (s *Server) inventory(w http.ResponseWriter, r *http.Request) {
	statuses := queryList(r, "status")
	if len(statuses) == 0 {
		statuses = []string{store.StatusActive}
	}
	groupBy := queryList(r, "group_by")
	if !r.URL.Query().Has("group_by") {
		groupBy = config.DefaultGroupBy
	}
	var problems schema.Problems
	for _, k := range groupBy {
		if !schema.NamePattern.MatchString(k) {
			problems = append(problems, "group_by: "+k+" is not an attribute name")
		}
	}
	if len(problems) > 0 {
		s.fail(w, problems)
		return
	}
	rels := !queryFalse(r, "relationships")
	snap, err := s.store.ConfigSnapshot(r.Context(), store.SnapshotFilter{Types: queryList(r, "type"), Statuses: statuses, Relationships: rels, MissedRuns: s.ingest.StaleAfter()})
	if err != nil {
		s.fail(w, err)
		return
	}
	set, err := config.NewSet(snap.Contexts)
	if err != nil {
		s.fail(w, err)
		return
	}
	observed := !queryFalse(r, "observed")
	hosts := make([]config.Host, len(snap.CIs))
	for i := range snap.CIs {
		c := &snap.CIs[i]
		t := store.ConfigTarget(c)
		vars := set.Render(t, false).Vars
		vars[config.ReservedVar] = ngcdbVar(c, observed, rels)
		hosts[i] = config.Host{ID: c.ID, Name: c.Name, Type: c.Type, ReplacedBy: snap.Replaced[c.ID], Tags: c.Tags, Match: t.Match, Vars: vars}
	}
	writeJSON(w, http.StatusOK, config.BuildInventory(hosts, groupBy))
}

// ngcdbVar is the reserved "ngcdb" hostvar: the CI's identity and metadata,
// plus its effective observed values (facts from collectors) and its
// relationships (see store.LoadLinks).
func ngcdbVar(c *store.CI, withObserved, withRelationships bool) map[string]any {
	v := map[string]any{
		"id":     c.ID,
		"type":   c.Type,
		"name":   c.Name,
		"status": c.Status,
		"owner":  c.Owner,
		"tags":   c.Tags,
	}
	if withObserved {
		v["observed"] = c.Effective(schema.Observed)
	}
	if withRelationships {
		v["relationships"] = c.Relationships
	}
	return v
}

// queryList returns a repeatable, comma-separated query parameter.
func queryList(r *http.Request, key string) []string {
	var out []string
	for _, v := range r.URL.Query()[key] {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
}

func queryTrue(r *http.Request, key string) bool {
	switch strings.ToLower(r.URL.Query().Get(key)) {
	case "true", "1", "yes":
		return true
	}
	return false
}

func queryFalse(r *http.Request, key string) bool {
	switch strings.ToLower(r.URL.Query().Get(key)) {
	case "false", "0", "no":
		return true
	}
	return false
}

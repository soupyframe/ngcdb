// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"net/http"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// CreateCIRequest is the body of POST /api/cis.
type CreateCIRequest struct {
	store.NewCI
	Source string `json:"source"`
}

// SetAttributesRequest is the body of POST /api/cis/{id}/attributes.
type SetAttributesRequest struct {
	Kind   schema.Kind                `json:"kind"`
	Source string                     `json:"source"`
	Values map[string]json.RawMessage `json:"values"`
}

// PutAttributeRequest is the body of PUT /api/cis/{id}/attributes/{key}.
type PutAttributeRequest struct {
	Kind   schema.Kind     `json:"kind"`
	Source string          `json:"source"`
	Value  json.RawMessage `json:"value"`
}

// SetAttributesResponse lists the keys whose value changed.
type SetAttributesResponse struct {
	Changed []string `json:"changed"`
	CI      store.CI `json:"ci"`
}

func (s *Server) listCIs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if hasCIQuery(q) {
		s.queryCIs(w, r) // filter, drift, match, sort: see ciquery.go
		return
	}
	cis, err := s.store.ListCIs(r.Context(), store.CIFilter{
		Type: q.Get("type"), Status: q.Get("status"), Name: q.Get("name"), Tag: q.Get("tag"),
		Limit: queryInt(r, "limit", 500), Offset: queryInt(r, "offset", 0),
	})
	if err == nil {
		err = s.withLinks(r, cis)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cis)
}

// withLinks fills each CI's relationships if the request asks for them
// with ?relationships=true, and clears links a rel. filter loaded otherwise.
func (s *Server) withLinks(r *http.Request, cis []store.CI) error {
	if !queryTrue(r, "relationships") {
		for i := range cis {
			cis[i].Relationships = nil
		}
		return nil
	}
	return s.store.LoadLinks(r.Context(), cis)
}

func (s *Server) createCI(w http.ResponseWriter, r *http.Request) {
	var req CreateCIRequest
	if !decode(w, r, &req) {
		return
	}
	a, err := actor(r, req.Source)
	if err != nil {
		s.fail(w, err)
		return
	}
	c, err := s.store.CreateCI(r.Context(), a, req.NewCI)
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/cis/"+c.ID)
	writeJSON(w, http.StatusCreated, c)
}

func (s *Server) getCI(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	c, err := s.store.GetCI(r.Context(), id)
	cs := []store.CI{c}
	if err == nil {
		err = s.withLinks(r, cs)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cs[0])
}

func (s *Server) patchCI(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		store.CIPatch
		Source string `json:"source"`
	}
	if !decode(w, r, &req) {
		return
	}
	a, err := actor(r, req.Source)
	if err != nil {
		s.fail(w, err)
		return
	}
	c, err := s.store.UpdateCI(r.Context(), a, id, req.CIPatch)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// patchCIs is PATCH /api/cis: a bulk edit, {"changes": [{"id", "owner",
// "tags", "name", "status", "intended": {key: value}}], "source"}, applied
// in one transaction (all or none). It answers {"cis": [...]}, each CI as
// it is afterwards, in the order given.
func (s *Server) patchCIs(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Changes []store.CIChange `json:"changes"`
		Source  string           `json:"source"`
	}
	if !decode(w, r, &req) {
		return
	}
	a, err := actor(r, req.Source)
	if err != nil {
		s.fail(w, err)
		return
	}
	cis, err := s.store.UpdateCIs(r.Context(), a, req.Changes)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cis": cis})
}

// retireCI is DELETE /api/cis/{id}: CIs are never hard-deleted, only retired.
// An optional ?source= names the source recorded in change_log.
func (s *Server) retireCI(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	a, err := actor(r, r.URL.Query().Get("source"))
	if err != nil {
		s.fail(w, err)
		return
	}
	retired := store.StatusRetired
	c, err := s.store.UpdateCI(r.Context(), a, id, store.CIPatch{Status: &retired})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) setAttributes(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req SetAttributesRequest
	if !decode(w, r, &req) {
		return
	}
	s.writeAttributes(w, r, id, req.Kind, req.Source, req.Values)
}

func (s *Server) putAttribute(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req PutAttributeRequest
	if !decode(w, r, &req) {
		return
	}
	if len(req.Value) == 0 {
		writeError(w, http.StatusBadRequest, `"value" is required`, nil)
		return
	}
	s.writeAttributes(w, r, id, req.Kind, req.Source, map[string]json.RawMessage{r.PathValue("key"): req.Value})
}

func (s *Server) writeAttributes(w http.ResponseWriter, r *http.Request, id string, kind schema.Kind, source string, values map[string]json.RawMessage) {
	if _, err := schema.ParseKind(string(kind)); err != nil {
		s.fail(w, schema.Problems{err.Error()})
		return
	}
	a, err := actor(r, source)
	if err != nil {
		s.fail(w, err)
		return
	}
	changed, err := s.store.SetAttributes(r.Context(), a, id, kind, values)
	if err != nil {
		s.fail(w, err)
		return
	}
	c, err := s.store.GetCI(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if changed == nil {
		changed = []string{}
	}
	writeJSON(w, http.StatusOK, SetAttributesResponse{Changed: changed, CI: c})
}

// deleteAttribute removes the value for ?kind= and ?source= (default "api").
func (s *Server) deleteAttribute(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	kind, err := schema.ParseKind(r.URL.Query().Get("kind"))
	if err != nil {
		s.fail(w, schema.Problems{err.Error()})
		return
	}
	a, err := actor(r, r.URL.Query().Get("source"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.DeleteAttribute(r.Context(), a, id, r.PathValue("key"), kind); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) ciHistory(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if _, err := s.store.GetCI(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	h, err := s.store.History(r.Context(), id, queryInt(r, "limit", 100))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, h)
}

func (s *Server) ciRelationships(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	rels, err := s.store.ListRelationships(r.Context(), store.RelationshipFilter{CI: id, Type: r.URL.Query().Get("type"), Kind: r.URL.Query().Get("kind")})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rels)
}

// CreateRelationshipRequest is the body of POST /api/relationships.
type CreateRelationshipRequest struct {
	store.NewRelationship
	Source string `json:"source"`
}

func (s *Server) listRelationships(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.RelationshipFilter{CI: q.Get("ci"), Type: q.Get("type"), Kind: q.Get("kind"), Source: q.Get("source")}
	if f.CI != "" && !uuidPattern.MatchString(f.CI) {
		writeError(w, http.StatusBadRequest, "ci must be a UUID", nil)
		return
	}
	rels, err := s.store.ListRelationships(r.Context(), f)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rels)
}

func (s *Server) createRelationship(w http.ResponseWriter, r *http.Request) {
	var req CreateRelationshipRequest
	if !decode(w, r, &req) {
		return
	}
	if !uuidPattern.MatchString(req.FromCI) || !uuidPattern.MatchString(req.ToCI) {
		s.fail(w, schema.Problems{"from_ci and to_ci must be CI UUIDs"})
		return
	}
	if req.Kind == "" {
		req.Kind = schema.Intended
	}
	a, err := actor(r, req.Source)
	if err != nil {
		s.fail(w, err)
		return
	}
	rel, _, err := s.store.PutRelationship(r.Context(), a, req.NewRelationship, true)
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/relationships/"+rel.ID)
	writeJSON(w, http.StatusCreated, rel)
}

func (s *Server) getRelationship(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	rel, err := s.store.GetRelationship(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rel)
}

// patchRelationship replaces an edge's attributes and/or confidence. The
// edge keeps its kind and source; the actor is still recorded.
func (s *Server) patchRelationship(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Attributes json.RawMessage `json:"attributes"`
		Confidence *float32        `json:"confidence"`
	}
	if !decode(w, r, &req) {
		return
	}
	cur, err := s.store.GetRelationship(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	in := store.NewRelationship{Type: cur.Type, FromCI: cur.FromCI, ToCI: cur.ToCI, Kind: cur.Kind,
		Attributes: cur.Attributes, Confidence: cur.Confidence}
	if req.Attributes != nil {
		in.Attributes = req.Attributes
	}
	if req.Confidence != nil {
		in.Confidence = req.Confidence
	}
	a, _ := actor(r, cur.Source)
	rel, _, err := s.store.PutRelationship(r.Context(), a, in, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rel)
}

// deleteRelationship is DELETE /api/relationships/{id}. An optional
// ?source= names the source recorded in change_log.
func (s *Server) deleteRelationship(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	a, err := actor(r, r.URL.Query().Get("source"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.DeleteRelationship(r.Context(), a, id); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) postIngest(w http.ResponseWriter, r *http.Request) {
	var req ingest.Request
	if !decode(w, r, &req) {
		return
	}
	a, err := actor(r, r.PathValue("source"))
	if err != nil {
		s.fail(w, err)
		return
	}
	// An ingest token sends one scope and its item types only, a collect
	// token its item types if it lists any. Refused before the run starts,
	// so it leaves no ingest_run row. Its run may not write the CIs that
	// another scope's ingest token reports either.
	process := s.ingest.Process
	if tok, _ := r.Context().Value(ctxKey{}).(store.Token); (tok.HasScope(store.ScopeIngest) || tok.HasScope(store.ScopeCollect)) && tok.Grant != nil {
		process = s.ingest.ProcessExclusive
		types := make([]string, len(req.Items))
		for i, it := range req.Items {
			types[i] = it.Type
		}
		if problems := tok.Grant.Check(a.Source, req.Scope, types); len(problems) > 0 {
			writeError(w, http.StatusForbidden, "request is outside this token's grant", problems)
			return
		}
	}
	a.Client = r.UserAgent()
	resp, err := process(r.Context(), a, req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

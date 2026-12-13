// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// The schema directory: a folder of schema-pack YAML on the server
// (NGCDB_SCHEMA_DIR), usually a checkout of the Git repository that holds
// the types. The API previews how it differs from the stored types and
// applies it, the same as `ngcdbctl schema apply DIR`. Types are still
// written as YAML and reviewed in Git; this only loads what is on disk.
// Nothing is deleted: a type missing from the files is reported, not removed.

// WithSchemaDir enables GET /api/schema/pending and POST /api/schema/apply
// for the schema pack under dir. Without it both answer 404.
func WithSchemaDir(dir string) Option {
	return func(s *Server) { s.schemaDir = dir }
}

// Schema change statuses in SchemaPending.
const (
	SchemaNew        = "new"          // in the files, not on the server
	SchemaChanged    = "changed"      // in both, different
	SchemaUnchanged  = "unchanged"    // in both, the same
	SchemaNotInFiles = "not_in_files" // on the server only; left as it is
)

// SchemaChange is one CI type or relationship type in SchemaPending.
type SchemaChange struct {
	Kind          string            `json:"kind"` // ci_type or relationship_type
	Name          string            `json:"name"`
	Status        string            `json:"status"`
	ServerVersion int               `json:"server_version,omitempty"`
	Diff          []schema.DiffLine `json:"diff,omitempty"` // server → files, for new and changed
}

// SchemaPending is the body of GET /api/schema/pending.
type SchemaPending struct {
	Dir     string         `json:"dir"`
	Pending int            `json:"pending"` // new + changed
	Changes []SchemaChange `json:"changes"`
}

// SchemaApplied is the body of POST /api/schema/apply: 200 when every
// definition applied, else 422 with the usual error and details as well.
type SchemaApplied struct {
	Error   string         `json:"error,omitempty"`
	Details []string       `json:"details,omitempty"`
	Results []SchemaResult `json:"results"`
	Failed  int            `json:"failed"`
}

// SchemaResult is the outcome for one definition: created, updated,
// unchanged, or failed with an error.
type SchemaResult struct {
	Kind    string   `json:"kind"`
	Name    string   `json:"name"`
	Result  string   `json:"result"`
	Error   string   `json:"error,omitempty"`
	Details []string `json:"details,omitempty"`
}

func (s *Server) schemaRoutes() {
	s.mux.Handle("GET /api/schema/pending", s.auth(s.schemaPending))
	s.mux.Handle("POST /api/schema/apply", s.auth(s.schemaApply))
}

// loadSchemaDir loads the pack, or writes the error response and returns nil.
func (s *Server) loadSchemaDir(w http.ResponseWriter) *schema.Pack {
	if s.schemaDir == "" {
		writeError(w, http.StatusNotFound, "no schema directory configured (set NGCDB_SCHEMA_DIR on the server)", nil)
		return nil
	}
	pack, err := schema.LoadPaths(s.schemaDir)
	if err != nil {
		details := []string{err.Error()}
		if p, ok := schema.AsProblems(err); ok {
			details = p
		}
		// File names relative to the directory: the server's own paths
		// mean nothing to the reader.
		prefix := filepath.Clean(s.schemaDir) + string(filepath.Separator)
		for i, d := range details {
			details[i] = strings.ReplaceAll(d, prefix, "")
		}
		writeError(w, http.StatusUnprocessableEntity, "the schema files are not valid", details)
		return nil
	}
	return pack
}

func (s *Server) schemaPending(w http.ResponseWriter, r *http.Request) {
	pack := s.loadSchemaDir(w)
	if pack == nil {
		return
	}
	ctx := r.Context()
	res := SchemaPending{Dir: filepath.Base(filepath.Clean(s.schemaDir)), Changes: []SchemaChange{}}
	add := func(c SchemaChange) {
		if c.Status == SchemaNew || c.Status == SchemaChanged {
			res.Pending++
		}
		res.Changes = append(res.Changes, c)
	}

	inFiles := map[string]bool{}
	for _, t := range pack.CITypes {
		inFiles["ci_type/"+t.Name] = true
		c := SchemaChange{Kind: "ci_type", Name: t.Name}
		cur, err := s.store.GetCIType(ctx, t.Name)
		switch {
		case errors.Is(err, store.ErrNotFound):
			c.Status, c.Diff = SchemaNew, schema.LineDiff("", t.Definition(), true)
		case err != nil:
			s.fail(w, err)
			return
		case schema.SameCIType(cur, t):
			c.Status, c.ServerVersion = SchemaUnchanged, cur.Version
		default:
			c.Status, c.ServerVersion, c.Diff = SchemaChanged, cur.Version, schema.LineDiff(cur.Definition(), t.Definition(), true)
		}
		add(c)
	}
	for _, t := range pack.RelationshipTypes {
		inFiles["relationship_type/"+t.Name] = true
		c := SchemaChange{Kind: "relationship_type", Name: t.Name}
		cur, err := s.store.GetRelationshipType(ctx, t.Name)
		switch {
		case errors.Is(err, store.ErrNotFound):
			c.Status, c.Diff = SchemaNew, schema.LineDiff("", t.Definition(), true)
		case err != nil:
			s.fail(w, err)
			return
		case schema.SameRelationshipType(cur, t):
			c.Status, c.ServerVersion = SchemaUnchanged, cur.Version
		default:
			c.Status, c.ServerVersion, c.Diff = SchemaChanged, cur.Version, schema.LineDiff(cur.Definition(), t.Definition(), true)
		}
		add(c)
	}

	cts, err := s.store.ListCITypes(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, t := range cts {
		if !inFiles["ci_type/"+t.Name] {
			add(SchemaChange{Kind: "ci_type", Name: t.Name, Status: SchemaNotInFiles, ServerVersion: t.Version})
		}
	}
	rts, err := s.store.ListRelationshipTypes(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, t := range rts {
		if !inFiles["relationship_type/"+t.Name] {
			add(SchemaChange{Kind: "relationship_type", Name: t.Name, Status: SchemaNotInFiles, ServerVersion: t.Version})
		}
	}
	// Pending first, then by kind and name, so the list reads top down.
	rank := map[string]int{SchemaNew: 0, SchemaChanged: 0, SchemaNotInFiles: 1, SchemaUnchanged: 2}
	slices.SortStableFunc(res.Changes, func(a, b SchemaChange) int {
		if d := rank[a.Status] - rank[b.Status]; d != 0 {
			return d
		}
		if a.Kind != b.Kind {
			return strings.Compare(a.Kind, b.Kind)
		}
		return strings.Compare(a.Name, b.Name)
	})
	writeJSON(w, http.StatusOK, res)
}

// schemaApply upserts every definition in the files: CI types first, then
// relationship types (which reference them). Each one is its own write, as
// with `ngcdbctl schema apply`, so one bad definition does not hold back the
// others; the response says which failed and why.
func (s *Server) schemaApply(w http.ResponseWriter, r *http.Request) {
	pack := s.loadSchemaDir(w)
	if pack == nil {
		return
	}
	a, err := actor(r, "schema-dir")
	if err != nil {
		s.fail(w, err)
		return
	}
	res := SchemaApplied{Results: []SchemaResult{}}
	record := func(kind, name, result string, err error) bool {
		sr := SchemaResult{Kind: kind, Name: name, Result: result}
		if err != nil {
			p, isProblem := schema.AsProblems(err)
			if !isProblem && !errors.Is(err, store.ErrConflict) {
				s.fail(w, err)
				return false
			}
			sr.Result, sr.Error, sr.Details = "failed", fmt.Sprintf("%s %s was not applied", kind, name), p
			if !isProblem {
				sr.Details = []string{err.Error()}
			}
			res.Failed++
		}
		res.Results = append(res.Results, sr)
		return true
	}
	for _, t := range pack.CITypes {
		_, result, err := s.store.PutCIType(r.Context(), a, t, false)
		if !record("ci_type", t.Name, result, err) {
			return
		}
	}
	for _, t := range pack.RelationshipTypes {
		_, result, err := s.store.PutRelationshipType(r.Context(), a, t, false)
		if !record("relationship_type", t.Name, result, err) {
			return
		}
	}
	status := http.StatusOK
	if res.Failed > 0 {
		status = http.StatusUnprocessableEntity
		res.Error = fmt.Sprintf("%d definition(s) failed", res.Failed)
		for _, sr := range res.Results {
			for _, d := range sr.Details {
				res.Details = append(res.Details, sr.Kind+" "+sr.Name+": "+d)
			}
		}
	}
	writeJSON(w, status, res)
}

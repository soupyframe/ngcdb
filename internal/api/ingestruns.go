// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

var runStatuses = []string{store.RunRunning, store.RunSucceeded, store.RunPartial, store.RunFailed}

// listIngestRuns serves GET /api/ingest-runs: runs newest first, filtered by
// source and status (running, succeeded, partial or failed), paged with
// limit (default 100, at most 1000) and offset.
func (s *Server) listIngestRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.IngestRunFilter{Source: q.Get("source"), Status: q.Get("status"),
		Limit: queryInt(r, "limit", 100), Offset: queryInt(r, "offset", 0)}
	if f.Status != "" && !slices.Contains(runStatuses, f.Status) {
		s.fail(w, schema.Problems{fmt.Sprintf("status must be one of %v", runStatuses)})
		return
	}
	runs, err := s.store.ListIngestRuns(r.Context(), f)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, runs)
}

func (s *Server) getIngestRun(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	run, err := s.store.GetIngestRun(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, run)
}

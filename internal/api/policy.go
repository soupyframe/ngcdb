// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/soupyframe/ngcdb/internal/policy"
	"github.com/soupyframe/ngcdb/internal/store"
)

// policyRoutes registers compliance policies and their results.
// A policy is data: a CI type, statuses, selector filters (which CIs it
// covers) and require filters (what each must satisfy), in the filter
// language of GET /api/cis.
func (s *Server) policyRoutes() {
	m := s.mux
	m.Handle("GET /api/policies", s.auth(s.listPolicies))
	m.Handle("GET /api/policies/{name}", s.auth(s.getPolicy))
	m.Handle("PUT /api/policies/{name}", s.auth(s.putPolicy))
	m.Handle("DELETE /api/policies/{name}", s.auth(s.deletePolicy))
	m.Handle("GET /api/policies/{name}/history", s.auth(s.policyHistory))
	m.Handle("GET /api/compliance", s.auth(s.compliance))
	m.Handle("POST /api/compliance/preview", s.auth(s.previewPolicy))
	m.Handle("GET /api/cis/{id}/compliance", s.auth(s.ciCompliance))
}

// PolicyRequest is the body of PUT /api/policies/{name}: the definition
// plus an optional source for change_log (default "api").
type PolicyRequest struct {
	policy.Policy
	Source string `json:"source,omitempty"`
}

// listPolicies is GET /api/policies, or with ?deleted=true the deleted
// policies whose names are free, each with its last definition (from
// change_log), when and by whom it was deleted: what the UI restores from.
func (s *Server) listPolicies(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("deleted") == "true" {
		ds, err := s.store.DeletedPolicies(r.Context())
		if err != nil {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, ds)
		return
	}
	ps, err := s.store.ListPolicies(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ps)
}

func (s *Server) getPolicy(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetPolicy(r.Context(), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// putPolicy is an idempotent upsert, like PUT /api/config-contexts/{name}.
func (s *Server) putPolicy(w http.ResponseWriter, r *http.Request) {
	var req PolicyRequest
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
	p, result, err := s.store.PutPolicy(r.Context(), a, req.Policy)
	if err != nil {
		s.fail(w, err)
		return
	}
	status := http.StatusOK
	if result == store.Created {
		status = http.StatusCreated
	}
	writeJSON(w, status, PutResult[policy.Policy]{Result: result, Definition: p})
}

// deletePolicy removes a policy; its last definition stays in change_log.
// An optional ?source= names the source recorded there.
func (s *Server) deletePolicy(w http.ResponseWriter, r *http.Request) {
	a, err := actor(r, r.URL.Query().Get("source"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if err = s.store.DeletePolicy(r.Context(), a, r.PathValue("name")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// policyHistory is GET /api/policies/{name}/history: every change to the
// policy of that name, newest first, including before a delete and restore
// (so it also answers for a deleted policy).
func (s *Server) policyHistory(w http.ResponseWriter, r *http.Request) {
	h, err := s.store.PolicyHistory(r.Context(), r.PathValue("name"), queryInt(r, "limit", 100))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, h)
}

// ComplianceReport is the body of GET /api/compliance.
type ComplianceReport struct {
	EvaluatedAt time.Time            `json:"evaluated_at"`
	Policies    []store.PolicyResult `json:"policies"`
}

// compliance is GET /api/compliance[?policy=NAME[,NAME]...]: every policy
// (or the named ones, repeatable or comma-separated) evaluated now over the
// CIs it covers, with the failing CIs and what each one fails.
func (s *Server) compliance(w http.ResponseWriter, r *http.Request) {
	var names []string
	for _, v := range r.URL.Query()["policy"] {
		for n := range strings.SplitSeq(v, ",") {
			if n = strings.TrimSpace(n); n != "" {
				names = append(names, n)
			}
		}
	}
	now := time.Now().UTC()
	res, err := s.store.Compliance(r.Context(), names, now)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ComplianceReport{EvaluatedAt: now, Policies: res})
}

// PolicyPreview is the body of POST /api/compliance/preview.
type PolicyPreview struct {
	EvaluatedAt time.Time          `json:"evaluated_at"`
	Result      store.PolicyResult `json:"result"`
}

// previewPolicy is POST /api/compliance/preview: a policy definition (as
// PUT /api/policies/{name} takes it, name optional) checked and evaluated
// now without being stored, so an editor can show what it would find. A
// definition PUT would refuse is a 422 with the same details. It writes
// nothing but needs the write scope, like every POST.
func (s *Server) previewPolicy(w http.ResponseWriter, r *http.Request) {
	var p policy.Policy
	if !decode(w, r, &p) {
		return
	}
	now := time.Now().UTC()
	res, err := s.store.PreviewPolicy(r.Context(), p, now)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, PolicyPreview{EvaluatedAt: now, Result: res})
}

// CIComplianceReport is the body of GET /api/cis/{id}/compliance.
type CIComplianceReport struct {
	EvaluatedAt time.Time            `json:"evaluated_at"`
	Policies    []store.CICompliance `json:"policies"`
}

// ciCompliance is GET /api/cis/{id}/compliance: the policies that cover the
// CI and whether it meets each.
func (s *Server) ciCompliance(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	now := time.Now().UTC()
	res, err := s.store.CICompliance(r.Context(), id, now)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, CIComplianceReport{EvaluatedAt: now, Policies: res})
}

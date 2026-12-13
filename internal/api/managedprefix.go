// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"fmt"
	"net/http"

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// ManagedPrefixRequest is the body of PUT /api/managed-prefixes/{source}:
// the source's whole set of prefixes for one scope.
type ManagedPrefixRequest struct {
	Scope    map[string]string     `json:"scope"`
	Prefixes []store.ManagedPrefix `json:"prefixes"`
}

// putManagedPrefixes replaces a source's prefixes in a scope (an Azure
// subscription's VNets and subnets). They are read-only to everyone else.
func (s *Server) putManagedPrefixes(w http.ResponseWriter, r *http.Request) {
	src, probs := checkSource(r)
	for k := range r.URL.Query() {
		probs = append(probs, fmt.Sprintf("unknown parameter %s", k))
	}
	var req ManagedPrefixRequest
	if !decode(w, r, &req) {
		return
	}
	if len(req.Scope) == 0 {
		probs = append(probs, `scope: required, for example {"subscription": "<id>"}`)
	}
	for k, v := range req.Scope {
		if k == "" || v == "" {
			probs = append(probs, "scope: keys and values must not be empty")
			break
		}
	}
	if req.Prefixes == nil {
		probs = append(probs, "prefixes: give the full set ([] for none)")
	}
	if len(probs) > 0 {
		s.fail(w, schema.Problems(probs))
		return
	}
	a, err := actor(r, src)
	if err != nil {
		s.fail(w, err)
		return
	}
	res, err := s.store.ApplyManagedPrefixes(r.Context(), a, src, req.Scope, req.Prefixes)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

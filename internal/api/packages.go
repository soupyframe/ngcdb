// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// packageParams are the query parameters of GET /api/packages.
var packageParams = []string{"name", "name_prefix", "version", "version_lt", "version_le",
	"version_gt", "version_ge", "type", "status", "limit"}

// listPackages is GET /api/packages: which CIs have a package, optionally
// in a version range, for example ?name=openssl&version_lt=3.0.15. Versions
// compare the way rpm and dpkg do (internal/pkgver). An unknown parameter
// is an error, so a typo such as version_lte doesn't silently match all.
func (s *Server) listPackages(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var unknown []string
	for k := range q {
		if !slices.Contains(packageParams, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		s.fail(w, schema.Problems{fmt.Sprintf("unknown parameter(s) %s; known: %s",
			strings.Join(unknown, ", "), strings.Join(packageParams, ", "))})
		return
	}
	var statuses []string
	for _, v := range q["status"] {
		for st := range strings.SplitSeq(v, ",") {
			if st != "" {
				statuses = append(statuses, st)
			}
		}
	}
	installs, err := s.store.FindPackages(r.Context(), store.PackageQuery{
		Name: q.Get("name"), NamePrefix: q.Get("name_prefix"), Version: q.Get("version"),
		VersionLT: q.Get("version_lt"), VersionLE: q.Get("version_le"),
		VersionGT: q.Get("version_gt"), VersionGE: q.Get("version_ge"),
		Type: q.Get("type"), Statuses: statuses, Limit: queryInt(r, "limit", 0),
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, installs)
}

// listPackageNames is GET /api/package-names?q=TEXT[&type=T[,T]][&limit=N]:
// the package names containing TEXT (ignoring case, at least two
// characters) installed on non-retired CIs, each with how many CIs have
// it, most first; one equal to TEXT comes first. The policy editor
// suggests names from it and warns when no CI has the name typed.
func (s *Server) listPackageNames(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for k := range q {
		if k != "q" && k != "type" && k != "limit" {
			s.fail(w, schema.Problems{fmt.Sprintf("unknown parameter %s; known: q, type, limit", k)})
			return
		}
	}
	text := strings.TrimSpace(q.Get("q"))
	if len([]rune(text)) < 2 {
		s.fail(w, schema.Problems{"q needs at least two characters"})
		return
	}
	var types []string
	for _, v := range q["type"] {
		for t := range strings.SplitSeq(v, ",") {
			if t = strings.TrimSpace(t); t != "" {
				types = append(types, t)
			}
		}
	}
	names, err := s.store.PackageNames(r.Context(), text, types, queryInt(r, "limit", 0))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, names)
}

// ciPackages is GET /api/cis/{id}/packages.
func (s *Server) ciPackages(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	pkgs, err := s.store.CIPackages(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pkgs)
}

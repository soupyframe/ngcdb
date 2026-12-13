// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/soupyframe/ngcdb/internal/config"
)

// An instance config context scopes one CI by UUID, which only means
// something in one database. Context files name the CI by type and name
// instead (scope_ci); ciRefs turns that into the UUID the server stores, and
// back again for export and diff.

// ciRefs resolves CI references through the API, caching what it looks up.
type ciRefs struct {
	c    *client
	ids  map[config.CIRef]string
	refs map[string]*config.CIRef
}

func newCIRefs(c *client) *ciRefs {
	return &ciRefs{c: c, ids: map[config.CIRef]string{}, refs: map[string]*config.CIRef{}}
}

// ciSummary is the part of a CI the resolver reads.
type ciSummary struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// errRef is an unresolvable reference (no CI, or several), as opposed to a
// failed request.
var errRef = errors.New("cannot resolve scope_ci")

// id returns the UUID of the one CI of ref's type and name that is not
// retired. Retired CIs are skipped so a replacement can take over a name.
func (r *ciRefs) id(ref config.CIRef) (string, error) {
	if id, ok := r.ids[ref]; ok {
		return id, nil
	}
	var cis []ciSummary
	q := url.Values{"type": {ref.Type}, "name": {ref.Name}}
	if err := r.c.do(http.MethodGet, "/api/v1/cis?"+q.Encode(), nil, &cis); err != nil {
		return "", err
	}
	var ids []string
	for _, ci := range cis {
		if ci.Status != "retired" {
			ids = append(ids, ci.ID)
		}
	}
	switch len(ids) {
	case 0:
		return "", fmt.Errorf("%w: no %s CI named %q (that is not retired)", errRef, ref.Type, ref.Name)
	case 1:
		r.ids[ref] = ids[0]
		return ids[0], nil
	default:
		return "", fmt.Errorf("%w: %d %s CIs are named %q (%s); use scope_value with the CI's id",
			errRef, len(ids), ref.Type, ref.Name, strings.Join(ids, ", "))
	}
}

// ref names the CI with this id by type and name, or returns nil when that
// name would not resolve back to it (another live CI has the same name, or
// this one is retired).
func (r *ciRefs) ref(id string) (*config.CIRef, error) {
	if ref, ok := r.refs[id]; ok {
		return ref, nil
	}
	var ci ciSummary
	if err := r.c.do(http.MethodGet, "/api/v1/cis/"+url.PathEscape(id), nil, &ci); err != nil {
		return nil, err
	}
	ref := &config.CIRef{Type: ci.Type, Name: ci.Name}
	got, err := r.id(*ref)
	switch {
	case errors.Is(err, errRef) || (err == nil && got != id):
		ref = nil
	case err != nil:
		return nil, err
	}
	r.refs[id] = ref
	return ref, nil
}

// resolve returns cc with scope_ci replaced by the CI's id, ready to send.
func (r *ciRefs) resolve(cc config.Context) (config.Context, error) {
	if cc.ScopeCI == nil {
		return cc, nil
	}
	id, err := r.id(*cc.ScopeCI)
	if err != nil {
		return cc, err
	}
	cc.ScopeValue, cc.ScopeCI = id, nil
	return cc, nil
}

// named returns cc as a file would hold it: an instance context names its
// CI by type and name when that is unambiguous, and keeps the id otherwise.
func (r *ciRefs) named(cc config.Context) (config.Context, error) {
	cc.ScopeKind = config.CanonicalScopeKind(cc.ScopeKind)
	if cc.ScopeKind != config.ScopeInstance || cc.ScopeValue == "" {
		return cc, nil
	}
	ref, err := r.ref(strings.ToLower(cc.ScopeValue))
	if err != nil || ref == nil {
		return cc, err
	}
	cc.ScopeValue, cc.ScopeCI = "", ref
	return cc, nil
}

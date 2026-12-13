// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Merge rules
//
// Rendering a CI applies layers in this order, each one on top of the last:
//
//  1. every matching context, ordered by scope kind (global, environment,
//     site, role, attribute, tag, ci), then by weight (lowest first, so within one scope
//     the highest weight wins), then by name;
//  2. the CI's own intended attributes (each effective value, labelled with
//     its source).
//
// Applying a layer merges it key by key:
//
//   - object onto object: merged recursively, key by key, with these rules;
//   - anything else (a list, a scalar, null, or an object onto a non-object):
//     the new value replaces the old one whole. Lists are never concatenated.
//
// null is a value like any other: a later layer can set a variable to null,
// but cannot remove it.
//
// Provenance records, for every leaf of the result, the layer that set it.
// Leaves are addressed by JSON Pointer (RFC 6901), for example
// "/ntp/servers"; an empty object is itself a leaf. Labels are
// "context:<name>" and "intended:<source>".

// Attr is one effective attribute value and the source that wrote it.
type Attr struct {
	Value  json.RawMessage
	Source string
}

// Target is what scopes are matched against and what is rendered.
type Target struct {
	ID   string
	Tags []string
	// Match holds the attribute values that environment, site and role
	// scopes are compared with (the caller chooses intended over observed).
	// A string matches by equality, an array of strings if it contains the
	// scope value; numbers and booleans compare by their JSON text.
	Match map[string]json.RawMessage
	// Intended attributes are applied after every context.
	Intended map[string]Attr
}

// Applied names a context that matched, in merge order.
type Applied struct {
	Name       string `json:"name"`
	ScopeKind  string `json:"scope_kind"`
	ScopeKey   string `json:"scope_key,omitempty"`
	ScopeValue string `json:"scope_value,omitempty"`
	Weight     int    `json:"weight"`
}

// Result is a rendered configuration.
type Result struct {
	Vars       map[string]any    `json:"vars"`
	Provenance map[string]string `json:"provenance,omitempty"`
	Contexts   []Applied         `json:"contexts"`
}

type prepared struct {
	ctx  Context
	data map[string]any
}

// Set is a group of contexts prepared for rendering many CIs: data is
// decoded once and contexts are indexed by scope. Safe for concurrent use.
type Set struct {
	all    []*prepared      // merge order
	global []int            // indexes into all
	index  map[string][]int // scopeIndexKey → indexes
	// attrKeys are the attributes that attribute-scoped contexts name.
	attrKeys []string
}

// scopeIndexKey is how Set indexes a scope; key is only set for an
// attribute scope.
func scopeIndexKey(kind, key, value string) string {
	return kind + "\x00" + key + "\x00" + value
}

// NewSet prepares contexts for rendering.
func NewSet(contexts []Context) (*Set, error) {
	s := &Set{index: map[string][]int{}}
	for _, c := range contexts {
		data, err := decode(c.Data)
		if err != nil {
			return nil, fmt.Errorf("config context %q: %w", c.Name, err)
		}
		m, ok := data.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("config context %q: data must be a JSON object", c.Name)
		}
		s.all = append(s.all, &prepared{ctx: c, data: m})
	}
	slices.SortStableFunc(s.all, func(a, b *prepared) int { return less(&a.ctx, &b.ctx) })
	for i, p := range s.all {
		if p.ctx.ScopeKind == ScopeGlobal {
			s.global = append(s.global, i)
			continue
		}
		v := p.ctx.ScopeValue
		if p.ctx.ScopeKind == ScopeInstance {
			v = strings.ToLower(v)
		}
		if p.ctx.ScopeKind == ScopeAttribute && !slices.Contains(s.attrKeys, p.ctx.ScopeKey) {
			s.attrKeys = append(s.attrKeys, p.ctx.ScopeKey)
		}
		k := scopeIndexKey(p.ctx.ScopeKind, p.ctx.ScopeKey, v)
		s.index[k] = append(s.index[k], i)
	}
	return s, nil
}

// Matching returns the contexts that apply to t, in merge order.
func (s *Set) Matching(t Target) []Context {
	idx := s.matching(t)
	out := make([]Context, len(idx))
	for i, j := range idx {
		out[i] = s.all[j].ctx
	}
	return out
}

func (s *Set) matching(t Target) []int {
	idx := slices.Clone(s.global)
	add := func(kind, key, value string) {
		idx = append(idx, s.index[scopeIndexKey(kind, key, value)]...)
	}
	for _, kind := range ScopeKinds {
		if !AttributeScope(kind) {
			continue
		}
		for _, v := range matchValues(t.Match[kind]) {
			add(kind, "", v)
		}
	}
	for _, key := range s.attrKeys {
		for _, v := range matchValues(t.Match[key]) {
			add(ScopeAttribute, key, v)
		}
	}
	for _, tag := range t.Tags {
		add(ScopeTag, "", tag)
	}
	if t.ID != "" {
		add(ScopeInstance, "", strings.ToLower(t.ID))
	}
	// Deduplicate (a list attribute may repeat a value) and restore order.
	slices.Sort(idx)
	return slices.Compact(idx)
}

// matchValues turns an attribute value into the strings a scope value is
// compared with.
func matchValues(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	v, err := decode(raw)
	if err != nil {
		return nil
	}
	var out []string
	add := func(e any) {
		switch x := e.(type) {
		case string:
			out = append(out, x)
		case json.Number:
			out = append(out, x.String())
		case bool:
			out = append(out, fmt.Sprint(x))
		}
	}
	if arr, ok := v.([]any); ok {
		for _, e := range arr {
			add(e)
		}
	} else {
		add(v)
	}
	return out
}

// Render merges the contexts matching t, then t's intended attributes.
// Provenance is recorded only if withProvenance is set (it costs a map entry
// per leaf, which the full inventory does not need).
func (s *Set) Render(t Target, withProvenance bool) Result {
	m := merger{vars: map[string]any{}}
	if withProvenance {
		m.prov = map[string]string{}
	}
	res := Result{Contexts: []Applied{}}
	for _, i := range s.matching(t) {
		p := s.all[i]
		m.merge(m.vars, p.data, "", p.ctx.Label())
		res.Contexts = append(res.Contexts, Applied{
			Name: p.ctx.Name, ScopeKind: p.ctx.ScopeKind, ScopeKey: p.ctx.ScopeKey, ScopeValue: p.ctx.ScopeValue, Weight: p.ctx.Weight,
		})
	}
	for _, k := range sortedKeys(t.Intended) {
		a := t.Intended[k]
		v, err := decode(a.Value)
		if err != nil {
			continue // stored values are valid JSON; skip rather than fail the render
		}
		m.merge(m.vars, map[string]any{k: v}, "", "intended:"+a.Source)
	}
	res.Vars = m.vars
	res.Provenance = m.prov
	return res
}

// Merge applies src onto dst with the merge rules above and returns dst
// (a new map if dst is nil). src is not modified or aliased by objects in dst.
func Merge(dst, src map[string]any) map[string]any {
	if dst == nil {
		dst = map[string]any{}
	}
	(&merger{}).merge(dst, src, "", "")
	return dst
}

type merger struct {
	vars map[string]any
	prov map[string]string // nil: provenance off
}

func (m *merger) merge(dst, src map[string]any, prefix, label string) {
	for k, sv := range src {
		path := prefix + "/" + escapePointer(k)
		old, exists := dst[k]
		srcMap, srcIsMap := sv.(map[string]any)
		if dstMap, ok := old.(map[string]any); ok && srcIsMap {
			if len(dstMap) == 0 && len(srcMap) > 0 {
				m.forget(path, old)
			}
			m.merge(dstMap, srcMap, path, label)
			continue
		}
		if exists {
			m.forget(path, old)
		}
		if srcIsMap {
			// Copy objects so later layers never write into a context's data.
			fresh := make(map[string]any, len(srcMap))
			dst[k] = fresh
			if len(srcMap) == 0 {
				m.record(path, label)
			}
			m.merge(fresh, srcMap, path, label)
			continue
		}
		dst[k] = sv
		m.record(path, label)
	}
}

func (m *merger) record(path, label string) {
	if m.prov != nil {
		m.prov[path] = label
	}
}

// forget drops the provenance of a value being replaced, and of its leaves.
func (m *merger) forget(path string, old any) {
	if m.prov == nil {
		return
	}
	delete(m.prov, path)
	if om, ok := old.(map[string]any); ok {
		for k, v := range om {
			m.forget(path+"/"+escapePointer(k), v)
		}
	}
}

func escapePointer(s string) string {
	if !strings.ContainsAny(s, "~/") {
		return s
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

// decode parses JSON keeping numbers exact (json.Number).
func decode(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

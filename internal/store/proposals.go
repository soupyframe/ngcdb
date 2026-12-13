// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// Placement proposals: the services a host's agent reports that
// no component claims, offered to a person as a new component or as one
// more host of an existing one. Computed on request, never stored, from
// schema data only: a type that sets x-ngcdb-placed-via (application,
// deployed_on) is proposed from the hosts that relationship allows, through
// its name keys (x-ngcdb-name-keys) that the host type has as an observed
// list of objects (services). An entry is claimed on a host when a CI of
// the type known by the entry's name or process (its name, or a name key's
// value) is placed on that host, by any edge of the relationship, either
// kind. Dismissals (queue placement) hide a proposal by its key, or one
// host of it by the host's key.

// PlacementProposal is one unclaimed service, by name, on every host that
// reports it.
type PlacementProposal struct {
	// Key is "<type>/<name in lower case>", the dismissal key of the whole
	// proposal; each host has its own.
	Key          string         `json:"key"`
	Type         string         `json:"type"`         // the type to create (application)
	Relationship string         `json:"relationship"` // that places it (deployed_on)
	List         string         `json:"list"`         // the hosts' attribute it is from (services)
	Name         string         `json:"name"`
	DisplayName  string         `json:"display_name,omitempty"`
	Process      string         `json:"process,omitempty"`
	Hosts        []ProposalHost `json:"hosts"`
	// Components are CIs of Type known by the name or the process but not
	// placed on these hosts: the hosts may be more of one of them.
	Components []ProposalComponent `json:"components"`
}

// ProposalComponent is a component a proposal's hosts may be more of, with
// its environment (intended, else observed), so that components of the
// same name in different environments can be told apart and offered the
// hosts of their own.
type ProposalComponent struct {
	CIRef
	Environment json.RawMessage `json:"environment,omitempty"`
}

// ProposalHost is one host reporting a proposal's service.
type ProposalHost struct {
	CIRef
	Key         string          `json:"key"` // the proposal's key + "@" + the host's id
	Environment json.RawMessage `json:"environment,omitempty"`
	Entry       json.RawMessage `json:"entry"` // the list entry as the host reports it
}

// Proposals is the answer of GET /api/proposals.
type Proposals struct {
	Proposals []PlacementProposal `json:"proposals"`
	Dismissed int                 `json:"dismissed"` // proposals and hosts left out as dismissed
}

// placedType is one type proposals are made for, with what it is
// proposed from.
type placedType struct {
	ct        schema.CIType
	rel       schema.RelationshipType
	nameKeys  []string            // other than name
	hostLists map[string][]string // host type -> its list keys
}

// placedTypes finds the types with x-ngcdb-placed-via and the host lists
// they are proposed from.
func placedTypes(types []schema.CIType, rels []schema.RelationshipType) []placedType {
	byName := map[string]schema.CIType{}
	for _, t := range types {
		byName[t.Name] = t
	}
	var out []placedType
	for _, ct := range types {
		via := schema.PlacedVia(ct.AttributeSchema)
		i := slices.IndexFunc(rels, func(r schema.RelationshipType) bool { return r.Name == via })
		if via == "" || i < 0 {
			continue
		}
		pt := placedType{ct: ct, rel: rels[i], hostLists: map[string][]string{}}
		for _, k := range schema.NameKeys(ct.AttributeSchema) {
			if k != "name" {
				pt.nameKeys = append(pt.nameKeys, k)
			}
		}
		for _, ht := range pt.rel.ToTypes {
			h, ok := byName[ht]
			if !ok {
				continue
			}
			for _, k := range pt.nameKeys {
				if objectList(h.AttributeSchema, k) {
					pt.hostLists[ht] = append(pt.hostLists[ht], k)
				}
			}
		}
		if len(pt.hostLists) > 0 {
			out = append(out, pt)
		}
	}
	return out
}

// objectList reports whether a schema's property key is an array of objects.
func objectList(attributeSchema json.RawMessage, key string) bool {
	var s struct {
		Properties map[string]struct {
			Type  any `json:"type"`
			Items struct {
				Type any `json:"type"`
			} `json:"items"`
		} `json:"properties"`
	}
	if json.Unmarshal(attributeSchema, &s) != nil {
		return false
	}
	p, ok := s.Properties[key]
	return ok && p.Type == "array" && p.Items.Type == "object"
}

// hostList is one host's reported list.
type hostList struct {
	host    CIRef
	env     json.RawMessage
	list    string
	entries []json.RawMessage
}

// component is a CI of a placed type: the names it is known by (lower
// case) and the hosts it is placed on.
type component struct {
	ref    CIRef
	env    json.RawMessage
	known  map[string]bool
	placed map[string]bool
}

type listEntry struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Process     string `json:"process"`
}

// buildProposals groups the unclaimed entries of hosts by name; see
// PlacementProposal.
func buildProposals(pt placedType, hosts []hostList, comps []component, dismissed map[string]bool) ([]PlacementProposal, int) {
	prefix := pt.ct.Name + "/"
	var patterns []string
	for k := range dismissed {
		if p, ok := strings.CutPrefix(k, prefix); ok && IsDismissPattern(p) {
			patterns = append(patterns, p)
		}
	}
	byPattern := func(e listEntry) bool {
		for _, p := range patterns {
			if GlobMatch(p, strings.ToLower(e.Name)) || (e.DisplayName != "" && GlobMatch(p, strings.ToLower(e.DisplayName))) {
				return true
			}
		}
		return false
	}
	byKey := map[string]*PlacementProposal{}
	hidden := 0
	for _, h := range hosts {
		seen := map[string]bool{}
		for _, raw := range h.entries {
			var e listEntry
			if json.Unmarshal(raw, &e) != nil || strings.TrimSpace(e.Name) == "" {
				continue
			}
			names := []string{strings.ToLower(e.Name)}
			if e.Process != "" {
				names = append(names, strings.ToLower(e.Process))
			}
			key := pt.ct.Name + "/" + names[0]
			if seen[key] {
				continue
			}
			seen[key] = true
			var cands []ProposalComponent
			claimed := false
			for _, c := range comps {
				if !slices.ContainsFunc(names, func(n string) bool { return c.known[n] }) {
					continue
				}
				if c.placed[h.host.ID] {
					claimed = true
					break
				}
				cands = append(cands, ProposalComponent{CIRef: c.ref, Environment: c.env})
			}
			if claimed {
				continue
			}
			hostKey := key + "@" + h.host.ID
			if dismissed[key] || dismissed[hostKey] || byPattern(e) {
				hidden++
				continue
			}
			p := byKey[key]
			if p == nil {
				p = &PlacementProposal{Key: key, Type: pt.ct.Name, Relationship: pt.rel.Name, List: h.list,
					Name: e.Name, DisplayName: e.DisplayName, Process: e.Process, Components: []ProposalComponent{}}
				byKey[key] = p
			}
			if p.DisplayName == "" {
				p.DisplayName = e.DisplayName
			}
			if p.Process == "" {
				p.Process = e.Process
			}
			p.Hosts = append(p.Hosts, ProposalHost{CIRef: h.host, Key: hostKey, Environment: h.env, Entry: raw})
			for _, c := range cands {
				if !slices.ContainsFunc(p.Components, func(x ProposalComponent) bool { return x.ID == c.ID }) {
					p.Components = append(p.Components, c)
				}
			}
		}
	}
	out := make([]PlacementProposal, 0, len(byKey))
	for _, p := range byKey {
		slices.SortFunc(p.Hosts, func(a, b ProposalHost) int {
			return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.ID, b.ID))
		})
		slices.SortFunc(p.Components, func(a, b ProposalComponent) int {
			return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
				strings.Compare(string(a.Environment), string(b.Environment)), strings.Compare(a.ID, b.ID))
		})
		out = append(out, *p)
	}
	slices.SortFunc(out, func(a, b PlacementProposal) int {
		return cmp.Or(len(b.Hosts)-len(a.Hosts), strings.Compare(a.Key, b.Key))
	})
	return out, hidden
}

// PlacementProposals computes the proposals of every placed type, in one
// repeatable-read snapshot. With host set, only that host's.
func (s *Store) PlacementProposals(ctx context.Context, host string) (Proposals, error) {
	out := Proposals{Proposals: []PlacementProposal{}}
	if host != "" && !uuidRE.MatchString(host) {
		return out, ErrNotFound
	}
	err := s.readSnapshot(ctx, func(tx *Store) error {
		types, err := tx.ListCITypes(ctx)
		if err != nil {
			return err
		}
		rels, err := tx.ListRelationshipTypes(ctx)
		if err != nil {
			return err
		}
		pts := placedTypes(types, rels)
		if len(pts) == 0 {
			return nil
		}
		ds, err := tx.ListDismissals(ctx, QueuePlacement)
		if err != nil {
			return err
		}
		dismissed := map[string]bool{}
		for _, d := range ds {
			dismissed[d.Key] = true
		}
		for _, pt := range pts {
			hosts, err := tx.hostLists(ctx, pt, host)
			if err != nil {
				return err
			}
			if len(hosts) == 0 {
				continue
			}
			comps, err := tx.components(ctx, pt)
			if err != nil {
				return err
			}
			ps, hidden := buildProposals(pt, hosts, comps, dismissed)
			out.Proposals = append(out.Proposals, ps...)
			out.Dismissed += hidden
		}
		return nil
	})
	return out, err
}

// hostLists loads the observed lists of the hosts a placed type is
// proposed from (not retired or stale), with their environment.
func (s *Store) hostLists(ctx context.Context, pt placedType, host string) ([]hostList, error) {
	var types, keys []string
	for t, ks := range pt.hostLists {
		for _, k := range ks {
			types, keys = append(types, t), append(keys, k)
		}
	}
	var hostID *string
	if host != "" {
		hostID = &host
	}
	rows, err := s.db.Query(ctx,
		`SELECT c.id::text, c.type, c.name, c.status, v.key, v.value,
		        (SELECT e.value FROM ci_attribute_value e WHERE e.ci_id = c.id AND e.key = 'environment'
		          ORDER BY e.kind = 'intended' DESC, e.updated_at DESC LIMIT 1)
		   FROM ci c JOIN ci_attribute_value v ON v.ci_id = c.id
		   JOIN unnest($1::text[], $2::text[]) AS l(type, key) ON l.type = c.type AND l.key = v.key
		  WHERE v.kind = 'observed' AND c.status NOT IN ('retired', 'stale')
		    AND ($3::uuid IS NULL OR c.id = $3::uuid)
		  ORDER BY c.id, v.key, v.updated_at DESC`, types, keys, hostID)
	if err != nil {
		return nil, err
	}
	type row struct {
		ref        CIRef
		key        string
		value, env []byte
	}
	rs, err := collect(rows, func(r pgx.Row) (row, error) {
		var x row
		return x, r.Scan(&x.ref.ID, &x.ref.Type, &x.ref.Name, &x.ref.Status, &x.key, &x.value, &x.env)
	})
	if err != nil {
		return nil, err
	}
	var out []hostList
	for _, x := range rs {
		var entries []json.RawMessage
		if json.Unmarshal(x.value, &entries) != nil {
			continue
		}
		// Several sources may report a list: the newest comes first, and
		// later ones add only entries it lacks (buildProposals keeps the
		// first of a name).
		if n := len(out); n > 0 && out[n-1].host.ID == x.ref.ID && out[n-1].list == x.key {
			out[n-1].entries = append(out[n-1].entries, entries...)
			continue
		}
		out = append(out, hostList{host: x.ref, env: x.env, list: x.key, entries: entries})
	}
	return out, nil
}

// components loads the non-retired CIs of a placed type, their
// environment, the names they are known by and the hosts they are placed
// on.
func (s *Store) components(ctx context.Context, pt placedType) ([]component, error) {
	rows, err := s.db.Query(ctx,
		`SELECT c.id::text, c.type, c.name, c.status,
		        coalesce((SELECT array_agg(DISTINCT lower(n)) FROM ci_attribute_value v,
		                    LATERAL (SELECT v.value #>> '{}' AS n WHERE jsonb_typeof(v.value) = 'string'
		                             UNION ALL
		                             SELECT e #>> '{}' FROM jsonb_array_elements(CASE jsonb_typeof(v.value) WHEN 'array' THEN v.value ELSE '[]' END) e
		                              WHERE jsonb_typeof(e) = 'string') names
		                   WHERE v.ci_id = c.id AND v.key = ANY ($2::text[])), '{}'),
		        coalesce((SELECT array_agg(DISTINCT r.to_ci::text) FROM relationship r
		                   WHERE r.from_ci = c.id AND r.type = $3), '{}'),
		        (SELECT e.value FROM ci_attribute_value e WHERE e.ci_id = c.id AND e.key = 'environment'
		          ORDER BY e.kind = 'intended' DESC, e.updated_at DESC LIMIT 1)
		   FROM ci c WHERE c.type = $1 AND c.status <> 'retired'`, pt.ct.Name, pt.nameKeys, pt.rel.Name)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(r pgx.Row) (component, error) {
		var c component
		var known, placed []string
		if err := r.Scan(&c.ref.ID, &c.ref.Type, &c.ref.Name, &c.ref.Status, &known, &placed, &c.env); err != nil {
			return c, err
		}
		c.known = map[string]bool{strings.ToLower(c.ref.Name): true}
		for _, n := range known {
			c.known[n] = true
		}
		c.placed = map[string]bool{}
		for _, h := range placed {
			c.placed[h] = true
		}
		return c, nil
	})
}

// IsDismissPattern reports whether a placement dismissal's name part is a
// pattern ("googleupdater*", "microsoft defender*"): it holds a `*`, which
// matches any run of characters. A pattern hides every entry whose name
// or display name it matches, ignoring case, on every host.
func IsDismissPattern(name string) bool { return strings.Contains(name, "*") }

// GlobMatch reports whether s matches pattern, where `*` matches any run
// of characters (none included) and every other character itself.
func GlobMatch(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(s, p)
		if i < 0 {
			return false
		}
		s = s[i+len(p):]
	}
	return strings.HasSuffix(s, last)
}

// checkPlacementKey checks a placement dismissal's key: "<type>/<name>",
// "<type>/<name>@<host id>", or "<type>/<pattern>" with at least three
// characters other than `*` (a pattern is never per host, and `*` alone
// would hide everything).
func checkPlacementKey(key string) []string {
	typ, name, ok := strings.Cut(key, "/")
	if !ok || !schema.NamePattern.MatchString(typ) || name == "" {
		return []string{"key must be <type>/<service name>, with @<host id> for one host or * for a pattern"}
	}
	if !IsDismissPattern(name) {
		return nil
	}
	if strings.Contains(name, "@") {
		return []string{"a pattern applies to every host: no @<host id>"}
	}
	if len(strings.ReplaceAll(name, "*", "")) < 3 {
		return []string{"a pattern needs at least three characters besides *"}
	}
	return nil
}

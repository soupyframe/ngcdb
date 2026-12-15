// SPDX-License-Identifier: AGPL-3.0-only

package reconcile

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"strings"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// addressResolver finds edge targets given by address: the CIs
// that use the address, then the CI of the target type linked to one of
// them by the type's x-ngcdb-address-via relationship. The address lookup
// is done once per request for every address in it.
type addressResolver struct {
	users  map[netip.Addr][]store.IPUser
	linked map[string][]store.CI // by target type, relationship and address

	// Types read so far: an item may have thousands of edges of one type.
	ciTypes  map[string]schema.CIType
	relTypes map[string]schema.RelationshipType
}

// ciType and relType are the store's GetCIType and GetRelationshipType,
// asked once per type and request.
func (r *addressResolver) ciType(ctx context.Context, tx *store.Store, name string) (schema.CIType, error) {
	if ct, ok := r.ciTypes[name]; ok {
		return ct, nil
	}
	ct, err := tx.GetCIType(ctx, name)
	if err == nil {
		if r.ciTypes == nil {
			r.ciTypes = map[string]schema.CIType{}
		}
		r.ciTypes[name] = ct
	}
	return ct, err
}

func (r *addressResolver) relType(ctx context.Context, tx *store.Store, name string) (schema.RelationshipType, error) {
	if rt, ok := r.relTypes[name]; ok {
		return rt, nil
	}
	rt, err := tx.GetRelationshipType(ctx, name)
	if err == nil {
		if r.relTypes == nil {
			r.relTypes = map[string]schema.RelationshipType{}
		}
		r.relTypes[name] = rt
	}
	return rt, err
}

func linkedKey(ciType, via string, addr netip.Addr) string {
	return ciType + "\x00" + via + "\x00" + addr.String()
}

// prefetch looks up together what resolve would look up address by address:
// the CIs linked to the users of each address an item's edges name. An edge
// that is wrong is left for resolve to report.
func (r *addressResolver) prefetch(ctx context.Context, tx *store.Store, edges []ingest.Edge) error {
	missing := map[string][]netip.Addr{} // by CI type
	for _, e := range edges {
		if e.To.Type == "" || e.To.Address == "" {
			continue
		}
		if addr, err := netip.ParseAddr(e.To.Address); err == nil && len(r.users[addr.Unmap()]) > 0 {
			missing[e.To.Type] = append(missing[e.To.Type], addr.Unmap())
		}
	}
	for _, name := range slices.Sorted(maps.Keys(missing)) {
		ct, err := r.ciType(ctx, tx, name)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		via := schema.AddressVia(ct.AttributeSchema)
		if via == "" {
			continue
		}
		var ids []string
		for _, addr := range missing[name] {
			if _, ok := r.linked[linkedKey(name, via, addr)]; !ok {
				for _, u := range r.users[addr] {
					ids = append(ids, u.ID)
				}
			}
		}
		byUser, err := tx.LinkedFrom(ctx, name, via, ids)
		if err != nil {
			return err
		}
		for _, addr := range missing[name] {
			key := linkedKey(name, via, addr)
			if _, ok := r.linked[key]; !ok {
				r.linked[key] = usersLinked(byUser, r.users[addr])
			}
		}
	}
	return nil
}

// usersLinked merges the CIs linked to each of users, each once.
func usersLinked(byUser map[string][]store.CI, users []store.IPUser) []store.CI {
	out := []store.CI{}
	for _, u := range users {
		for _, c := range byUser[u.ID] {
			if !slices.ContainsFunc(out, func(o store.CI) bool { return o.ID == c.ID }) {
				out = append(out, c)
			}
		}
	}
	slices.SortFunc(out, func(a, b store.CI) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	})
	return out
}

// newAddressResolver looks up every address the request's edges name.
// Unparseable addresses are skipped here and reported per edge.
func newAddressResolver(ctx context.Context, tx *store.Store, items []ingest.Item) (*addressResolver, error) {
	var addrs []netip.Addr
	for _, it := range items {
		for _, e := range it.Relationships {
			if a, err := netip.ParseAddr(e.To.Address); err == nil {
				addrs = append(addrs, a)
			}
		}
	}
	r := &addressResolver{users: map[netip.Addr][]store.IPUser{}, linked: map[string][]store.CI{}}
	if len(addrs) == 0 {
		return r, nil
	}
	var err error
	r.users, err = tx.AddressUsers(ctx, addrs)
	return r, err
}

// resolve returns the target CI of an edge given by address, or why there
// is no single one (an unknown dependency, with Index and Edge left for the
// caller). An error is the request's fault (schema.Problems) or the store's.
func (r *addressResolver) resolve(ctx context.Context, tx *store.Store, relType string, to ingest.Ref) (string, *ingest.Unresolved, error) {
	if len(to.Identity) > 0 {
		return "", nil, schema.Problems{"a target has identity or address, not both"}
	}
	if to.Address == "" {
		return "", nil, schema.Problems{"match needs an address"}
	}
	if to.Type == "" {
		return r.resolveUser(ctx, tx, relType, to, nil)
	}
	ct, err := r.ciType(ctx, tx, to.Type)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil, schema.Problems{fmt.Sprintf("unknown CI type %q", to.Type)}
	}
	if err != nil {
		return "", nil, err
	}
	via := schema.AddressVia(ct.AttributeSchema)
	if via == "" {
		return r.resolveUser(ctx, tx, relType, to, []string{ct.Name})
	}
	rt, err := r.relType(ctx, tx, via)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !slices.Contains(rt.FromTypes, ct.Name)) {
		return "", nil, schema.Problems{fmt.Sprintf("CI type %q: %s names %q, which is not a relationship type from %s", to.Type, schema.KeywordAddressVia, via, to.Type)}
	}
	if err != nil {
		return "", nil, err
	}
	if err := checkMatchKeys(ct, to.Match); err != nil {
		return "", nil, err
	}
	addr, err := netip.ParseAddr(to.Address)
	if err != nil || addr.Zone() != "" {
		return "", nil, schema.Problems{fmt.Sprintf("address %q is not an IP address", to.Address)}
	}
	addr = addr.Unmap()

	unresolved := func(reason string, candidates []string) *ingest.Unresolved {
		return &ingest.Unresolved{Relationship: relType, Type: to.Type, Address: addr.String(),
			Match: to.Match, Reason: reason, Candidates: candidates}
	}
	users := r.users[addr]
	if len(users) == 0 {
		return "", unresolved(ingest.UnresolvedNoCI, nil), nil
	}
	key := linkedKey(to.Type, via, addr)
	linked, ok := r.linked[key]
	if !ok {
		ids := make([]string, len(users))
		for i, u := range users {
			ids[i] = u.ID
		}
		byUser, err := tx.LinkedFrom(ctx, to.Type, via, ids)
		if err != nil {
			return "", nil, err
		}
		linked = usersLinked(byUser, users)
		r.linked[key] = linked
	}
	var matched []store.CI
	for _, c := range linked {
		if matches(c, to.Match) {
			matched = append(matched, c)
		}
	}
	switch len(matched) {
	case 1:
		return matched[0].ID, nil, nil
	case 0:
		names := make([]string, len(users))
		for i, u := range users {
			names[i] = u.Type + "/" + u.Name
		}
		return "", unresolved(ingest.UnresolvedNoTarget, names), nil
	default:
		names := make([]string, len(matched))
		for i, c := range matched {
			names[i] = c.Type + "/" + c.Name
		}
		return "", unresolved(ingest.UnresolvedAmbiguous, names), nil
	}
}

// checkMatchKeys refuses match keys the target type has no attribute for,
// which could never match.
func checkMatchKeys(ct schema.CIType, match map[string]json.RawMessage) error {
	if len(match) == 0 {
		return nil
	}
	var top struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	_ = json.Unmarshal(ct.AttributeSchema, &top)
	var bad []string
	for k := range match {
		if _, ok := top.Properties[k]; !ok {
			bad = append(bad, k)
		}
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return schema.Problems{fmt.Sprintf("match: CI type %q has no attribute %s", ct.Name, strings.Join(bad, ", "))}
	}
	return nil
}

// matches reports whether each match value equals the CI's effective value
// for that key (intended if set, else observed), as JSON values.
func matches(c store.CI, match map[string]json.RawMessage) bool {
	for k, want := range match {
		st := c.Attributes[k]
		if st == nil {
			return false
		}
		v := st.Intended
		if v == nil {
			v = st.Observed
		}
		if v == nil || !jsonEqual(v.Value, want) {
			return false
		}
	}
	return true
}

func jsonEqual(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// resolveUser finds the target of an edge by address as the CI that uses
// the address itself (a host by its ip_addresses, a vip by its address):
// of one of types, or, with types nil (the edge names no type), of a type
// the relationship type allows at its to end. Exactly one CI must use the
// address; match is not supported here, since the user is the target.
func (r *addressResolver) resolveUser(ctx context.Context, tx *store.Store, relType string, to ingest.Ref, types []string) (string, *ingest.Unresolved, error) {
	if len(to.Match) > 0 {
		return "", nil, schema.Problems{"match only narrows targets found through x-ngcdb-address-via; this target is the CI that uses the address"}
	}
	if types == nil {
		rt, err := r.relType(ctx, tx, relType)
		if errors.Is(err, store.ErrNotFound) {
			return "", nil, schema.Problems{fmt.Sprintf("unknown relationship type %q", relType)}
		}
		if err != nil {
			return "", nil, err
		}
		types = rt.ToTypes
	}
	addr, err := netip.ParseAddr(to.Address)
	if err != nil || addr.Zone() != "" {
		return "", nil, schema.Problems{fmt.Sprintf("address %q is not an IP address", to.Address)}
	}
	addr = addr.Unmap()
	users := r.users[addr]
	var fit []string
	var names []string
	for _, u := range users {
		names = append(names, u.Type+"/"+u.Name)
		if slices.Contains(types, u.Type) {
			fit = append(fit, u.ID)
		}
	}
	unresolved := func(reason string) *ingest.Unresolved {
		return &ingest.Unresolved{Relationship: relType, Type: to.Type, Address: addr.String(), Reason: reason, Candidates: names}
	}
	switch {
	case len(fit) == 1:
		return fit[0], nil, nil
	case len(users) == 0:
		return "", unresolved(ingest.UnresolvedNoCI), nil
	case len(fit) == 0:
		return "", unresolved(ingest.UnresolvedNoTarget), nil
	default:
		return "", unresolved(ingest.UnresolvedAmbiguous), nil
	}
}

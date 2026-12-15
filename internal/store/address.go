// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"maps"
	"net/netip"
	"slices"

	"github.com/jackc/pgx/v5"
)

// AddressUsers returns, for each address, the CIs (not retired) that use
// it: the CI of its address record, then CIs whose IP attributes hold it
// (any kind and source), as GET /api/resolve finds them. One query serves
// every address, so a request with many edges by address costs about the
// same as one.
func (s *Store) AddressUsers(ctx context.Context, addrs []netip.Addr) (map[netip.Addr][]IPUser, error) {
	want := make([]netip.Addr, len(addrs))
	for i, a := range addrs {
		want[i] = a.Unmap().WithZone("")
	}
	slices.SortFunc(want, netip.Addr.Compare)
	want = slices.Compact(want)
	if len(want) == 0 {
		return map[netip.Addr][]IPUser{}, nil
	}
	texts := make([]string, len(want))
	for i, a := range want {
		texts[i] = a.String()
	}
	users, err := s.attributeIPs(ctx, want, netip.Prefix{})
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx,
		`SELECT host(r.address), ci.id, ci.type, ci.name, ci.status, ci.owner
		   FROM ip_address r JOIN ci ON ci.id = r.ci_id
		  WHERE r.address = ANY ($1::inet[]) AND ci.status <> 'retired'`, texts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var text string
		var u IPUser
		if err := rows.Scan(&text, &u.ID, &u.Type, &u.Name, &u.Status, &u.Owner); err != nil {
			return nil, err
		}
		addr, err := netip.ParseAddr(text)
		if err != nil {
			return nil, err
		}
		addr = addr.Unmap()
		via := IPVia{From: "ip_address"}
		list, found := users[addr], false
		for i := range list {
			if list[i].ID == u.ID {
				list[i].Via = append([]IPVia{via}, list[i].Via...)
				found = true
			}
		}
		if !found {
			u.Via = []IPVia{via}
			list = append([]IPUser{u}, list...)
		}
		users[addr] = list
	}
	return users, rows.Err()
}

// LinkedFrom returns, for each of toIDs, the CIs of ciType (not retired)
// that have a relationship of relType, of either kind, to it, with their
// attributes, by name.
func (s *Store) LinkedFrom(ctx context.Context, ciType, relType string, toIDs []string) (map[string][]CI, error) {
	out := map[string][]CI{}
	if len(toIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx,
		`SELECT DISTINCT r.to_ci::text, r.from_ci::text FROM relationship r
		  WHERE r.type = $1 AND r.to_ci = ANY ($2::uuid[])`, relType, distinct(toIDs))
	if err != nil {
		return nil, err
	}
	links := map[string][]string{} // from → to
	var to, from string
	if _, err := pgx.ForEachRow(rows, []any{&to, &from}, func() error {
		links[from] = append(links[from], to)
		return nil
	}); err != nil {
		return nil, err
	}
	if rows, err = s.db.Query(ctx,
		`SELECT `+ciCols+` FROM ci WHERE id = ANY ($1::uuid[]) AND type = $2 AND status <> 'retired'
		  ORDER BY name, id`, slices.Collect(maps.Keys(links)), ciType); err != nil {
		return nil, err
	}
	cis, err := collect(rows, scanCIRow)
	if err != nil {
		return nil, err
	}
	if err := s.loadAttributes(ctx, cis); err != nil {
		return nil, err
	}
	for _, c := range cis {
		for _, to := range links[c.ID] {
			out[to] = append(out[to], c)
		}
	}
	return out, nil
}

// CIsNamed returns the non-retired CIs of ciType known as name, ignoring
// case, with their attributes. keys says what is compared (the type's
// x-ngcdb-name-keys): "name" is the CI's name, any other key a stored
// attribute value of either kind and any source that is the name or a list
// containing it.
func (s *Store) CIsNamed(ctx context.Context, ciType, name string, keys []string) ([]CI, error) {
	byName := slices.Contains(keys, "name")
	attrKeys := slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return k == "name" })
	rows, err := s.db.Query(ctx,
		`SELECT `+ciCols+` FROM ci
		  WHERE type = $1 AND status <> 'retired'
		    AND (($3 AND lower(name) = lower($2))
		      OR EXISTS (SELECT 1 FROM ci_attribute_value v
		                  WHERE v.ci_id = ci.id AND v.key = ANY ($4::text[])
		                    AND CASE jsonb_typeof(v.value)
		                        WHEN 'string' THEN lower(v.value #>> '{}') = lower($2)
		                        WHEN 'array' THEN EXISTS (
		                          SELECT 1 FROM jsonb_array_elements(v.value) e
		                           WHERE jsonb_typeof(e) = 'string' AND lower(e #>> '{}') = lower($2))
		                        ELSE false END))
		  ORDER BY name, id`, ciType, name, byName, attrKeys)
	if err != nil {
		return nil, err
	}
	cis := []CI{}
	for rows.Next() {
		c, err := scanCIRow(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		cis = append(cis, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return cis, s.loadAttributes(ctx, cis)
}

// Placements returns, for each of fromIDs that has any, the CIs it has a
// relType relationship to (any kind or source), for example the hosts an
// application is deployed_on.
func (s *Store) Placements(ctx context.Context, relType string, fromIDs []string) (map[string][]string, error) {
	out := map[string][]string{}
	if len(fromIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx,
		`SELECT DISTINCT from_ci, to_ci FROM relationship
		  WHERE type = $1 AND from_ci = ANY ($2::uuid[])
		  ORDER BY from_ci, to_ci`, relType, fromIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var from, to string
		if err := rows.Scan(&from, &to); err != nil {
			return nil, err
		}
		out[from] = append(out[from], to)
	}
	return out, rows.Err()
}

// CIsKnownAs returns the non-retired CIs called name, ignoring case: by
// their own name, or by a stored string value (or list holding it, either
// kind, any source) of one of the keys listed for their type in keys (a
// type's identity keys and x-ngcdb-name-keys, say). Only types in keys
// are searched. One query covers every type, for GET /api/impact?name=.
func (s *Store) CIsKnownAs(ctx context.Context, name string, keys map[string][]string) ([]CI, error) {
	var types, pairType, pairKey []string
	for t, ks := range keys {
		types = append(types, t)
		for _, k := range ks {
			if k != "name" {
				pairType = append(pairType, t)
				pairKey = append(pairKey, k)
			}
		}
	}
	if len(types) == 0 {
		return []CI{}, nil
	}
	rows, err := s.db.Query(ctx,
		`SELECT `+ciCols+` FROM ci
		  WHERE type = ANY ($2::text[]) AND status <> 'retired'
		    AND (lower(name) = lower($1)
		      OR EXISTS (SELECT 1 FROM ci_attribute_value v
		                   JOIN unnest($3::text[], $4::text[]) AS k(t, key)
		                     ON k.t = ci.type AND k.key = v.key
		                  WHERE v.ci_id = ci.id
		                    AND CASE jsonb_typeof(v.value)
		                        WHEN 'string' THEN lower(v.value #>> '{}') = lower($1)
		                        WHEN 'array' THEN EXISTS (
		                          SELECT 1 FROM jsonb_array_elements(v.value) e
		                           WHERE jsonb_typeof(e) = 'string' AND lower(e #>> '{}') = lower($1))
		                        ELSE false END))
		  ORDER BY type, name, id`, name, types, pairType, pairKey)
	if err != nil {
		return nil, err
	}
	cis := []CI{}
	for rows.Next() {
		c, err := scanCIRow(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		cis = append(cis, c)
	}
	rows.Close()
	return cis, rows.Err()
}

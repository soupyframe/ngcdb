// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// Prefixes another system masters: an Azure VNet's address
// space and subnets. A source sends its whole set for a scope (a
// subscription); ngcdb creates, updates and deletes that source's prefixes
// in the scope to match, every write in change_log, and people can't
// change them (Prefix.readOnly).

// ManagedPrefix is one prefix as its source reports it.
type ManagedPrefix struct {
	// ExternalID is the source's key for it, unique within the source.
	ExternalID  string  `json:"external_id"`
	Prefix      string  `json:"prefix"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Site        string  `json:"site"`
	Gateway     *string `json:"gateway"`
}

// ManagedPrefixConflict is a reported prefix whose CIDR another prefix
// already holds (one a person made, or another source's), so it was not
// written. ngcdb has one prefix per CIDR.
type ManagedPrefixConflict struct {
	ExternalID string `json:"external_id"`
	Prefix     string `json:"prefix"`
	// HeldBy is the prefix that has the CIDR, and its ManagedBy.
	HeldBy    string `json:"held_by"`
	ManagedBy string `json:"managed_by"`
}

// ManagedPrefixResult counts what a set changed.
type ManagedPrefixResult struct {
	Created   int                     `json:"created"`
	Updated   int                     `json:"updated"`
	Unchanged int                     `json:"unchanged"`
	Deleted   int                     `json:"deleted"`
	Conflicts []ManagedPrefixConflict `json:"conflicts"`
}

// MaxManagedPrefixes caps one set.
const MaxManagedPrefixes = 10000

// ApplyManagedPrefixes makes the source's prefixes in scope equal to
// prefixes, in one transaction: new external IDs are created (unless their
// CIDR is taken: a conflict), known ones updated (a prefix moved from
// another scope of the source moves too), and the source's prefixes in
// scope that are missing deleted. Sets for one (source, scope) are
// serialised.
func (s *Store) ApplyManagedPrefixes(ctx context.Context, a Actor, source string, scope map[string]string, prefixes []ManagedPrefix) (ManagedPrefixResult, error) {
	res := ManagedPrefixResult{Conflicts: []ManagedPrefixConflict{}}
	if len(prefixes) > MaxManagedPrefixes {
		return res, schema.Problems{fmt.Sprintf("at most %d prefixes in one set", MaxManagedPrefixes)}
	}
	if len(scope) == 0 {
		return res, schema.Problems{"scope is required (for example {\"subscription\": …})"}
	}
	scopeJSON, err := json.Marshal(scope) // map keys sorted
	if err != nil {
		return res, err
	}
	want := make([]Prefix, 0, len(prefixes))
	seen := map[string]bool{}
	var problems schema.Problems
	for i, in := range prefixes {
		p, err := managedPrefix(source, in)
		if err != nil {
			problems = append(problems, fmt.Sprintf("prefixes[%d]: %v", i, err))
			continue
		}
		if seen[p.ExternalID] {
			problems = append(problems, fmt.Sprintf("prefixes[%d]: external_id %q is repeated", i, p.ExternalID))
			continue
		}
		seen[p.ExternalID] = true
		want = append(want, p)
	}
	if len(problems) > 0 {
		return res, problems
	}
	slices.SortFunc(want, func(x, y Prefix) int { return cmp.Compare(x.ExternalID, y.ExternalID) })

	err = s.InTx(ctx, func(tx *Store) error {
		res = ManagedPrefixResult{Conflicts: []ManagedPrefixConflict{}}
		if _, err := tx.db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
			"ngcdb.managed_prefix:"+source+":"+string(scopeJSON)); err != nil {
			return err
		}
		// The source's prefixes: those in scope (to delete what's missing)
		// and any with a reported external ID (moved from another scope).
		rows, err := tx.db.Query(ctx, `SELECT `+prefixCols+`, managed_scope = $2::jsonb FROM ip_prefix
			WHERE managed_by = $1 AND (managed_scope = $2::jsonb OR external_id = ANY($3)) FOR UPDATE`,
			source, scopeJSON, slices.Collect(func(yield func(string) bool) {
				for _, p := range want {
					if !yield(p.ExternalID) {
						return
					}
				}
			}))
		if err != nil {
			return err
		}
		have := map[string]Prefix{}
		inScope := map[string]bool{}
		for rows.Next() {
			var p Prefix
			var here bool
			if err := rows.Scan(&p.ID, &p.Prefix, &p.Status, &p.VLANID, &p.Site, &p.Description, &p.Name, &p.Owner, &p.Gateway,
				&p.Scan, &p.ScannerCI, &p.ScannedAt, &p.ManagedBy, &p.ExternalID, &p.CreatedAt, &p.UpdatedAt, &here); err != nil {
				rows.Close()
				return err
			}
			have[p.ExternalID] = p
			inScope[p.ExternalID] = here
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		// Deletes first, so a CIDR that moves from one external ID to
		// another (a subnet recreated) is free again.
		var gone []Prefix
		for id, p := range have {
			if inScope[id] && !seen[id] {
				gone = append(gone, p)
			}
		}
		slices.SortFunc(gone, func(x, y Prefix) int { return cmp.Compare(x.ExternalID, y.ExternalID) })
		for _, p := range gone {
			if _, err := tx.db.Exec(ctx, `DELETE FROM ip_prefix WHERE id = $1`, p.ID); err != nil {
				return err
			}
			if err := tx.logChange(ctx, a, EntityPrefix, p.ID, OpDelete, nil, recordDiff(p.fields(), nil)); err != nil {
				return err
			}
			res.Deleted++
		}

		for _, p := range want {
			old, ok := have[p.ExternalID]
			if ok {
				// What people set on it (scanning) stays theirs.
				p.ID, p.Status, p.VLANID, p.Owner, p.Scan, p.ScannerCI = old.ID, old.Status, old.VLANID, old.Owner, old.Scan, old.ScannerCI
				diff := recordDiff(old.fields(), p.fields())
				if len(diff) == 0 && inScope[p.ExternalID] {
					res.Unchanged++
					continue
				}
			}
			// Is the CIDR someone else's?
			var heldBy, heldManagedBy, heldExt string
			err := tx.db.QueryRow(ctx, `SELECT id, managed_by, external_id FROM ip_prefix WHERE prefix = $1::cidr`, p.Prefix).
				Scan(&heldBy, &heldManagedBy, &heldExt)
			switch {
			case err == nil && !(heldManagedBy == source && heldExt == p.ExternalID):
				res.Conflicts = append(res.Conflicts, ManagedPrefixConflict{ExternalID: p.ExternalID, Prefix: p.Prefix,
					HeldBy: heldBy, ManagedBy: heldManagedBy})
				continue
			case err != nil && !errors.Is(err, pgx.ErrNoRows):
				return err
			}
			if ok {
				np, err := scanPrefix(tx.db.QueryRow(ctx,
					`UPDATE ip_prefix SET prefix = $2::cidr, site = $3, description = $4, name = $5, gateway = $6::inet,
					        managed_scope = $7::jsonb, updated_at = now()
					  WHERE id = $1 RETURNING `+prefixCols, old.ID, p.Prefix, p.Site, p.Description, p.Name, p.Gateway, scopeJSON))
				if err != nil {
					return mapPgError(err)
				}
				if err := tx.logChange(ctx, a, EntityPrefix, old.ID, OpUpdate, nil, recordDiff(old.fields(), np.fields())); err != nil {
					return err
				}
				res.Updated++
				continue
			}
			np, err := scanPrefix(tx.db.QueryRow(ctx,
				`INSERT INTO ip_prefix (prefix, status, site, description, name, gateway, managed_by, external_id, managed_scope)
				 VALUES ($1::cidr, 'active', $2, $3, $4, $5::inet, $6, $7, $8::jsonb)
				 RETURNING `+prefixCols, p.Prefix, p.Site, p.Description, p.Name, p.Gateway, source, p.ExternalID, scopeJSON))
			if err != nil {
				return mapPgError(err)
			}
			if err := tx.logChange(ctx, a, EntityPrefix, np.ID, OpCreate, nil, recordDiff(nil, np.fields())); err != nil {
				return err
			}
			res.Created++
		}
		return nil
	})
	return res, err
}

// managedPrefix checks one reported prefix and returns it as a Prefix.
func managedPrefix(source string, in ManagedPrefix) (Prefix, error) {
	ext := strings.TrimSpace(in.ExternalID)
	if ext == "" || len(ext) > 1024 {
		return Prefix{}, fmt.Errorf("external_id is required (at most 1024 characters)")
	}
	np, err := canonicalPrefix(in.Prefix)
	if err != nil {
		return Prefix{}, err
	}
	p := Prefix{Prefix: np.String(), Status: "active", Name: in.Name, Description: in.Description, Site: in.Site,
		ExternalID: ext, ManagedBy: source}
	if in.Gateway != nil && *in.Gateway != "" {
		g, err := parseAddr(*in.Gateway)
		first, last := usableRange(np)
		if err != nil || !np.Contains(g) || g.Compare(first) < 0 || g.Compare(last) > 0 {
			return Prefix{}, fmt.Errorf("gateway %q is not a usable address of %s", *in.Gateway, np)
		}
		gs := g.String()
		p.Gateway = &gs
	}
	return p, nil
}

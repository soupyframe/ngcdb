// SPDX-License-Identifier: AGPL-3.0-only

package reconcile

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// refZero reports whether a Ref is empty (an edge's unused end).
func refZero(r ingest.Ref) bool {
	return r.Type == "" && len(r.Identity) == 0 && r.Address == "" && r.Name == "" && len(r.Match) == 0
}

// resolveFrom finds the other end of an edge into the item (ciID): by
// identity, or by name among the CIs that already have an intended edge
// of that type to the item, so the edge observes a link a person declared
// and never adds the item to a CI's group by itself. It returns the CI,
// or why there are several (unresolved), or neither (no such CI, which is
// skipped silently: most service names a host reports are no application).
func resolveFrom(ctx context.Context, tx *store.Store, e ingest.Edge, incoming []string, ciID string) (string, *ingest.Unresolved, error) {
	f := e.From
	switch {
	case !refZero(e.To):
		return "", nil, schema.Problems{"an edge has either to or from"}
	case !slices.Contains(incoming, e.Type):
		return "", nil, schema.Problems{fmt.Sprintf("an edge from another CI must be of a type listed in incoming; %q is not", e.Type)}
	case f.Address != "" || len(f.Match) > 0:
		return "", nil, schema.Problems{"from finds a CI by identity or name, not by address or match"}
	case (len(f.Identity) > 0) == (f.Name != ""):
		return "", nil, schema.Problems{"from has one of identity or name"}
	}
	ct, err := tx.GetCIType(ctx, f.Type)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil, schema.Problems{fmt.Sprintf("unknown CI type %q", f.Type)}
	}
	if err != nil {
		return "", nil, err
	}
	if len(f.Identity) > 0 {
		id, err := identify(ctx, tx, ct, f.Identity, "")
		if errors.Is(err, store.ErrNotFound) {
			return "", nil, schema.Problems{fmt.Sprintf("no %s CI matches the identity in from", f.Type)}
		}
		return id, nil, err
	}

	declared, err := tx.ListRelationships(ctx, store.RelationshipFilter{ToCI: ciID, Type: e.Type, Kind: string(schema.Intended)})
	if err != nil || len(declared) == 0 {
		return "", nil, err
	}
	named, err := tx.CIsNamed(ctx, f.Type, f.Name, schema.NameKeys(ct.AttributeSchema))
	if err != nil {
		return "", nil, err
	}
	var cands []store.CI
	for _, c := range named {
		if slices.ContainsFunc(declared, func(r store.Relationship) bool { return r.FromCI == c.ID }) {
			cands = append(cands, c)
		}
	}
	switch len(cands) {
	case 0:
		return "", nil, nil
	case 1:
		return cands[0].ID, nil, nil
	}
	names := make([]string, len(cands))
	for i, c := range cands {
		names[i] = c.Type + "/" + c.Name
	}
	return "", &ingest.Unresolved{Relationship: e.Type, Type: f.Type, Name: f.Name,
		Reason: ingest.UnresolvedAmbiguous, Candidates: names}, nil
}

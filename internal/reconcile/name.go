// SPDX-License-Identifier: AGPL-3.0-only

package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// resolveName finds the target of an edge given by name: the
// non-retired CIs of the type known by that name (ignoring case; the CI's
// name, or the keys the type's x-ngcdb-name-keys lists), less those match
// rules out. If the type sets x-ngcdb-placed-via, the one placed on
// a CI in near (the targets of the item's edges by identity) wins; failing that,
// the only candidate, if it is placed nowhere. Without the keyword, the
// only candidate. A name no CI has gives neither a target nor an
// unresolved entry: most names a sender tries (process names, say) are not
// CIs, and listing them all would bury the unknown dependencies worth
// reviewing.
func resolveName(ctx context.Context, tx *store.Store, relType string, to ingest.Ref, near []string) (string, *ingest.Unresolved, error) {
	if len(to.Identity) > 0 || to.Address != "" {
		return "", nil, schema.Problems{"a target has one of identity, address or name"}
	}
	ct, err := tx.GetCIType(ctx, to.Type)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil, schema.Problems{fmt.Sprintf("unknown CI type %q", to.Type)}
	}
	if err != nil {
		return "", nil, err
	}
	if err := checkMatchKeys(ct, to.Match); err != nil {
		return "", nil, err
	}
	named, err := tx.CIsNamed(ctx, to.Type, to.Name, schema.NameKeys(ct.AttributeSchema))
	if err != nil || len(named) == 0 {
		return "", nil, err
	}
	unresolved := func(reason string, cis []store.CI) *ingest.Unresolved {
		names := make([]string, len(cis))
		for i, c := range cis {
			names[i] = c.Type + "/" + c.Name
		}
		return &ingest.Unresolved{Relationship: relType, Type: to.Type, Name: to.Name,
			Match: to.Match, Reason: reason, Candidates: names}
	}
	var cands []store.CI
	for _, c := range named {
		if fits(c, to.Match) {
			cands = append(cands, c)
		}
	}
	if len(cands) == 0 {
		return "", unresolved(ingest.UnresolvedNoTarget, named), nil
	}

	via := schema.PlacedVia(ct.AttributeSchema)
	if via == "" {
		if len(cands) == 1 {
			return cands[0].ID, nil, nil
		}
		return "", unresolved(ingest.UnresolvedAmbiguous, cands), nil
	}
	ids := make([]string, len(cands))
	for i, c := range cands {
		ids[i] = c.ID
	}
	placed, err := tx.Placements(ctx, via, ids)
	if err != nil {
		return "", nil, err
	}
	var here, nowhere []store.CI
	for _, c := range cands {
		switch on := placed[c.ID]; {
		case len(on) == 0:
			nowhere = append(nowhere, c)
		case slices.ContainsFunc(on, func(id string) bool { return slices.Contains(near, id) }):
			here = append(here, c)
		}
	}
	switch {
	case len(here) == 1:
		return here[0].ID, nil, nil
	case len(here) > 1:
		return "", unresolved(ingest.UnresolvedAmbiguous, here), nil
	case len(cands) == 1 && len(nowhere) == 1:
		return cands[0].ID, nil, nil
	case len(nowhere) > 1:
		return "", unresolved(ingest.UnresolvedAmbiguous, nowhere), nil
	default:
		// Placed elsewhere only, or one placed nowhere beside others
		// placed elsewhere: the sender's copy is not the one recorded.
		return "", unresolved(ingest.UnresolvedNoTarget, cands), nil
	}
}

// fits reports whether no match value rules c out: a key c has no
// effective value for passes; a value passes if it equals the match value
// or is a list that contains it.
func fits(c store.CI, match map[string]json.RawMessage) bool {
	for k, want := range match {
		st := c.Attributes[k]
		if st == nil {
			continue
		}
		v := st.Intended
		if v == nil {
			v = st.Observed
		}
		if v == nil || jsonEqual(v.Value, want) {
			continue
		}
		var list []json.RawMessage
		if json.Unmarshal(v.Value, &list) == nil && slices.ContainsFunc(list, func(e json.RawMessage) bool { return jsonEqual(e, want) }) {
			continue
		}
		return false
	}
	return true
}

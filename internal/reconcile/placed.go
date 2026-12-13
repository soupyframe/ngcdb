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

// LocateOn finds the CI a monitoring system calls name on the CI host (a
// service that stopped there): among the CIs known by that name
// (as Locate finds them) of types that set x-ngcdb-placed-via, or of
// ciType alone, the one placed on host. Failing that, the only one known by the
// name, if it is placed nowhere. Otherwise it returns why not, as Locate
// does: no_ci (nothing has the name), no_target (placed elsewhere only) or
// ambiguous.
func LocateOn(ctx context.Context, st *store.Store, name, ciType, host string) (string, *ingest.Unresolved, error) {
	types, err := st.ListCITypes(ctx)
	if err != nil {
		return "", nil, err
	}
	keys := map[string][]string{}
	via := map[string]string{}
	known := false
	for _, ct := range types {
		if ciType != "" && ct.Name != ciType {
			continue
		}
		known = true
		if v := schema.PlacedVia(ct.AttributeSchema); v != "" {
			via[ct.Name] = v
			keys[ct.Name] = knownKeys(ct)
		}
	}
	switch {
	case ciType != "" && !known:
		return "", nil, schema.Problems{fmt.Sprintf("unknown CI type %q", ciType)}
	case ciType != "" && via[ciType] == "":
		return "", nil, schema.Problems{notPlaced(ciType)}
	}
	cis, err := st.CIsKnownAs(ctx, name, keys)
	if err != nil {
		return "", nil, err
	}
	un := func(reason string, cis []store.CI) *ingest.Unresolved {
		return &ingest.Unresolved{Type: ciType, Name: name, Reason: reason, Candidates: typeNames(cis)}
	}
	if len(cis) == 0 {
		return "", un(ingest.UnresolvedNoCI, nil), nil
	}
	placed := map[string][]string{}
	for t, v := range via {
		var ids []string
		for _, c := range cis {
			if c.Type == t {
				ids = append(ids, c.ID)
			}
		}
		on, err := st.Placements(ctx, v, ids)
		if err != nil {
			return "", nil, err
		}
		for id, hosts := range on {
			placed[id] = hosts
		}
	}
	var here, nowhere []store.CI
	for _, c := range cis {
		switch on := placed[c.ID]; {
		case len(on) == 0:
			nowhere = append(nowhere, c)
		case slices.Contains(on, host):
			here = append(here, c)
		}
	}
	switch {
	case len(here) == 1:
		return here[0].ID, nil, nil
	case len(here) > 1:
		return "", un(ingest.UnresolvedAmbiguous, here), nil
	case len(cis) == 1 && len(nowhere) == 1:
		return cis[0].ID, nil, nil
	case len(nowhere) > 1:
		return "", un(ingest.UnresolvedAmbiguous, nowhere), nil
	}
	return "", un(ingest.UnresolvedNoTarget, cis), nil
}

// CheckOn says whether the CI c may have failed on host: its type must set
// x-ngcdb-placed-via (schema.Problems if not), and it is placed there, or
// nowhere; otherwise no_target.
func CheckOn(ctx context.Context, st *store.Store, c store.CI, host string) (*ingest.Unresolved, error) {
	ct, err := st.GetCIType(ctx, c.Type)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	via := schema.PlacedVia(ct.AttributeSchema)
	if via == "" {
		return nil, schema.Problems{notPlaced(c.Type)}
	}
	placed, err := st.Placements(ctx, via, []string{c.ID})
	if err != nil {
		return nil, err
	}
	if on := placed[c.ID]; len(on) > 0 && !slices.Contains(on, host) {
		return &ingest.Unresolved{Type: c.Type, Name: c.Name, Reason: ingest.UnresolvedNoTarget, Candidates: typeNames([]store.CI{c})}, nil
	}
	return nil, nil
}

func notPlaced(ciType string) string {
	return fmt.Sprintf("on: CI type %q does not set %s, so its CIs don't run on another", ciType, schema.KeywordPlacedVia)
}

// knownKeys lists the keys a CI of the type is known by: its identity keys
// and x-ngcdb-name-keys.
func knownKeys(ct schema.CIType) []string {
	ks := slices.Clone(ct.IdentityKeys)
	for _, k := range schema.NameKeys(ct.AttributeSchema) {
		if !slices.Contains(ks, k) {
			ks = append(ks, k)
		}
	}
	return ks
}

func typeNames(cis []store.CI) []string {
	out := make([]string, len(cis))
	for i, c := range cis {
		out[i] = c.Type + "/" + c.Name
	}
	return out
}

// SPDX-License-Identifier: AGPL-3.0-only

package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// Locator names one CI the way a caller outside ngcdb knows it, such as a
// monitoring system that has a hostname, an address, or an address and
// port (GET /api/impact). Exactly one of Name and Address is
// set; Type narrows either, and Match narrows an Address target found
// through the type's x-ngcdb-address-via, as in an ingest edge.
type Locator struct {
	Type    string
	Name    string
	Address string
	Match   map[string]json.RawMessage
}

// Locate finds the one CI a Locator names. When there is not exactly one,
// it returns why (ingest.UnresolvedNoCI, NoTarget or Ambiguous) with the
// candidates as type/name. An error is the request's fault
// (schema.Problems) or the store's.
//
// By name, a CI matches if its name, or a string value of one of its
// type's identity keys or x-ngcdb-name-keys, equals the name ignoring
// case, so a hostname finds a host by its FQDN as well as by its name. By
// address, the target is found as an ingest edge's would be: through
// x-ngcdb-address-via if the type has it (an endpoint by address and
// port), else the CI using the address; with no type, the one CI using it.
func Locate(ctx context.Context, st *store.Store, l Locator) (string, *ingest.Unresolved, error) {
	switch {
	case (l.Name == "") == (l.Address == ""):
		return "", nil, schema.Problems{"give one of name or address"}
	case l.Name != "" && len(l.Match) > 0:
		return "", nil, schema.Problems{"match narrows an address, not a name"}
	case l.Name != "":
		return locateName(ctx, st, l)
	case l.Type != "":
		addr, err := netip.ParseAddr(l.Address)
		if err != nil || addr.Zone() != "" {
			return "", nil, schema.Problems{fmt.Sprintf("address %q is not an IP address", l.Address)}
		}
		users, err := st.AddressUsers(ctx, []netip.Addr{addr})
		if err != nil {
			return "", nil, err
		}
		r := &addressResolver{users: users, linked: map[string][]store.CI{}}
		return r.resolve(ctx, st, "", ingest.Ref{Type: l.Type, Address: l.Address, Match: l.Match})
	}
	if len(l.Match) > 0 {
		return "", nil, schema.Problems{"match needs a type that sets " + schema.KeywordAddressVia}
	}
	addr, err := netip.ParseAddr(l.Address)
	if err != nil || addr.Zone() != "" {
		return "", nil, schema.Problems{fmt.Sprintf("address %q is not an IP address", l.Address)}
	}
	addr = addr.Unmap()
	users, err := st.AddressUsers(ctx, []netip.Addr{addr})
	if err != nil {
		return "", nil, err
	}
	list := users[addr]
	names := make([]string, len(list))
	for i, u := range list {
		names[i] = u.Type + "/" + u.Name
	}
	un := func(reason string) *ingest.Unresolved {
		return &ingest.Unresolved{Address: addr.String(), Reason: reason, Candidates: names}
	}
	switch len(list) {
	case 1:
		return list[0].ID, nil, nil
	case 0:
		return "", un(ingest.UnresolvedNoCI), nil
	default:
		return "", un(ingest.UnresolvedAmbiguous), nil
	}
}

func locateName(ctx context.Context, st *store.Store, l Locator) (string, *ingest.Unresolved, error) {
	var types []schema.CIType
	if l.Type != "" {
		ct, err := st.GetCIType(ctx, l.Type)
		if errors.Is(err, store.ErrNotFound) {
			return "", nil, schema.Problems{fmt.Sprintf("unknown CI type %q", l.Type)}
		}
		if err != nil {
			return "", nil, err
		}
		types = []schema.CIType{ct}
	} else {
		var err error
		if types, err = st.ListCITypes(ctx); err != nil {
			return "", nil, err
		}
	}
	keys := map[string][]string{}
	for _, ct := range types {
		keys[ct.Name] = knownKeys(ct)
	}
	cis, err := st.CIsKnownAs(ctx, l.Name, keys)
	if err != nil {
		return "", nil, err
	}
	names := typeNames(cis)
	un := func(reason string) *ingest.Unresolved {
		return &ingest.Unresolved{Type: l.Type, Name: l.Name, Reason: reason, Candidates: names}
	}
	switch len(cis) {
	case 1:
		return cis[0].ID, nil, nil
	case 0:
		return "", un(ingest.UnresolvedNoCI), nil
	default:
		return "", un(ingest.UnresolvedAmbiguous), nil
	}
}

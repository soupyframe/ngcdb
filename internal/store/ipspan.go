// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"math/big"
	"net/netip"
	"slices"
	"sort"

	"github.com/jackc/pgx/v5"
)

// span is a run of addresses, lo to hi inclusive, of one family.
type span struct{ lo, hi netip.Addr }

func addrInt(a netip.Addr) *big.Int { return new(big.Int).SetBytes(a.AsSlice()) }

// intAddr turns n back into an address of the family of like.
func intAddr(n *big.Int, like netip.Addr) netip.Addr {
	b := make([]byte, like.BitLen()/8)
	n.FillBytes(b)
	a, _ := netip.AddrFromSlice(b)
	return a
}

func (s span) size() *big.Int {
	n := new(big.Int).Sub(addrInt(s.hi), addrInt(s.lo))
	return n.Add(n, big.NewInt(1))
}

func prefixSpan(p netip.Prefix) span { return span{p.Masked().Addr(), lastAddr(p)} }

func rangeSpan(r IPRange) span {
	lo, _ := netip.ParseAddr(r.Start)
	hi, _ := netip.ParseAddr(r.End)
	return span{lo, hi}
}

// clip is the part of s inside p, if any.
func (s span) clip(p netip.Prefix) (span, bool) {
	ps := prefixSpan(p)
	if s.lo.BitLen() != ps.lo.BitLen() || s.hi.Compare(ps.lo) < 0 || s.lo.Compare(ps.hi) > 0 {
		return span{}, false
	}
	if s.lo.Compare(ps.lo) < 0 {
		s.lo = ps.lo
	}
	if s.hi.Compare(ps.hi) > 0 {
		s.hi = ps.hi
	}
	return s, true
}

// mergeSpans sorts spans and joins those that overlap or touch.
func mergeSpans(in []span) []span {
	slices.SortFunc(in, func(a, b span) int { return a.lo.Compare(b.lo) })
	var out []span
	for _, s := range in {
		if n := len(out); n > 0 {
			last := &out[n-1]
			if next := last.hi.Next(); s.lo.Compare(last.hi) <= 0 || (next.IsValid() && s.lo == next) {
				if s.hi.Compare(last.hi) > 0 {
					last.hi = s.hi
				}
				continue
			}
		}
		out = append(out, s)
	}
	return out
}

// sizeOf is the number of addresses in spans that don't overlap.
func sizeOf(spans []span) *big.Int {
	n := new(big.Int)
	for _, s := range spans {
		n.Add(n, s.size())
	}
	return n
}

// percent is part / whole × 100.
func percent(part, whole *big.Int) float64 {
	if whole.Sign() == 0 {
		return 0
	}
	f, _ := new(big.Float).Quo(new(big.Float).SetInt(part), new(big.Float).SetInt(whole)).Float64()
	return f * 100
}

// freeIn returns up to n addresses of p, in order, outside occupied
// (sorted spans that don't overlap) and inside its usable range. It jumps
// over each span, so it stays fast in a large IPv6 prefix.
func freeIn(p netip.Prefix, occupied []span, n int) []string {
	out := []string{}
	a, last := usableRange(p)
	i := 0
	for len(out) < n && a.IsValid() && a.Compare(last) <= 0 {
		for i < len(occupied) && occupied[i].hi.Compare(a) < 0 {
			i++
		}
		if i < len(occupied) && occupied[i].lo.Compare(a) <= 0 {
			a = occupied[i].hi.Next()
			continue
		}
		out = append(out, a.String())
		a = a.Next()
	}
	return out
}

// freeAt reports whether a is one of p's free addresses, as freeIn
// would list it.
func freeAt(p netip.Prefix, occupied []span, a netip.Addr) bool {
	first, last := usableRange(p)
	if a.BitLen() != first.BitLen() || a.Compare(first) < 0 || a.Compare(last) > 0 {
		return false
	}
	i := sort.Search(len(occupied), func(i int) bool { return occupied[i].hi.Compare(a) >= 0 })
	return i == len(occupied) || occupied[i].lo.Compare(a) > 0
}

// freeBlocks returns up to n prefixes of length bits inside p, lowest
// first, that hold nothing occupied (sorted spans that don't overlap).
func freeBlocks(p netip.Prefix, bits int, occupied []span, n int) []netip.Prefix {
	out := []netip.Prefix{}
	first := p.Masked().Addr()
	size := new(big.Int).Lsh(big.NewInt(1), uint(first.BitLen()-bits))
	c, end := addrInt(first), addrInt(lastAddr(p))
	i := 0
	for len(out) < n && c.Cmp(end) <= 0 {
		cEnd := new(big.Int).Add(c, size)
		cEnd.Sub(cEnd, big.NewInt(1))
		for i < len(occupied) && addrInt(occupied[i].hi).Cmp(c) < 0 {
			i++
		}
		if i < len(occupied) && addrInt(occupied[i].lo).Cmp(cEnd) <= 0 {
			// Jump to the first block after the span.
			next := addrInt(occupied[i].hi)
			next.Div(next, size)
			c = next.Add(next, big.NewInt(1)).Mul(next, size)
			continue
		}
		out = append(out, netip.PrefixFrom(intAddr(c, first), bits))
		c = new(big.Int).Add(c, size)
	}
	return out
}

// ipamIndex is what takes up address space, loaded once: prefixes,
// ranges, and the addresses with a record, in a CI's IP attributes
// (retired CIs left out), seen by the network sweep or a prefix's gateway.
type ipamIndex struct {
	prefixes []netip.Prefix // sorted
	ranges   []span         // sorted, never overlapping
	used     []netip.Addr   // sorted, distinct
}

// loadIPAMIndex loads what lies inside scope, or everything if scope is
// not valid.
func (s *Store) loadIPAMIndex(ctx context.Context, scope netip.Prefix) (ipamIndex, error) {
	var ix ipamIndex
	var cidr *string
	keep := func(netip.Addr) bool { return true }
	if scope.IsValid() {
		c := scope.String()
		cidr, keep = &c, scope.Contains
	}
	rows, err := s.db.Query(ctx,
		// A gateway counts wherever it lies, also when its prefix contains
		// the scope (a parent's gateway inside a child).
		`SELECT prefix::text, host(gateway), $1::cidr IS NULL OR prefix <<= $1::cidr FROM ip_prefix
		  WHERE $1::cidr IS NULL OR prefix <<= $1::cidr OR gateway <<= $1::cidr ORDER BY prefix`, cidr)
	if err != nil {
		return ix, err
	}
	usedSet := map[netip.Addr]bool{}
	for rows.Next() {
		var p string
		var gw *string
		var inside bool
		if err := rows.Scan(&p, &gw, &inside); err != nil {
			rows.Close()
			return ix, err
		}
		if inside {
			ix.prefixes = append(ix.prefixes, netip.MustParsePrefix(p))
		}
		if gw != nil {
			usedSet[netip.MustParseAddr(*gw)] = true
		}
	}
	if err := rows.Err(); err != nil {
		return ix, err
	}
	scopeText := ""
	if cidr != nil {
		scopeText = *cidr
	}
	ranges, err := s.ListIPRanges(ctx, RangeFilter{Overlaps: scopeText})
	if err != nil {
		return ix, err
	}
	for _, r := range ranges {
		ix.ranges = append(ix.ranges, rangeSpan(r))
	}
	for _, q := range []string{
		`SELECT DISTINCT host(address) FROM ip_address WHERE $1::cidr IS NULL OR address <<= $1::cidr`,
		`SELECT DISTINCT host(address) FROM seen_address WHERE $1::cidr IS NULL OR address <<= $1::cidr`,
	} {
		rows, err := s.db.Query(ctx, q, cidr)
		if err != nil {
			return ix, err
		}
		hosts, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return ix, err
		}
		for _, h := range hosts {
			usedSet[netip.MustParseAddr(h)] = true
		}
	}
	users, err := s.attributeIPs(ctx, keep)
	if err != nil {
		return ix, err
	}
	for a := range users {
		usedSet[a] = true
	}
	ix.used = make([]netip.Addr, 0, len(usedSet))
	for a := range usedSet {
		ix.used = append(ix.used, a)
	}
	slices.SortFunc(ix.used, netip.Addr.Compare)
	return ix, nil
}

// occupied lists, merged, what takes up space inside p: its child
// prefixes, ranges and used addresses.
func (ix ipamIndex) occupied(p netip.Prefix) []span {
	var out []span
	for _, c := range ix.prefixes {
		if c.Bits() > p.Bits() && p.Contains(c.Addr()) {
			out = append(out, prefixSpan(c))
		}
	}
	for _, r := range ix.ranges {
		if s, ok := r.clip(p); ok {
			out = append(out, s)
		}
	}
	ps := prefixSpan(p)
	i := sort.Search(len(ix.used), func(i int) bool { return ix.used[i].Compare(ps.lo) >= 0 })
	for ; i < len(ix.used) && ix.used[i].Compare(ps.hi) <= 0; i++ {
		out = append(out, span{ix.used[i], ix.used[i]})
	}
	return mergeSpans(out)
}

// usedPercent is how full p is: the share of its addresses occupied.
func (ix ipamIndex) usedPercent(p netip.Prefix) float64 {
	return percent(sizeOf(ix.occupied(p)), prefixSpan(p).size())
}

// SetUsedPercent sets each prefix's UsedPercent, loading what takes up
// address space once.
func (s *Store) SetUsedPercent(ctx context.Context, ps []Prefix) error {
	if len(ps) == 0 {
		return nil
	}
	var ix ipamIndex
	err := s.InTx(ctx, func(tx *Store) error {
		var err error
		ix, err = tx.loadIPAMIndex(ctx, netip.Prefix{})
		return err
	})
	if err != nil {
		return err
	}
	for i := range ps {
		pct := ix.usedPercent(netip.MustParsePrefix(ps[i].Prefix))
		ps[i].UsedPercent = &pct
	}
	return nil
}

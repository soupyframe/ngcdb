// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"fmt"
	"math/big"
	"net/netip"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// MapBlockBits is how many address bits one block of the address map
// spans: 256 addresses, an IPv4 /24 or an IPv6 /120.
const MapBlockBits = 8

// maxMapBlocks caps the block overview: a /16 has 256 /24 blocks.
const maxMapBlocks = 256

// Map cell uses, one per address, the first that holds:
//
//	child      inside a more specific prefix (it hands out its own)
//	network    the IPv4 network address, or the IPv6 subnet-router
//	broadcast  the IPv4 broadcast address
//	gateway    a prefix's gateway
//	record     an address record (its status says which kind)
//	ci         in a CI's IP attributes
//	seen       seen by the network sweep, with no record and no CI
//	range      inside a DHCP pool or reserved range
//	free       handed out by allocate
const (
	UseChild     = "child"
	UseNetwork   = "network"
	UseBroadcast = "broadcast"
	UseGateway   = "gateway"
	UseRecord    = "record"
	UseCI        = "ci"
	UseSeen      = "seen"
	UseRange     = "range"
	UseFree      = "free"
)

// MapCell is one address of the map.
type MapCell struct {
	Address string        `json:"address"`
	Use     string        `json:"use"`
	Record  *IPAddress    `json:"record,omitempty"`
	CIs     []IPUser      `json:"cis,omitempty"`
	Seen    []SeenAddress `json:"seen,omitempty"`
	// RangeID and ChildID name the range and the child prefix it lies in.
	RangeID string `json:"range_id,omitempty"`
	ChildID string `json:"child_id,omitempty"`
}

// MapBlock is one block of the prefix with how full it is.
type MapBlock struct {
	Block       string  `json:"block"`
	UsedPercent float64 `json:"used_percent"`
}

// PrefixMap is one block of a prefix's addresses, each with its use: the
// whole prefix when it is no larger than a block.
type PrefixMap struct {
	Prefix Prefix `json:"prefix"`
	Block  string `json:"block"`
	// Prev and Next are the neighbouring blocks inside the prefix.
	Prev  *string   `json:"prev"`
	Next  *string   `json:"next"`
	Cells []MapCell `json:"cells"`
	// Ranges and Children are the ranges and child prefixes the cells
	// name.
	Ranges   []IPRange `json:"ranges"`
	Children []Prefix  `json:"children"`
	// Blocks lists every block with how full it is, when the prefix
	// spans 2 to 256 of them.
	Blocks []MapBlock `json:"blocks,omitempty"`
}

// mapBlock is the block of p holding a: p itself if it is no larger.
func mapBlock(p netip.Prefix, a netip.Addr) netip.Prefix {
	bits := a.BitLen() - MapBlockBits
	if p.Bits() >= bits {
		return p.Masked()
	}
	return netip.PrefixFrom(a, bits).Masked()
}

// PrefixMap returns the block of the prefix holding at (an address; empty
// for the prefix's first block), each address with its use.
func (s *Store) PrefixMap(ctx context.Context, id, at string) (PrefixMap, error) {
	var m PrefixMap
	err := s.InTx(ctx, func(tx *Store) error {
		p, err := tx.GetPrefix(ctx, id)
		if err != nil {
			return err
		}
		m.Prefix = p
		np := netip.MustParsePrefix(p.Prefix)
		a := np.Masked().Addr()
		if at != "" {
			if a, err = netip.ParseAddr(at); err != nil || a.Zone() != "" {
				return schema.Problems{"block: not an IP address: " + at}
			}
			if a = a.Unmap(); !np.Contains(a) {
				return schema.Problems{fmt.Sprintf("block: %s is not in %s", a, p.Prefix)}
			}
		}
		block := mapBlock(np, a)
		m.Block = block.String()
		size := new(big.Int).Lsh(big.NewInt(1), uint(a.BitLen()-block.Bits()))
		first := addrInt(block.Addr())
		if before := new(big.Int).Sub(first, size); block.Bits() > np.Bits() && before.Cmp(addrInt(np.Masked().Addr())) >= 0 {
			b := netip.PrefixFrom(intAddr(before, a), block.Bits()).String()
			m.Prev = &b
		}
		if after := new(big.Int).Add(first, size); block.Bits() > np.Bits() && after.Cmp(addrInt(lastAddr(np))) <= 0 {
			b := netip.PrefixFrom(intAddr(after, a), block.Bits()).String()
			m.Next = &b
		}

		// Free or not is decided as allocate decides it, over the whole
		// prefix (a parent's gateway inside it counts too).
		ix, err := tx.loadIPAMIndex(ctx, np)
		if err != nil {
			return err
		}
		occupied := ix.occupied(np)
		if n := block.Bits() - np.Bits(); n > 0 && n <= 8 && 1<<n <= maxMapBlocks {
			for i := range 1 << n {
				lo := new(big.Int).Add(addrInt(np.Masked().Addr()), new(big.Int).Mul(big.NewInt(int64(i)), size))
				b := netip.PrefixFrom(intAddr(lo, a), block.Bits())
				m.Blocks = append(m.Blocks, MapBlock{Block: b.String(), UsedPercent: percent(sizeOf(clipSpans(occupied, b)), size)})
			}
		}

		used, err := tx.usedIn(ctx, block, nil)
		if err != nil {
			return err
		}
		gateways := map[netip.Addr]bool{}
		rows, err := tx.db.Query(ctx, `SELECT host(gateway) FROM ip_prefix WHERE gateway <<= $1::cidr`, block.String())
		if err != nil {
			return err
		}
		for rows.Next() {
			var g string
			if err := rows.Scan(&g); err != nil {
				rows.Close()
				return err
			}
			gateways[netip.MustParseAddr(g)] = true
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if m.Ranges, err = tx.ListIPRanges(ctx, RangeFilter{Overlaps: block.String()}); err != nil {
			return err
		}
		// Children: the prefixes inside p that overlap the block, the
		// least specific first for each address (the one p hands it to).
		var children []netip.Prefix
		all, err := tx.ListPrefixes(ctx, PrefixFilter{Within: p.Prefix})
		if err != nil {
			return err
		}
		m.Children = []Prefix{}
		childID := map[netip.Prefix]string{}
		for _, c := range all {
			cp := netip.MustParsePrefix(c.Prefix)
			if cp.Bits() <= np.Bits() || !cp.Overlaps(block) {
				continue
			}
			// Only direct children: none of the others contains it.
			direct := true
			for _, o := range children {
				if o.Contains(cp.Addr()) {
					direct = false
					break
				}
			}
			if direct {
				children = append(children, cp)
				childID[cp] = c.ID
				m.Children = append(m.Children, c)
			}
		}

		netAddr, bcast := np.Masked().Addr(), lastAddr(np)
		usable, _ := usableRange(np)
		m.Cells = make([]MapCell, 0, size.Int64())
		for c, last := block.Addr(), lastAddr(block); ; c = c.Next() {
			cell := MapCell{Address: c.String()}
			if ua := used[c]; ua != nil {
				cell.Record, cell.Seen = ua.Record, ua.Seen
				if len(ua.CIs) > 0 {
					cell.CIs = ua.CIs
				}
			}
			for _, r := range m.Ranges {
				sp := rangeSpan(r)
				if sp.lo.Compare(c) <= 0 && c.Compare(sp.hi) <= 0 {
					cell.RangeID = r.ID
					break
				}
			}
			for _, cp := range children {
				if cp.Contains(c) {
					cell.ChildID = childID[cp]
					break
				}
			}
			switch {
			case cell.ChildID != "":
				cell.Use = UseChild
			case c == netAddr && usable != netAddr:
				cell.Use = UseNetwork
			case c == bcast && c.Is4() && np.Bits() < 31:
				cell.Use = UseBroadcast
			case gateways[c]:
				cell.Use = UseGateway
			case cell.Record != nil:
				cell.Use = UseRecord
			case cell.CIs != nil:
				cell.Use = UseCI
			case cell.Seen != nil:
				cell.Use = UseSeen
			case cell.RangeID != "":
				cell.Use = UseRange
			case freeAt(np, occupied, c):
				cell.Use = UseFree
			default:
				// Taken by something outside the block's own rows (a
				// prefix's gateway the query above didn't see).
				cell.Use = UseGateway
			}
			m.Cells = append(m.Cells, cell)
			if c == last {
				break
			}
		}
		return nil
	})
	return m, err
}

// clipSpans is the part of spans (sorted, not overlapping) inside p.
func clipSpans(spans []span, p netip.Prefix) []span {
	var out []span
	for _, sp := range spans {
		if c, ok := sp.clip(p); ok {
			out = append(out, c)
		}
	}
	return out
}

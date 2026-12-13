// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestUsableRange(t *testing.T) {
	for _, tc := range []struct{ prefix, first, last string }{
		{"192.0.2.0/24", "192.0.2.1", "192.0.2.254"},
		{"192.0.2.0/30", "192.0.2.1", "192.0.2.2"},
		{"192.0.2.0/31", "192.0.2.0", "192.0.2.1"},
		{"192.0.2.7/32", "192.0.2.7", "192.0.2.7"},
		{"2001:db8::/64", "2001:db8::1", "2001:db8::ffff:ffff:ffff:ffff"},
		{"2001:db8::/127", "2001:db8::", "2001:db8::1"},
		{"2001:db8::5/128", "2001:db8::5", "2001:db8::5"},
	} {
		first, last := usableRange(netip.MustParsePrefix(tc.prefix))
		assert.Equal(t, tc.first, first.String(), tc.prefix)
		assert.Equal(t, tc.last, last.String(), tc.prefix)
	}
}

// spans builds merged occupied spans from addresses ("192.0.2.1"),
// prefixes ("192.0.2.0/26") and ranges ("192.0.2.10-192.0.2.20").
func spans(ss ...string) []span {
	var out []span
	for _, s := range ss {
		switch {
		case strings.Contains(s, "/"):
			out = append(out, prefixSpan(netip.MustParsePrefix(s)))
		case strings.Contains(s, "-"):
			lo, hi, _ := strings.Cut(s, "-")
			out = append(out, span{netip.MustParseAddr(lo), netip.MustParseAddr(hi)})
		default:
			a := netip.MustParseAddr(s)
			out = append(out, span{a, a})
		}
	}
	return mergeSpans(out)
}

func TestFreeIn(t *testing.T) {
	p24 := netip.MustParsePrefix("192.0.2.0/24")

	assert.Equal(t, []string{"192.0.2.1", "192.0.2.2"}, freeIn(p24, nil, 2))
	assert.Equal(t, []string{"192.0.2.3", "192.0.2.5"}, freeIn(p24, spans("192.0.2.1", "192.0.2.2", "192.0.2.4"), 2))
	// Children are skipped whole, nested or not.
	assert.Equal(t, []string{"192.0.2.64", "192.0.2.65"},
		freeIn(p24, spans("192.0.2.0/26", "192.0.2.0/28"), 2))
	assert.Equal(t, []string{"192.0.2.1", "192.0.2.128"},
		freeIn(p24, spans("192.0.2.2/31", "192.0.2.4/30", "192.0.2.8/29", "192.0.2.16/28", "192.0.2.32/27", "192.0.2.64/26"), 2))
	// Ranges too.
	assert.Equal(t, []string{"192.0.2.1", "192.0.2.21"}, freeIn(p24, spans("192.0.2.2-192.0.2.20"), 2))
	// The broadcast address is never handed out; a full prefix gives nothing.
	assert.Equal(t, []string{"192.0.2.254"}, freeIn(p24, spans("192.0.2.0/25", "192.0.2.128/26", "192.0.2.192/27", "192.0.2.224/28", "192.0.2.240/29", "192.0.2.248/30", "192.0.2.252/31"), 5))
	assert.Empty(t, freeIn(netip.MustParsePrefix("192.0.2.0/30"), spans("192.0.2.1", "192.0.2.2"), 1))
	assert.NotNil(t, freeIn(netip.MustParsePrefix("192.0.2.0/30"), spans("192.0.2.1", "192.0.2.2"), 1))
	// A child at the very end of the address space doesn't wrap around.
	assert.Empty(t, freeIn(netip.MustParsePrefix("255.255.255.254/31"), spans("255.255.255.254/31"), 1))
	// IPv6: a /64 is fast.
	assert.Equal(t, []string{"2001:db8::1", "2001:db8::3"}, freeIn(netip.MustParsePrefix("2001:db8::/64"), spans("2001:db8::2"), 2))
}

func TestMergeSpans(t *testing.T) {
	got := spans("192.0.2.5", "192.0.2.1-192.0.2.4", "192.0.2.0/30", "192.0.2.9", "192.0.2.8/29", "255.255.255.255", "2001:db8::1")
	assert.Equal(t, []span{
		{netip.MustParseAddr("192.0.2.0"), netip.MustParseAddr("192.0.2.5")},
		{netip.MustParseAddr("192.0.2.8"), netip.MustParseAddr("192.0.2.15")},
		{netip.MustParseAddr("255.255.255.255"), netip.MustParseAddr("255.255.255.255")},
		{netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("2001:db8::1")},
	}, got)
	assert.Equal(t, "16", sizeOf(got).String())
}

func TestFreeBlocks(t *testing.T) {
	p16 := netip.MustParsePrefix("10.20.0.0/16")
	str := func(ps []netip.Prefix) []string {
		out := []string{}
		for _, p := range ps {
			out = append(out, p.String())
		}
		return out
	}
	assert.Equal(t, []string{"10.20.0.0/26", "10.20.0.64/26"}, str(freeBlocks(p16, 26, nil, 2)))
	// A used address anywhere in a block rules the block out.
	assert.Equal(t, []string{"10.20.0.64/26", "10.20.0.128/26"}, str(freeBlocks(p16, 26, spans("10.20.0.63"), 2)))
	// Children and ranges are jumped over, aligned.
	assert.Equal(t, []string{"10.20.1.0/24", "10.20.3.0/24"},
		str(freeBlocks(p16, 24, spans("10.20.0.0/26", "10.20.2.10-10.20.2.12"), 2)))
	// A full prefix gives nothing, without wrapping at the end of the space.
	assert.Empty(t, freeBlocks(netip.MustParsePrefix("255.255.255.0/24"), 25, spans("255.255.255.0/25", "255.255.255.200"), 5))
	assert.Equal(t, []string{"255.255.255.128/25"}, str(freeBlocks(netip.MustParsePrefix("255.255.255.0/24"), 25, spans("255.255.255.0/25"), 5)))
	// IPv6: /64s in a /48.
	assert.Equal(t, []string{"2001:db8:0:1::/64"},
		str(freeBlocks(netip.MustParsePrefix("2001:db8::/48"), 64, spans("2001:db8::1"), 1)))
}

func TestOccupiedAndPercent(t *testing.T) {
	p24 := netip.MustParsePrefix("192.0.2.0/24")
	ix := ipamIndex{
		prefixes: []netip.Prefix{p24, netip.MustParsePrefix("192.0.2.0/26"), netip.MustParsePrefix("192.0.2.0/28")},
		ranges:   spans("192.0.2.100-192.0.2.163", "198.51.100.0-198.51.100.9"),
		used:     []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.200"), netip.MustParseAddr("203.0.113.1")},
	}
	// Its own row is not a child; the /28 is inside the /26; the address
	// inside the /26 counts once.
	assert.Equal(t, spans("192.0.2.0/26", "192.0.2.100-192.0.2.163", "192.0.2.200"), ix.occupied(p24))
	assert.InDelta(t, 100*float64(64+64+1)/256, ix.usedPercent(p24), 1e-9)
	// A range is clipped to the prefix it crosses.
	p25 := netip.MustParsePrefix("192.0.2.128/25")
	assert.Equal(t, spans("192.0.2.128-192.0.2.163", "192.0.2.200"), ix.occupied(p25))
	assert.InDelta(t, 100*float64(36+1)/128, ix.usedPercent(p25), 1e-9)
}

func TestInDHCP(t *testing.T) {
	rs := []IPRange{
		{Start: "192.0.2.100", End: "192.0.2.199", Status: "dhcp"},
		{Start: "192.0.2.10", End: "192.0.2.19", Status: "reserved"},
	}
	assert.True(t, inDHCP(rs, netip.MustParseAddr("192.0.2.150")))
	assert.False(t, inDHCP(rs, netip.MustParseAddr("192.0.2.15")))
	assert.False(t, inDHCP(rs, netip.MustParseAddr("2001:db8::1")))
}

// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckSightings(t *testing.T) {
	p := netip.MustParsePrefix("192.0.2.0/24")
	addrs, methods, err := checkSightings(p, []Sighting{
		{Address: "192.0.2.10", Methods: []string{"icmp"}},
		{Address: "192.0.2.2", Methods: []string{"icmp", "arp"}},
		{Address: "::ffff:192.0.2.10", Methods: []string{"arp", "icmp"}},
		{Address: "192.0.2.5", Methods: []string{"tcp:22"}},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"192.0.2.2", "192.0.2.5", "192.0.2.10"}, addrs, "address order, repeats merged")
	assert.Equal(t, []string{"arp,icmp", "tcp:22", "arp,icmp"}, methods)

	for _, bad := range []Sighting{
		{Address: "198.51.100.1", Methods: []string{"icmp"}},
		{Address: "192.0.2.300", Methods: []string{"icmp"}},
		{Address: "fe80::1%eth0", Methods: []string{"icmp"}},
		{Address: "192.0.2.1"},
		{Address: "192.0.2.1", Methods: []string{"ICMP"}},
		{Address: "192.0.2.1", Methods: []string{"icmp,arp"}},
	} {
		_, _, err := checkSightings(p, []Sighting{bad})
		assert.Error(t, err, "%+v", bad)
	}
	_, _, err = checkSightings(p, make([]Sighting, MaxSightings+1))
	assert.Error(t, err)
}

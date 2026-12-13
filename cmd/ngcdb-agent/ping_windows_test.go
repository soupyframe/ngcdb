// SPDX-License-Identifier: AGPL-3.0-only

//go:build windows

package main

import (
	"encoding/binary"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseIPNetTable(t *testing.T) {
	row := func(ip string, phys []byte, typ uint32) []byte {
		r := make([]byte, 24)
		binary.LittleEndian.PutUint32(r[4:], uint32(len(phys)))
		copy(r[8:], phys)
		a := netip.MustParseAddr(ip).As4()
		copy(r[16:], a[:])
		binary.LittleEndian.PutUint32(r[20:], typ)
		return r
	}
	mac := []byte{0x52, 0x54, 0, 0x12, 0x34, 0x56}
	rows := [][]byte{
		row("192.0.2.1", mac, 3),
		row("192.0.2.2", mac, 2),                                          // invalid
		row("192.0.2.3", []byte{0, 0, 0, 0, 0, 0}, 3),                     // incomplete
		row("192.0.2.255", []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, 4), // broadcast
		row("224.0.0.22", []byte{1, 0, 0x5e, 0, 0, 0x16}, 4),              // multicast
		row("192.0.2.4", mac, 4),
	}
	buf := binary.LittleEndian.AppendUint32(nil, uint32(len(rows)))
	for _, r := range rows {
		buf = append(buf, r...)
	}
	got, err := parseIPNetTable(buf)
	require.NoError(t, err)
	assert.Equal(t, []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.4")}, got)
	_, err = parseIPNetTable(buf[:30])
	assert.Error(t, err)
}

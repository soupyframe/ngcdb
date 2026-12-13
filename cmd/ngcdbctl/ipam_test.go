// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadIPAMExample(t *testing.T) {
	defs, err := loadIPAM(filepath.Join("..", "..", "examples", "ipam"))
	require.NoError(t, err)
	assert.Len(t, defs.VLANs, 2)
	assert.Len(t, defs.Prefixes, 5)
	assert.Equal(t, "dc1/100", defs.Prefixes[0].vlanKey())
	assert.Equal(t, "", defs.Prefixes[4].vlanKey())
	require.Len(t, defs.Ranges, 2)
	assert.Equal(t, "dhcp", defs.Ranges[0].Status)
	assert.Equal(t, "", defs.Ranges[1].Status, "reserved is the default, left out")

	// Export's output reads back as the same definitions.
	b, err := marshalIPAM(defs)
	require.NoError(t, err)
	again, err := parseIPAM("export", b)
	require.NoError(t, err)
	assert.Equal(t, defs, again)
}

func TestParseIPAM(t *testing.T) {
	other := "other"
	dc1 := "dc1"
	defs, err := parseIPAM("x", []byte(`kind: ipam
prefixes:
  - {prefix: "2001:DB8::/32", status: active, site: dc1, vlan: 7, vlan_site: dc1}
  - {prefix: 192.0.2.0/24, site: dc1, vlan: 7, vlan_site: other}
---
`))
	require.NoError(t, err)
	assert.Equal(t, []prefixDef{
		{Prefix: "2001:db8::/32", Site: "dc1", VLAN: 7},
		{Prefix: "192.0.2.0/24", Site: "dc1", VLAN: 7, VLANSite: &other},
	}, defs.Prefixes, "canonical prefix, active and a repeated vlan_site dropped")
	assert.Equal(t, "other/7", defs.Prefixes[1].vlanKey())
	assert.True(t, samePrefix(prefixDef{Prefix: "2001:db8::/32", Status: "active", Site: "dc1", VLAN: 7, VLANSite: &dc1}, defs.Prefixes[0]))
	assert.False(t, samePrefix(defs.Prefixes[0], prefixDef{Prefix: "2001:db8::/32", Site: "dc1"}))

	for doc, want := range map[string]string{
		"kind: policy\nname: x":                                        "kind must be \"ipam\"",
		"kind: ipam\nvlans: [{vid: 5000, name: x}]":                    "vid must be between",
		"kind: ipam\nvlans: [{vid: 5}]":                                "name is required",
		"kind: ipam\nprefixes: [{prefix: 192.0.2.5/24}]":               "did you mean 192.0.2.0/24",
		"kind: ipam\nprefixes: [{prefix: dc1}]":                        "not an IP prefix",
		"kind: ipam\nprefixes: [{prefix: 192.0.2.0/24, vl: 1}]":        "field vl not found",
		"kind: ipam\nprefixes: [{prefix: 192.0.2.0/24, vlan_site: x}]": "vlan_site without vlan",
	} {
		_, err := parseIPAM("x", []byte(doc))
		assert.ErrorContains(t, err, want, doc)
	}

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.yaml"), []byte("kind: ipam\nvlans: [{vid: 5, name: a, site: dc1}]\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b.yaml"), []byte("kind: ipam\nvlans: [{vid: 5, name: b, site: dc1}]\n"), 0o644))
	_, err = loadIPAM(dir)
	assert.ErrorContains(t, err, "vlan dc1/5 is also defined in")
}

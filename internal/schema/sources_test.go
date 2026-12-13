// SPDX-License-Identifier: AGPL-3.0-only

package schema_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/schema"
)

func TestSourceRanking(t *testing.T) {
	c, err := schema.Compile("vm", json.RawMessage(`{
		"type": "object",
		"x-ngcdb-sources": ["proxmox", "ansible-facts"],
		"properties": {
			"vcpus": {"type": "integer"},
			"os": {"type": "string", "x-ngcdb-sources": ["ansible-facts"]}
		},
		"additionalProperties": true
	}`))
	require.NoError(t, err)

	assert.Equal(t, []string{"proxmox", "ansible-facts"}, c.Sources("vcpus"), "type default")
	assert.Equal(t, []string{"ansible-facts"}, c.Sources("os"), "property override")
	assert.Equal(t, []string{"proxmox", "ansible-facts"}, c.Sources("extra"), "undeclared keys use the default")

	assert.Equal(t, 0, c.SourceRank("vcpus", "proxmox"))
	assert.Equal(t, 1, c.SourceRank("vcpus", "ansible-facts"))
	assert.Equal(t, 2, c.SourceRank("vcpus", "api"), "unlisted sources come last")
	assert.Equal(t, 2, c.SourceRank("vcpus", "ui"), "unlisted sources tie")
	assert.Equal(t, 0, c.SourceRank("os", "ansible-facts"))
	assert.Equal(t, 1, c.SourceRank("os", "proxmox"), "the override replaces the default")

	plain, err := schema.Compile("t", json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}}}`))
	require.NoError(t, err)
	assert.Nil(t, plain.Sources("a"))
	assert.Equal(t, 0, plain.SourceRank("a", "anything"), "no ranking: every source ties")
}

func TestSourceRankingRejects(t *testing.T) {
	for name, s := range map[string]string{
		"not a list":     `{"type":"object","x-ngcdb-sources":"proxmox"}`,
		"empty":          `{"type":"object","x-ngcdb-sources":[]}`,
		"bad name":       `{"type":"object","x-ngcdb-sources":["Proxmox VE"]}`,
		"not a string":   `{"type":"object","x-ngcdb-sources":[7]}`,
		"duplicate":      `{"type":"object","x-ngcdb-sources":["proxmox","proxmox"]}`,
		"property empty": `{"type":"object","properties":{"a":{"type":"string","x-ngcdb-sources":[]}}}`,
	} {
		_, err := schema.Compile("t", json.RawMessage(s))
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), schema.KeywordSources, name)
	}
}

func TestIPKeys(t *testing.T) {
	c, err := schema.Compile("t", json.RawMessage(`{"type":"object","properties":{
		"mgmt_ip": {"type": "string", "format": "ipv4"},
		"ip_addresses": {"type": "array", "items": {"type": "string", "anyOf": [{"format": "ipv4"}, {"format": "ipv6"}]}},
		"v6": {"type": "string", "oneOf": [{"format": "ipv6"}]},
		"fqdn": {"type": "string", "format": "hostname"},
		"ports": {"type": "array", "items": {"type": "integer"}}
	}}`))
	require.NoError(t, err)
	assert.Equal(t, []string{"ip_addresses", "mgmt_ip", "v6"}, c.IPKeys())

	pack := loadInfra(t)
	vm, err := schema.Compile("vm", ciType(t, pack, "vm").AttributeSchema)
	require.NoError(t, err)
	assert.Equal(t, []string{"ip_addresses"}, vm.IPKeys())
}

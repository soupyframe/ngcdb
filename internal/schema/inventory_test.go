// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInventoryHost(t *testing.T) {
	assert.True(t, InventoryHost(json.RawMessage(`{"type":"object","x-ngcdb-inventory":true}`)))
	assert.False(t, InventoryHost(json.RawMessage(`{"type":"object","x-ngcdb-inventory":false}`)))
	assert.False(t, InventoryHost(json.RawMessage(`{"type":"object"}`)))
	assert.False(t, InventoryHost(json.RawMessage(`not json`)))

	_, err := Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-inventory":"yes"}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), KeywordInventory)
	_, err = Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-inventory":true}`))
	assert.NoError(t, err)
}

func TestImpactSummaryKeyword(t *testing.T) {
	_, err := Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-impact-summary":"yes"}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), KeywordImpactSummary)
	_, err = Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-impact-summary":true}`))
	assert.NoError(t, err)
}

func TestDetailKeyword(t *testing.T) {
	_, err := Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-detail":"yes"}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), KeywordDetail)
	_, err = Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-detail":true}`))
	assert.NoError(t, err)
}

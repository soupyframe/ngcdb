// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAddressVia(t *testing.T) {
	assert.Equal(t, "listens_on", AddressVia(json.RawMessage(`{"type":"object","x-ngcdb-address-via":"listens_on"}`)))
	assert.Empty(t, AddressVia(json.RawMessage(`{"type":"object"}`)))
	assert.Empty(t, AddressVia(json.RawMessage(`not json`)))

	for _, bad := range []string{`true`, `"Listens On"`, `["listens_on"]`} {
		_, err := Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-address-via":`+bad+`}`))
		require.Error(t, err, bad)
		assert.Contains(t, err.Error(), KeywordAddressVia)
	}
	_, err := Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-address-via":"listens_on"}`))
	assert.NoError(t, err)
}

func TestPlacedVia(t *testing.T) {
	assert.Equal(t, "deployed_on", PlacedVia(json.RawMessage(`{"type":"object","x-ngcdb-placed-via":"deployed_on"}`)))
	assert.Empty(t, PlacedVia(json.RawMessage(`{"type":"object"}`)))

	_, err := Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-placed-via":"Deployed On"}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), KeywordPlacedVia)
	_, err = Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-placed-via":"deployed_on"}`))
	assert.NoError(t, err)
}

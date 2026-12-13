// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNameKeys(t *testing.T) {
	const props = `"properties":{"processes":{"type":"array","items":{"type":"string"}}}`
	assert.Equal(t, []string{"name", "processes"},
		NameKeys(json.RawMessage(`{"type":"object","x-ngcdb-name-keys":["name","processes"],`+props+`}`)))
	assert.Equal(t, []string{"name"}, NameKeys(json.RawMessage(`{"type":"object"}`)), "the CI's name by default")
	assert.Equal(t, []string{"name"}, NameKeys(json.RawMessage(`not json`)))

	for _, good := range []string{`["name","processes"]`, `["processes"]`, `["name"]`} {
		_, err := Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-name-keys":`+good+`,`+props+`}`))
		assert.NoError(t, err, good)
	}
	for _, bad := range []string{`"processes"`, `[]`, `["name","name"]`, `["nonesuch"]`, `[1]`} {
		_, err := Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-name-keys":`+bad+`,`+props+`}`))
		require.Error(t, err, bad)
		assert.Contains(t, err.Error(), KeywordNameKeys)
	}
}

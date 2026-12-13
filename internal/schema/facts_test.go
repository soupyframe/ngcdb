// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFactsKeyword(t *testing.T) {
	props := `"properties":{"environment":{"type":"string"},"ip_addresses":{"type":"array","items":{"type":"string"}}}`
	for _, good := range []string{`["environment"]`, `["environment","placement","ip_addresses","observed"]`, `["owner"]`} {
		_, err := Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-facts":`+good+`,`+props+`}`))
		assert.NoError(t, err, good)
	}
	for _, bad := range []string{`"environment"`, `[]`, `["owner","owner"]`, `["nonesuch"]`, `[1]`,
		`["owner","placement","observed","environment","ip_addresses","owner2"]`, `["a","b","c","d","e","f","g"]`} {
		_, err := Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-facts":`+bad+`,`+props+`}`))
		require.Error(t, err, bad)
		assert.Contains(t, err.Error(), KeywordFacts, bad)
	}
}

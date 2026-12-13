// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMenuGroupKeyword(t *testing.T) {
	for _, good := range []string{`"Azure"`, `"Details"`, `"Rechenzentrum Süd"`, `"` + strings.Repeat("x", 40) + `"`} {
		_, err := Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-menu-group":`+good+`}`))
		assert.NoError(t, err, good)
	}
	for _, bad := range []string{`""`, `" Azure"`, `"Azure "`, `true`, `["Azure"]`, `"` + strings.Repeat("x", 41) + `"`} {
		_, err := Compile("ci_type/x", json.RawMessage(`{"type":"object","x-ngcdb-menu-group":`+bad+`}`))
		require.Error(t, err, bad)
		assert.Contains(t, err.Error(), KeywordMenuGroup, bad)
	}
}

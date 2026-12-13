// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFailureRule(t *testing.T) {
	good := json.RawMessage(`{"type":"object","x-ngcdb-failure":{"of":"exposed_by","on":"listens_on"}}`)
	_, err := Compile("endpoint", good)
	require.NoError(t, err)
	of, on := FailureRule(good)
	assert.Equal(t, "exposed_by", of)
	assert.Equal(t, "listens_on", on)

	of, on = FailureRule(json.RawMessage(`{"type":"object"}`))
	assert.Empty(t, of+on)
	of, on = FailureRule(json.RawMessage(`not json`))
	assert.Empty(t, of+on)

	for _, bad := range []string{`"exposed_by"`, `{}`, `{"of":"exposed_by"}`, `{"of":"exposed_by","on":"Bad Name"}`,
		`{"of":1,"on":"listens_on"}`, `{"of":"exposed_by","on":"listens_on","x":"y"}`} {
		_, err := Compile("endpoint", json.RawMessage(`{"type":"object","x-ngcdb-failure":`+bad+`}`))
		require.Error(t, err, bad)
		assert.Contains(t, err.Error(), KeywordFailure, bad)
	}
}

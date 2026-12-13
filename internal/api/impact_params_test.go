// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMatchParams(t *testing.T) {
	v, _ := url.ParseQuery("match.port=5432&match.protocol=tcp&match.tls=true&name=x")
	assert.Equal(t, map[string]json.RawMessage{
		"port":     json.RawMessage(`5432`),
		"protocol": json.RawMessage(`"tcp"`),
		"tls":      json.RawMessage(`true`),
	}, matchParams(v))
	v, _ = url.ParseQuery("name=x")
	assert.Nil(t, matchParams(v))
}

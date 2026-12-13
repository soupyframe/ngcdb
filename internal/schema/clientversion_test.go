// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClientVersion(t *testing.T) {
	for ua, want := range map[string]string{
		"ngcdb-agent/v0.1.53":               "0.1.53",
		"ngcdb-agent/0.1.39":                "0.1.39",
		"NGCDB-Agent/v1.0.0 (linux; amd64)": "1.0.0",
		"Go-http-client/1.1 ngcdb-agent/v2": "2",
		"ngcdb-agent-old/v9":                "",
		"collect-proxmox/v0.1.53":           "",
		"ngcdb-agent/":                      "",
		"ngcdb-agent":                       "",
		"":                                  "",
	} {
		assert.Equal(t, want, ClientVersion(ua, "ngcdb-agent"), ua)
	}
}

func TestClientVersionKeyword(t *testing.T) {
	ok := `{"type":"object","properties":{
		"agent_version":{"type":"string","x-ngcdb-kinds":["observed"],"x-ngcdb-client-version":"ngcdb-agent"},
		"os":{"type":"string"}}}`
	_, err := Compile("host", json.RawMessage(ok))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"agent_version": "ngcdb-agent"}, ClientVersionKeys(json.RawMessage(ok)))
	assert.Nil(t, ClientVersionKeys(json.RawMessage(`{"type":"object","properties":{"os":{"type":"string"}}}`)))

	for name, prop := range map[string]string{
		"not a string property": `{"type":"integer","x-ngcdb-client-version":"ngcdb-agent"}`,
		"no type":               `{"x-ngcdb-client-version":"ngcdb-agent"}`,
		"intended only":         `{"type":"string","x-ngcdb-kinds":["intended"],"x-ngcdb-client-version":"ngcdb-agent"}`,
		"bad product":           `{"type":"string","x-ngcdb-client-version":"ngcdb agent"}`,
		"not a string":          `{"type":"string","x-ngcdb-client-version":true}`,
	} {
		_, err := Compile("host", json.RawMessage(`{"type":"object","properties":{"v":`+prop+`}}`))
		assert.ErrorContains(t, err, "x-ngcdb-client-version", name)
	}
}

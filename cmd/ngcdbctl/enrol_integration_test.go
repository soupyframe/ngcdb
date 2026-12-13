// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/store"
)

// TestEnrolCommand: an install script enrols a host with the enrolment
// token, then sends that host's facts with the token it got back.
func TestEnrolCommand(t *testing.T) {
	srv, _, st := newConfigServer(t)
	enrolSecret, err := st.IssueToken(context.Background(), store.Actor{Name: "test", Source: "cli"}, store.TokenSpec{
		Name: "agent-enrol", Scopes: []string{store.ScopeEnrol},
		Grant: &store.Grant{Source: "agent", Types: []string{"server", "vm"}},
	})
	require.NoError(t, err)
	run := func(tok string, args ...string) (int, string, error) {
		var out bytes.Buffer
		code, err := run(append([]string{"-url", srv.URL, "-token", tok}, args...), &out)
		return code, out.String(), err
	}

	code, out, err := run(enrolSecret, "enrol", "hv-01.example.local")
	require.NoError(t, err)
	require.Zero(t, code)
	hostToken := strings.TrimSpace(out)
	assert.True(t, strings.HasPrefix(hostToken, store.TokenPrefix), "stdout is the secret alone: %q", out)

	code, _, err = run(enrolSecret, "enrol", "hv-01.example.local")
	assert.Equal(t, 1, code)
	assert.ErrorContains(t, err, "already enrolled")
	code, out, err = run(enrolSecret, "enrol", "-json", "app01.example.local")
	require.NoError(t, err)
	require.Zero(t, code)
	var resp enrolResponse
	require.NoError(t, json.Unmarshal([]byte(out), &resp))
	assert.Equal(t, "agent:app01.example.local", resp.Name)
	assert.Equal(t, map[string]string{"host": "app01.example.local"}, resp.Grant.Scope)
	code, _, err = run(enrolSecret, "enrol", "a", "b")
	assert.Equal(t, 2, code)
	assert.ErrorContains(t, err, "usage")

	file := writeFile(t, t.TempDir(), "facts.yaml", itemsYAML)
	code, out, err = run(hostToken, "ingest", "-source", "agent", "-mode", "snapshot", "-scope", "host=hv-01.example.local", file)
	require.NoError(t, err, out)
	require.Zero(t, code)
	assert.Contains(t, out, "created 2")

	code, _, err = run(hostToken, "ingest", "-source", "agent", "-mode", "snapshot", "-scope", "host=app01.example.local", file)
	assert.Equal(t, 1, code)
	assert.ErrorContains(t, err, "outside this token's grant")
}

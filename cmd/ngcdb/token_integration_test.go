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

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

func TestMain(m *testing.M) { storetest.Main(m) }

// ngcdb token create, list and revoke against a real database.
func TestTokenCommands(t *testing.T) {
	st, dsn := storetest.New(t)
	ctx := context.Background()
	cmd := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := token(ctx, dsn, args, &out)
		return out.String(), err
	}

	plain, err := cmd("create", "-name", "alice", "-scopes", "read")
	require.NoError(t, err)
	plain = strings.TrimSpace(plain)
	require.True(t, strings.HasPrefix(plain, store.TokenPrefix))
	_, err = cmd("create", "-name", "ci-proxmox")
	require.NoError(t, err)

	out, err := cmd("list")
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, lines, 3, out)
	assert.Regexp(t, `^NAME\s+SCOPES\s+STATUS`, lines[0])
	assert.Regexp(t, `^alice\s+read\s+active\s`, lines[1])
	assert.Regexp(t, `^ci-proxmox\s+read,write\s+active\s`, lines[2])
	assert.NotContains(t, out, plain, "the secret is never listed")

	out, err = cmd("revoke", "alice")
	require.NoError(t, err)
	assert.Contains(t, out, `revoked token "alice"`)
	_, err = st.LookupToken(ctx, plain)
	assert.ErrorIs(t, err, store.ErrBadToken)

	out, err = cmd("list")
	require.NoError(t, err)
	assert.NotContains(t, out, "alice")
	out, err = cmd("list", "-all")
	require.NoError(t, err)
	assert.Regexp(t, `(?m)^alice\s+read\s+revoked \d{4}-`, out)

	_, err = cmd("revoke", "alice")
	assert.ErrorContains(t, err, "no active token")
	_, err = cmd("revoke")
	assert.ErrorContains(t, err, "usage")
	_, err = cmd("frobnicate")
	assert.ErrorContains(t, err, "usage")

	// Every token change is in change_log, attributed to the CLI.
	toks, err := st.ListTokens(ctx, true)
	require.NoError(t, err)
	require.Equal(t, "alice", toks[0].Name)
	h, err := st.EntityHistory(ctx, store.EntityAPIToken, toks[0].ID, 100)
	require.NoError(t, err)
	require.Len(t, h, 2, "create, then revoke")
	for _, c := range h {
		assert.Equal(t, "cli", c.Actor)
	}
}

// ngcdb token create with -scopes ingest and enrol.
func TestTokenCommandsGrant(t *testing.T) {
	st, dsn := storetest.New(t)
	ctx := context.Background()
	cmd := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := token(ctx, dsn, append([]string{"create"}, args...), &out)
		return out.String(), err
	}
	_, _, err := st.PutCIType(ctx, store.Actor{Name: "test", Source: "cli"}, schema.CIType{Name: "vm",
		AttributeSchema: json.RawMessage(`{"type":"object","properties":{}}`)}, false)
	require.NoError(t, err)

	_, err = cmd("-name", "agent-enrol", "-scopes", "enrol", "-source", "agent", "-types", "vm", "-expires", "24h")
	require.NoError(t, err)
	_, err = cmd("-name", "agent:hv-01", "-scopes", "ingest", "-source", "agent", "-ingest-scope", "host=hv-01", "-types", "vm")
	require.NoError(t, err)
	_, err = cmd("-name", "collect-proxmox", "-scopes", "collect", "-source", "proxmox,proxmox-backup")
	require.NoError(t, err)
	_, err = cmd("-name", "bad", "-scopes", "ingest", "-source", "agent", "-types", "vm")
	assert.ErrorContains(t, err, "needs a scope")
	_, err = cmd("-name", "bad", "-scopes", "enrol", "-source", "agent", "-types", "router")
	assert.ErrorContains(t, err, "no CI type named router")

	var out bytes.Buffer
	require.NoError(t, token(ctx, dsn, []string{"list"}, &out))
	assert.Regexp(t, `(?m)^agent-enrol\s+enrol\s+active\s.*\s\d{4}-\d\d-\d\d \d\d:\d\d\s+\S+\s+agent types=vm$`, out.String())
	assert.Regexp(t, `(?m)^agent:hv-01\s+ingest\s+active\s.*\sagent host=hv-01 types=vm$`, out.String())
	assert.Regexp(t, `(?m)^collect-proxmox\s+collect\s+active\s.*\sproxmox,proxmox-backup$`, out.String())
}

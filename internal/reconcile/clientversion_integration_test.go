// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package reconcile_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/policy"
	"github.com/soupyframe/ngcdb/internal/store"
)

// An agent's version comes from its User-Agent into agent_version
// (x-ngcdb-client-version), old agents included; another product's
// requests, and an item that sends the key itself, are left alone, and the
// example policy finds the host still on an old agent.
func TestClientVersion(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()

	host := func(name, uuid string) ingest.Item {
		return ingest.Item{Type: "server", Name: name,
			Identity: map[string]json.RawMessage{"dmi_uuid": j(`"` + uuid + `"`)}}
	}
	send := func(source, client string, items ...ingest.Item) ingest.Response {
		t.Helper()
		a := store.Actor{Name: "token:" + source, Source: source, Client: client}
		resp, err := p.Process(ctx, a, ingest.Request{Mode: ingest.ModeSnapshot,
			Scope: map[string]string{"host": items[0].Name}, Items: items})
		require.NoError(t, err)
		require.Empty(t, resp.Errors)
		return resp
	}
	version := func(id string) (string, string) {
		t.Helper()
		c, err := st.GetCI(ctx, id)
		require.NoError(t, err)
		s := c.Attributes["agent_version"]
		if s == nil || s.Observed == nil {
			return "", ""
		}
		var v string
		require.NoError(t, json.Unmarshal(s.Observed.Value, &v))
		return v, s.Observed.Source
	}

	old := send("agent", "ngcdb-agent/v0.1.39", host("app01", "u-1")).Items[0].CIID
	v, src := version(old)
	assert.Equal(t, "0.1.39", v, "an old agent is known by its User-Agent")
	assert.Equal(t, "agent", src)

	cur := send("agent", "ngcdb-agent/v0.1.47", host("app02", "u-2")).Items[0].CIID
	resp := send("agent", "ngcdb-agent/v0.1.53", host("app02", "u-2"))
	assert.Equal(t, ingest.ResultUpdated, resp.Items[0].Result, "an upgrade is a change")
	v, _ = version(cur)
	assert.Equal(t, "0.1.53", v)
	resp = send("agent", "ngcdb-agent/v0.1.53", host("app02", "u-2"))
	assert.Equal(t, ingest.ResultUnchanged, resp.Items[0].Result, "the same version again writes nothing")

	// Another sender's snapshot neither sets it nor removes the agent's.
	send("proxmox", "collect-proxmox/v0.1.53", host("app01", "u-1"))
	v, src = version(old)
	assert.Equal(t, "0.1.39", v)
	assert.Equal(t, "agent", src)
	other := send("ansible-facts", "python-requests/2.32", host("db01", "u-3")).Items[0].CIID
	v, _ = version(other)
	assert.Empty(t, v)

	// An item that sends the key itself wins over its User-Agent.
	own := host("app03", "u-4")
	own.Observed = map[string]json.RawMessage{"agent_version": j(`"0.2.0"`)}
	id := send("agent", "ngcdb-agent/v0.1.53", own).Items[0].CIID
	v, _ = version(id)
	assert.Equal(t, "0.2.0", v)

	// The example policy: only app01 is behind.
	_, file, _, _ := runtime.Caller(0)
	defs, err := policy.LoadPaths(filepath.Join(filepath.Dir(file), "..", "..", "examples", "policies", "agent-coverage.yaml"))
	require.NoError(t, err)
	for _, d := range defs {
		if d.Name == "agent-up-to-date" {
			_, _, err := st.PutPolicy(ctx, store.Actor{Name: "token:test", Source: "api"}, d)
			require.NoError(t, err)
		}
	}
	res, err := st.Compliance(ctx, []string{"agent-up-to-date"}, time.Now())
	require.NoError(t, err)
	require.Len(t, res, 1)
	assert.Equal(t, 3, res[0].Checked)
	require.Len(t, res[0].Failures, 1)
	assert.Equal(t, "app01", res[0].Failures[0].CI.Name)
}

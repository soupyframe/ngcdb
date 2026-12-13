// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// TestPlacementProposals: services hosts report that no component claims
// are proposed by name, dismissed for good or on one host, and taken back.
func TestPlacementProposals(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "token:admin", Source: "api"}
	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok)
	pack, err := schema.LoadPaths(filepath.Join(filepath.Dir(file), "..", "..", "schema-packs", "infra"))
	require.NoError(t, err)
	for _, ct := range pack.CITypes {
		_, _, err := st.PutCIType(ctx, admin, ct, false)
		require.NoError(t, err)
	}
	for _, rt := range pack.RelationshipTypes {
		_, _, err := st.PutRelationshipType(ctx, admin, rt, false)
		require.NoError(t, err)
	}
	agent := store.Actor{Name: "token:agent", Source: "agent"}
	svc := `{"name": "postgresql.service", "display_name": "PostgreSQL", "process": "postgres", "listen_ports": [5432]}`
	ids := map[string]string{}
	for _, h := range []struct{ name, services, status string }{
		{"db01", `[` + svc + `, {"name": "zabbix-agent2.service", "process": "zabbix_agent2"}]`, ""},
		{"db02", `[` + svc + `, {"name": "zabbix-agent2.service", "process": "zabbix_agent2"}]`, ""},
		{"old01", `[` + svc + `]`, store.StatusRetired},
	} {
		c, err := st.CreateCI(ctx, agent, store.NewCI{Type: "vm", Name: h.name,
			Intended: map[string]json.RawMessage{"environment": json.RawMessage(`"prod"`)},
			Observed: map[string]json.RawMessage{"services": json.RawMessage(h.services)}})
		require.NoError(t, err)
		if h.status != "" {
			status := h.status
			_, err := st.UpdateCI(ctx, admin, c.ID, store.CIPatch{Status: &status})
			require.NoError(t, err)
		}
		ids[h.name] = c.ID
	}

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}
	get := func(path string) store.Proposals {
		t.Helper()
		var out store.Proposals
		c.ok(http.StatusOK, "GET", path, nil, &out)
		return out
	}
	byKey := func(p store.Proposals) map[string]store.PlacementProposal {
		out := map[string]store.PlacementProposal{}
		for _, x := range p.Proposals {
			out[x.Key] = x
		}
		return out
	}

	got := byKey(get("/api/proposals"))
	require.Len(t, got, 2)
	pg := got["application/postgresql.service"]
	require.Len(t, pg.Hosts, 2, "the retired host is left out")
	assert.Equal(t, "db01", pg.Hosts[0].Name)
	assert.Equal(t, "PostgreSQL", pg.DisplayName)
	assert.JSONEq(t, `"prod"`, string(pg.Hosts[0].Environment))
	assert.JSONEq(t, svc, string(pg.Hosts[0].Entry))
	assert.Empty(t, pg.Components)

	// A component placed on db01 claims it there; db02 is then proposed as
	// one more host of it.
	orders, err := st.CreateCI(ctx, admin, store.NewCI{Type: "application", Name: "Orders DB",
		Intended: map[string]json.RawMessage{"services": json.RawMessage(`["postgresql.service"]`), "environment": json.RawMessage(`"prod"`)}})
	require.NoError(t, err)
	_, _, err = st.PutRelationship(ctx, admin, store.NewRelationship{Type: "deployed_on", FromCI: orders.ID, ToCI: ids["db01"], Kind: schema.Intended}, false)
	require.NoError(t, err)
	pg = byKey(get("/api/proposals"))["application/postgresql.service"]
	require.Len(t, pg.Hosts, 1)
	assert.Equal(t, "db02", pg.Hosts[0].Name)
	require.Len(t, pg.Components, 1)
	assert.Equal(t, "Orders DB", pg.Components[0].Name)
	assert.JSONEq(t, `"prod"`, string(pg.Components[0].Environment), "its environment, to tell same-named ones apart")

	// One host's proposals.
	one := get("/api/proposals?ci=" + ids["db01"])
	require.Len(t, one.Proposals, 1)
	assert.Equal(t, "application/zabbix-agent2.service", one.Proposals[0].Key)

	// Dismiss the agent everywhere; dismissing again changes nothing.
	var d store.Dismissal
	c.ok(http.StatusCreated, "POST", "/api/dismissals", map[string]any{"queue": "placement", "key": "application/zabbix-agent2.service",
		"note": "monitoring agent, not a component", "source": "ui"}, &d)
	c.ok(http.StatusOK, "POST", "/api/dismissals", map[string]any{"queue": "placement", "key": "application/zabbix-agent2.service"}, nil)
	// And postgres on db02 only.
	var d2 store.Dismissal
	c.ok(http.StatusCreated, "POST", "/api/dismissals", map[string]any{"queue": "placement", "key": pg.Hosts[0].Key, "ci_id": ids["db02"]}, &d2)
	all := get("/api/proposals")
	assert.Empty(t, all.Proposals)
	assert.Equal(t, 3, all.Dismissed)

	var list []store.Dismissal
	c.ok(http.StatusOK, "GET", "/api/dismissals?queue=placement", nil, &list)
	assert.Len(t, list, 2)

	// Taken back: proposed again; the history keeps both writes.
	c.ok(http.StatusNoContent, "DELETE", "/api/dismissals/"+d2.ID+"?source=ui", nil, nil)
	assert.Len(t, get("/api/proposals").Proposals, 1)
	var hist []store.Change
	c.ok(http.StatusOK, "GET", "/api/cis/"+ids["db02"]+"/history", nil, &hist)
	require.NotEmpty(t, hist)
	assert.Equal(t, store.EntityDismissal, hist[0].Entity)
	assert.Equal(t, store.OpDelete, hist[0].Op)

	var page store.AuditPage
	c.ok(http.StatusOK, "GET", "/api/audit-log?entity=dismissal", nil, &page)
	assert.Len(t, page.Changes, 3)

	// A pattern hides by name or display name, on every host, ignoring case.
	var pat store.Dismissal
	c.ok(http.StatusCreated, "POST", "/api/dismissals", map[string]any{"queue": "placement", "key": "application/PostgreSQL*"}, &pat)
	assert.Equal(t, "application/postgresql*", pat.Key)
	all = get("/api/proposals")
	assert.Empty(t, all.Proposals)
	c.ok(http.StatusNoContent, "DELETE", "/api/dismissals/"+pat.ID, nil, nil)
	for _, bad := range []string{"application/*", "application/pg*@" + ids["db01"], "postgresql.service"} {
		code, b := c.do("POST", "/api/dismissals", map[string]any{"queue": "placement", "key": bad})
		assert.Equal(t, http.StatusUnprocessableEntity, code, "%s: %s", bad, b)
	}

	// Bad input.
	code, b := c.do("POST", "/api/dismissals", map[string]any{"queue": "Bad Queue", "key": ""})
	assert.Equal(t, http.StatusUnprocessableEntity, code, "%s", b)
	code, _ = c.do("GET", "/api/proposals?type=application", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	code, _ = c.do("GET", "/api/proposals?ci=00000000-0000-4000-8000-000000000000", nil)
	assert.Equal(t, http.StatusNotFound, code)
	code, _ = c.do("DELETE", "/api/dismissals/"+d2.ID, nil)
	assert.Equal(t, http.StatusNotFound, code)
}

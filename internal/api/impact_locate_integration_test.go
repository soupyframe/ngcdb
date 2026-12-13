// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// TestImpactLocate checks GET /api/impact with the start given as a
// monitoring system knows it: a name or FQDN, an address, or an address
// and port.
func TestImpactLocate(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "token:admin", Source: "api"}
	agent := store.Actor{Name: "token:agent", Source: "agent"}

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

	ids := map[string]string{}
	mk := func(typ, name string, observed map[string]any) {
		c, err := st.CreateCI(ctx, admin, store.NewCI{Type: typ, Name: name})
		require.NoError(t, err)
		ids[typ+"/"+name] = c.ID
		if len(observed) > 0 {
			vals := map[string]json.RawMessage{}
			for k, v := range observed {
				b, err := json.Marshal(v)
				require.NoError(t, err)
				vals[k] = b
			}
			_, err := st.SetAttributes(ctx, agent, c.ID, schema.Observed, vals)
			require.NoError(t, err)
		}
	}
	mk("server", "hv-01", map[string]any{"fqdn": "hv-01.example.local"})
	mk("vm", "db01", map[string]any{"fqdn": "db01.example.local", "ip_addresses": []string{"192.0.2.11"}})
	mk("vm", "web01", map[string]any{"ip_addresses": []string{"192.0.2.12"}})
	mk("vm", "old01", nil)
	mk("server", "dup", nil)
	mk("vm", "dup", nil)
	mk("endpoint", "db01:5432", map[string]any{"endpoint_ref": "db01/tcp/5432", "protocol": "tcp", "port": 5432})
	mk("endpoint", "db01:22", map[string]any{"endpoint_ref": "db01/tcp/22", "protocol": "tcp", "port": 22})
	mk("application", "pg-main", map[string]any{"processes": []string{"postgres"}})
	rel := func(typ, from, to string) {
		_, _, err := st.PutRelationship(ctx, admin, store.NewRelationship{Type: typ, FromCI: ids[from], ToCI: ids[to], Kind: schema.Intended}, false)
		require.NoError(t, err)
	}
	rel("runs_on", "vm/db01", "server/hv-01")
	rel("runs_on", "vm/web01", "server/hv-01")
	rel("listens_on", "endpoint/db01:5432", "vm/db01")
	rel("listens_on", "endpoint/db01:22", "vm/db01")
	rel("deployed_on", "application/pg-main", "vm/db01")
	retired := "retired"
	_, err = st.UpdateCI(ctx, admin, ids["vm/old01"], store.CIPatch{Status: &retired})
	require.NoError(t, err)

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}

	start := func(q string) string {
		t.Helper()
		var res store.ImpactResult
		c.ok(http.StatusOK, http.MethodGet, "/api/impact?"+q, nil, &res)
		require.Len(t, res.Start, 1, q)
		return res.Start[0].Type + "/" + res.Start[0].Name
	}
	assert.Equal(t, "server/hv-01", start("name=hv-01"))
	assert.Equal(t, "vm/db01", start("name=DB01.example.local"), "by FQDN, ignoring case")
	assert.Equal(t, "application/pg-main", start("name=postgres"), "by x-ngcdb-name-keys")
	assert.Equal(t, "server/dup", start("name=dup&type=server"))
	assert.Equal(t, "vm/db01", start("address=192.0.2.11"))
	assert.Equal(t, "vm/db01", start("address=192.0.2.11&type=vm"))
	assert.Equal(t, "endpoint/db01:5432", start("address=192.0.2.11&type=endpoint&match.port=5432"))
	assert.Equal(t, "endpoint/db01:5432", start("address=192.0.2.11&type=endpoint&match.port=5432&match.protocol=tcp"))

	// The impact itself is the same as by ID: hv-01 down takes its VMs.
	var res store.ImpactResult
	c.ok(http.StatusOK, http.MethodGet, "/api/impact?name=hv-01.example.local&depth=1", nil, &res)
	var got []string
	for _, x := range res.Impacted {
		got = append(got, x.CI.Name)
	}
	assert.ElementsMatch(t, []string{"db01", "web01"}, got)

	// Ports go down with their host: left out of the answer and its
	// summary unless asked for (details=include).
	names := func(q string) ([]string, map[string]int) {
		t.Helper()
		var res store.ImpactResult
		c.ok(http.StatusOK, http.MethodGet, "/api/impact?"+q, nil, &res)
		var out []string
		for _, x := range res.Impacted {
			out = append(out, x.CI.Type+"/"+x.CI.Name)
		}
		return out, res.Summary.ByType
	}
	got, byType := names("name=hv-01")
	assert.ElementsMatch(t, []string{"vm/db01", "vm/web01", "application/pg-main"}, got)
	assert.NotContains(t, byType, "endpoint")
	got, byType = names("name=hv-01&details=include")
	assert.Contains(t, got, "endpoint/db01:5432")
	assert.Equal(t, 2, byType["endpoint"])
	got, _ = names("name=hv-01&details=omit")
	assert.NotContains(t, got, "endpoint/db01:22")
	var cr store.ImpactResult
	c.ok(http.StatusOK, http.MethodGet, "/api/cis/"+ids["vm/db01"]+"/impact", nil, &cr)
	require.Len(t, cr.Impacted, 1)
	assert.Equal(t, "pg-main", cr.Impacted[0].CI.Name)
	c.ok(http.StatusUnprocessableEntity, http.MethodGet, "/api/impact?name=hv-01&details=yes", nil, nil)

	type errBody struct {
		Error   string   `json:"error"`
		Details []string `json:"details"`
	}
	fails := func(want int, q string) errBody {
		t.Helper()
		code, b := c.do(http.MethodGet, "/api/impact?"+q, nil)
		require.Equal(t, want, code, "%s: %s", q, b)
		var e errBody
		require.NoError(t, json.Unmarshal(b, &e))
		return e
	}
	e := fails(http.StatusConflict, "name=dup")
	assert.Equal(t, []string{"server/dup", "vm/dup"}, e.Details)
	e = fails(http.StatusConflict, "address=192.0.2.11&type=endpoint")
	assert.ElementsMatch(t, []string{"endpoint/db01:22", "endpoint/db01:5432"}, e.Details)
	fails(http.StatusNotFound, "name=nothing")
	fails(http.StatusNotFound, "name=old01")
	fails(http.StatusNotFound, "address=198.51.100.1")
	fails(http.StatusNotFound, "address=192.0.2.11&type=endpoint&match.port=8080")
	for _, q := range []string{
		"ci=" + ids["vm/db01"] + "&name=db01",
		"name=db01&match.port=1",
		"address=192.0.2.11&match.port=5432",
		"address=192.0.2.11&type=endpoint&match.nope=1",
		"address=not-an-ip",
		"name=db01&type=bogus",
		"name=db01&address=192.0.2.11",
		"name=a&name=b",
		"type=vm",
		"name=db01&colour=red",
	} {
		fails(http.StatusUnprocessableEntity, q)
	}
	// Spaces and the like arrive encoded, as from a webhook script.
	assert.Equal(t, "vm/db01", start("name="+url.QueryEscape("db01")))
}

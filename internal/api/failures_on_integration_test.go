// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/impact"
	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// TestFailuresOnOneHost checks a service stopped on one host
// and a closed port: both count as that member of the application's
// deployed_on group being down, not the host, not the application.
func TestFailuresOnOneHost(t *testing.T) {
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
	// "Orders DB" (service postgresql.service) runs on db01 and db02,
	// "Reports DB" (the same service) on db03; the orders service depends
	// on the first. Each host has an endpoint on 5432; "lone" is placed
	// nowhere, "web" on db01 beside Orders DB.
	ids := map[string]string{}
	for _, c := range []struct{ typ, name, intended, observed string }{
		{"vm", "db01", "", `{"fqdn": "db01.example.local", "ip_addresses": ["192.0.2.11"]}`},
		{"vm", "db02", "", `{"fqdn": "db02.example.local", "ip_addresses": ["192.0.2.12"]}`},
		{"vm", "db03", "", ""},
		{"application", "Orders DB", `{"services": ["postgresql.service"]}`, ""},
		{"application", "Reports DB", `{"services": ["postgresql.service"]}`, ""},
		{"application", "web", "", ""},
		{"application", "lone", "", ""},
		{"service", "orders", "", ""},
		{"endpoint", "db01/5432", "", `{"endpoint_ref": "db01.example.local/tcp/5432", "protocol": "tcp", "port": 5432}`},
		{"endpoint", "db02/5432", "", `{"endpoint_ref": "db02.example.local/tcp/5432", "protocol": "tcp", "port": 5432}`},
		{"endpoint", "db01/9999", "", `{"endpoint_ref": "db01.example.local/tcp/9999", "protocol": "tcp", "port": 9999}`},
	} {
		n := store.NewCI{Type: c.typ, Name: c.name}
		for s, m := range map[string]*map[string]json.RawMessage{c.intended: &n.Intended, c.observed: &n.Observed} {
			if s != "" {
				require.NoError(t, json.Unmarshal([]byte(s), m))
			}
		}
		ci, err := st.CreateCI(ctx, admin, n)
		require.NoError(t, err, c.name)
		ids[c.name] = ci.ID
	}
	for _, e := range [][3]string{
		{"deployed_on", "Orders DB", "db01"}, {"deployed_on", "Orders DB", "db02"},
		{"deployed_on", "Reports DB", "db03"}, {"deployed_on", "web", "db01"},
		{"depends_on", "orders", "Orders DB"},
		{"listens_on", "db01/5432", "db01"}, {"listens_on", "db02/5432", "db02"}, {"listens_on", "db01/9999", "db01"},
		{"exposed_by", "db01/5432", "Orders DB"}, {"exposed_by", "db02/5432", "Orders DB"},
	} {
		_, _, err := st.PutRelationship(ctx, admin, store.NewRelationship{Type: e[0], FromCI: ids[e[1]], ToCI: ids[e[2]], Kind: schema.Observed}, false)
		require.NoError(t, err, e)
	}
	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}
	const url = "/api/failures/zabbix"
	entry := func(s string) map[string]any {
		t.Helper()
		var v map[string]any
		require.NoError(t, json.Unmarshal([]byte(s), &v))
		return v
	}
	report := func(s string) failureResponse {
		t.Helper()
		var r failureResponse
		c.ok(200, "POST", url, map[string]any{"down": []any{entry(s)}}, &r)
		return r
	}
	impacts := func(r *impact.Response) map[string]string {
		t.Helper()
		require.NotNil(t, r)
		out := map[string]string{}
		for _, a := range r.Impacted {
			out[a.CI.Name] = a.Impact
		}
		return out
	}
	groups := func(r *impact.Response) []impact.Group {
		t.Helper()
		for _, a := range r.Impacted {
			if a.CI.Name == "Orders DB" {
				return a.Groups
			}
		}
		t.Fatal("Orders DB not impacted")
		return nil
	}

	// A service stopped on one of two hosts: degraded, the host untouched.
	r := report(`{"ref": "e1", "name": "PostgreSQL.service", "on": {"name": "db01.example.local"}}`)
	require.NotNil(t, r.Down[0].CI, "%+v", r.Down[0])
	assert.Equal(t, "Orders DB", r.Down[0].CI.Name, "the one on that host, not Reports DB")
	assert.Equal(t, "db01", r.Down[0].On.Name)
	assert.Equal(t, map[string]string{"Orders DB": impact.Degraded, "orders": impact.Degraded}, impacts(r.Impact))
	assert.Equal(t, []impact.Group{{Relationship: "deployed_on", Members: 2, Down: 1}}, groups(r.Impact))
	require.Len(t, r.Impact.Members, 1)
	assert.Equal(t, "Orders DB", r.Impact.Members[0].CI.Name)
	assert.Equal(t, "db01", r.Impact.Members[0].On.Name)
	assert.Equal(t, "Orders DB", r.Impact.Start[0].Name)
	assert.Equal(t, impact.Via{Relationship: "deployed_on", CI: ids["db01"]}, r.Impact.Impacted[0].Via)
	var list struct {
		Failures []store.HeldFailure `json:"failures"`
	}
	c.ok(200, "GET", "/api/failures", nil, &list)
	require.Len(t, list.Failures, 1)
	assert.Equal(t, "db01", list.Failures[0].On.Name)

	// Then the port closes on the other: the last member is gone.
	r = report(`{"ref": "e2", "address": "192.0.2.12", "type": "endpoint", "match": {"port": 5432}}`)
	assert.Equal(t, impact.Full, impacts(r.Impact)["Orders DB"])
	assert.NotContains(t, impacts(r.Impact), "db02")
	assert.Equal(t, "db02/5432", r.Impact.Start[0].Name)
	require.Len(t, r.Impact.Members, 1)
	assert.Equal(t, "db02", r.Impact.Members[0].On.Name)
	assert.Equal(t, impact.Via{Relationship: "exposes", CI: ids["db02/5432"]}, r.Impact.Impacted[0].Via)
	require.Len(t, r.Impact.Assumed, 1)
	assert.Equal(t, "e1", r.Impact.Assumed[0].Ref)
	assert.Equal(t, "db01", r.Impact.Assumed[0].On.Name)

	// Both held: the other's answer says the port was counted, and the host
	// going too says the application was already down. GET asks the same.
	var ans impact.Response
	c.ok(200, "GET", "/api/impact?name=postgresql.service&on.name=db01", nil, &ans)
	assert.Equal(t, impact.Full, impacts(&ans)["Orders DB"])
	require.Len(t, ans.Assumed, 1)
	assert.Equal(t, "db02/5432", ans.Assumed[0].CI.Name)
	assert.Nil(t, ans.Assumed[0].On)
	ans = impact.Response{}
	c.ok(200, "GET", "/api/impact?name=postgresql.service&on.address=192.0.2.11&on.type=vm&failures=ignore", nil, &ans)
	assert.Equal(t, impact.Degraded, impacts(&ans)["Orders DB"])
	ans = impact.Response{}
	c.ok(200, "GET", "/api/cis/"+ids["db01"]+"/impact", nil, &ans)
	for _, a := range ans.Impacted {
		assert.Equal(t, a.CI.Name == "Orders DB", a.AlreadyDown, a.CI.Name)
	}
	// A filter that hides the edges follows none of them.
	ans = impact.Response{}
	c.ok(200, "GET", "/api/cis/"+ids["db02/5432"]+"/impact?kind=intended&failures=ignore", nil, &ans)
	assert.Empty(t, ans.Impacted)
	ans = impact.Response{}
	c.ok(200, "GET", "/api/cis/"+ids["db01/9999"]+"/impact", nil, &ans)
	assert.Empty(t, ans.Impacted, "a port no application exposes")
	assert.Empty(t, ans.Members)

	// Refresh; the same problem named by CI ids (a resync) is the same report.
	r = report(`{"ref": "e1", "ci": "` + ids["Orders DB"] + `", "on": {"ci": "` + ids["db01"] + `"}}`)
	assert.Equal(t, store.FailureCounts{Refreshed: 1}, r.Counts)
	// The whole application is another report; up with the host clears only
	// the one there, up without it every report of the application.
	r = report(`{"ref": "e3", "ci": "` + ids["Orders DB"] + `"}`)
	assert.Equal(t, store.FailureCounts{Added: 1}, r.Counts)
	assert.Equal(t, 3, r.Held)
	var res failureResponse
	c.ok(200, "POST", url, map[string]any{"up": []any{entry(`{"name": "Orders DB", "on": {"name": "db02"}}`)}}, &res)
	assert.Equal(t, 0, res.Counts.Cleared, "nothing of it was reported on db02 itself")
	c.ok(200, "POST", url, map[string]any{"up": []any{entry(`{"name": "Orders DB", "on": {"name": "db01"}}`)}}, &res)
	assert.Equal(t, 1, res.Counts.Cleared)
	report(`{"ref": "e1", "name": "postgresql.service", "on": {"name": "db01"}}`)
	c.ok(200, "POST", url, map[string]any{"up": []any{entry(`{"name": "Orders DB"}`)}}, &res)
	assert.Equal(t, 2, res.Counts.Cleared)

	// A resync keeps what it lists, member by member.
	report(`{"ref": "e1", "name": "postgresql.service", "on": {"name": "db01"}}`)
	c.ok(200, "PUT", url, map[string]any{"down": []any{
		entry(`{"ref": "e1", "name": "postgresql.service", "on": {"name": "db02"}}`),
		entry(`{"ref": "e9", "name": "postgresql.service", "on": {"name": "db03"}}`),
	}}, &res)
	assert.Equal(t, store.FailureCounts{Added: 2, Cleared: 2}, res.Counts, "e1 on db01 and the port are gone")
	c.ok(200, "PUT", url, map[string]any{"down": []any{entry(`{"ref": "e1", "name": "postgresql.service", "on": {"name": "db02"}}`)}}, &res)
	assert.Equal(t, store.FailureCounts{Refreshed: 1, Cleared: 1}, res.Counts)

	// A failure on a retired host stops counting.
	code, body := c.do("DELETE", "/api/cis/"+ids["db02"], nil)
	require.Less(t, code, 300, string(body))
	c.ok(200, "GET", "/api/failures", nil, &list)
	assert.Empty(t, list.Failures)

	// An application placed nowhere is down with its only known instance.
	r = report(`{"ref": "e5", "name": "lone", "on": {"name": "db01"}}`)
	assert.Equal(t, map[string]string{"lone": impact.Full}, impacts(r.Impact))

	// Not found: the result says whether the host or the service is unknown.
	for _, tc := range []struct{ entry, reason, on string }{
		{`{"name": "nosuch.service", "on": {"name": "db01"}}`, "no_ci", "db01"},
		{`{"name": "web", "on": {"name": "nosuch"}}`, "no_ci", ""},
		{`{"name": "web", "on": {"name": "db03"}}`, "no_target", "db03"},
		{`{"ci": "` + ids["web"] + `", "on": {"name": "db03"}}`, "no_target", "db03"},
	} {
		r := report(tc.entry)
		assert.Equal(t, tc.reason, r.Down[0].Reason, tc.entry)
		assert.Nil(t, r.Down[0].CI, tc.entry)
		assert.Nil(t, r.Impact, tc.entry)
		if tc.on == "" {
			assert.Nil(t, r.Down[0].On, tc.entry)
		} else if assert.NotNil(t, r.Down[0].On, tc.entry) {
			assert.Equal(t, tc.on, r.Down[0].On.Name, tc.entry)
		}
	}
	code, body = c.do("GET", "/api/impact?name=nosuch.service&on.name=db01", nil)
	assert.Equal(t, 404, code)
	assert.Contains(t, string(body), "on vm/db01")
	code, body = c.do("GET", "/api/impact?name=web&on.name=nosuch", nil)
	assert.Equal(t, 404, code)
	assert.Contains(t, string(body), "on: no CI matches")

	// Malformed.
	for _, bad := range []string{
		`{"on": {"name": "db01"}}`,
		`{"name": "web", "on": {}}`,
		`{"name": "web", "on": {"ci": "x"}}`,
		`{"address": "192.0.2.11", "on": {"name": "db01"}}`,
		`{"name": "db03", "type": "vm", "on": {"name": "db01"}}`,
		`{"ci": "` + ids["orders"] + `", "on": {"name": "db01"}}`,
		`{"name": "web", "type": "nosuch", "on": {"name": "db01"}}`,
	} {
		code, body := c.do("POST", url, map[string]any{"down": []any{entry(bad)}})
		assert.Equal(t, 422, code, "%s: %s", bad, body)
	}
	for _, bad := range []string{
		"/api/impact?on.name=db01",
		"/api/impact?ci=" + ids["web"] + "," + ids["lone"] + "&on.name=db01",
		"/api/impact?name=web&on.host=db01",
		"/api/impact?name=web&on.name=db01&on.name=db03",
	} {
		code, body := c.do("GET", bad, nil)
		assert.Equal(t, 422, code, "%s: %s", bad, body)
	}
}

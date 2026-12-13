// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/impact"
	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

type failureResponse struct {
	Source string              `json:"source"`
	Counts store.FailureCounts `json:"counts"`
	Down   []api.FailureResult `json:"down"`
	Up     []api.FailureResult `json:"up"`
	Impact *impact.Response    `json:"impact"`
	Held   int                 `json:"held"`
	Storm  *api.FailureStorm   `json:"storm"`
}

// TestReportedFailures checks that failures an NMS reports are held
// (no history), counted by impact answers so the second node of a pair
// takes what it serves down, cleared by up, a resync or their lease, and a
// report token can do that and ask for impact only.
func TestReportedFailures(t *testing.T) {
	ctx := context.Background()
	st, dsn := storetest.New(t)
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
	// hv-01 hosts app01, hv-02 hosts app02; payments-api runs on both, and
	// the payments service depends on it.
	ids := map[string]string{}
	for _, c := range []struct{ typ, name string }{
		{"server", "hv-01"}, {"server", "hv-02"}, {"vm", "app01"}, {"vm", "app02"},
		{"application", "payments-api"}, {"service", "payments"},
	} {
		ci, err := st.CreateCI(ctx, admin, store.NewCI{Type: c.typ, Name: c.name})
		require.NoError(t, err)
		ids[c.name] = ci.ID
	}
	for _, e := range [][3]string{
		{"runs_on", "app01", "hv-01"}, {"runs_on", "app02", "hv-02"},
		{"deployed_on", "payments-api", "app01"}, {"deployed_on", "payments-api", "app02"},
		{"depends_on", "payments", "payments-api"},
	} {
		_, _, err := st.PutRelationship(ctx, admin, store.NewRelationship{Type: e[0], FromCI: ids[e[1]], ToCI: ids[e[2]], Kind: schema.Intended}, false)
		require.NoError(t, err)
	}
	changesBefore := changeCount(t, dsn)

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}
	affected := func(r impact.Response, name string) impact.Affected {
		t.Helper()
		for _, a := range r.Impacted {
			if a.CI.Name == name {
				return a
			}
		}
		t.Fatalf("%s not impacted", name)
		return impact.Affected{}
	}

	// The first node fails: degraded, nothing assumed.
	var res failureResponse
	res = failureResponse{}
	c.ok(200, "POST", "/api/failures/zabbix", map[string]any{"down": []any{
		map[string]any{"ref": "e1", "name": "hv-02", "type": "server"},
	}}, &res)
	assert.Equal(t, store.FailureCounts{Added: 1}, res.Counts)
	assert.Equal(t, 1, res.Held)
	require.NotNil(t, res.Down[0].CI)
	assert.Equal(t, ids["hv-02"], res.Down[0].CI.ID)
	require.NotNil(t, res.Impact)
	assert.Equal(t, impact.Degraded, affected(*res.Impact, "payments-api").Impact)
	assert.Empty(t, res.Impact.Assumed)

	// The second node fails: the pair is down, because of the first.
	res = failureResponse{}
	c.ok(200, "POST", "/api/failures/zabbix", map[string]any{"down": []any{
		map[string]any{"ref": "e2", "ci": ids["hv-01"]},
	}}, &res)
	assert.Equal(t, 2, res.Held)
	pa := affected(*res.Impact, "payments-api")
	assert.Equal(t, impact.Full, pa.Impact, "the second node of the pair")
	assert.Equal(t, []impact.Group{{Relationship: "deployed_on", Members: 2, Down: 2}}, pa.Groups)
	assert.False(t, pa.AlreadyDown)
	require.Len(t, res.Impact.Assumed, 1)
	assert.Equal(t, "hv-02", res.Impact.Assumed[0].CI.Name)
	assert.Equal(t, "zabbix", res.Impact.Assumed[0].Source)
	assert.Equal(t, "e1", res.Impact.Assumed[0].Ref)

	// GET /api/impact counts them too, unless told to ignore them.
	var ans impact.Response
	c.ok(200, "GET", "/api/impact?name=hv-01&type=server", nil, &ans)
	assert.Equal(t, impact.Full, affected(ans, "payments-api").Impact)
	c.ok(200, "GET", "/api/impact?name=hv-01&type=server&failures=ignore", nil, &ans)
	assert.Equal(t, impact.Degraded, affected(ans, "payments-api").Impact)
	assert.Empty(t, ans.Assumed)
	code, _ := c.do("GET", "/api/impact?name=hv-01&failures=maybe", nil)
	assert.Equal(t, 422, code)
	code, _ = c.do("GET", "/api/path?from="+ids["hv-01"]+"&to="+ids["app01"]+"&failures=ignore", nil)
	assert.Equal(t, 422, code, "only impact takes failures")

	// Something held failures had already taken down is marked.
	c.ok(200, "GET", "/api/cis/"+ids["app01"]+"/impact", nil, &ans)
	pa = affected(ans, "payments-api")
	assert.True(t, pa.AlreadyDown, "hv-01 and hv-02 both down already took it down")
	assert.Equal(t, 1, ans.Summary.AlreadyDown, "payments-api; the service only degrades through depends_on")

	// Reporting again refreshes, and adds nothing.
	res = failureResponse{}
	c.ok(200, "POST", "/api/failures/zabbix", map[string]any{"down": []any{
		map[string]any{"ref": "e2", "name": "hv-01"},
	}}, &res)
	assert.Equal(t, store.FailureCounts{Refreshed: 1}, res.Counts)
	assert.False(t, affected(*res.Impact, "payments-api").AlreadyDown, "the failure asked about is never assumed")

	// What is held; a second source reporting the same CI is its own report.
	res = failureResponse{}
	c.ok(200, "POST", "/api/failures/other-nms", map[string]any{"down": []any{map[string]any{"name": "hv-01"}}}, &res)
	var list struct {
		Failures []store.HeldFailure `json:"failures"`
	}
	c.ok(200, "GET", "/api/failures", nil, &list)
	require.Len(t, list.Failures, 3)
	assert.Equal(t, "hv-02", list.Failures[0].CI.Name, "oldest first")
	assert.WithinDuration(t, time.Now().Add(store.DefaultFailureLease), list.Failures[0].ExpiresAt, time.Minute)
	c.ok(200, "GET", "/api/failures?source=zabbix", nil, &list)
	assert.Len(t, list.Failures, 2)

	// Unknown names are listed, not held; malformed entries are refused.
	res = failureResponse{}
	c.ok(200, "POST", "/api/failures/zabbix", map[string]any{"down": []any{map[string]any{"ref": "e9", "name": "no-such-host"}}}, &res)
	assert.Equal(t, "no_ci", res.Down[0].Reason)
	assert.Nil(t, res.Down[0].CI)
	assert.Nil(t, res.Impact)
	assert.Equal(t, 2, res.Held)
	code, _ = c.do("POST", "/api/failures/zabbix", map[string]any{"down": []any{map[string]any{"ref": "e9"}}})
	assert.Equal(t, 422, code, "down needs a CI")
	code, _ = c.do("POST", "/api/failures/Bad!", map[string]any{"down": []any{}})
	assert.Equal(t, 422, code)
	code, _ = c.do("PUT", "/api/failures/zabbix", map[string]any{"down": []any{}, "up": []any{}})
	assert.Equal(t, 422, code, "a resync has no up")

	// Up by ref clears that problem, whatever it named.
	res = failureResponse{}
	c.ok(200, "POST", "/api/failures/zabbix", map[string]any{"up": []any{map[string]any{"ref": "e1"}}}, &res)
	assert.Equal(t, store.FailureCounts{Cleared: 1}, res.Counts)
	assert.Equal(t, 1, res.Held)
	c.ok(200, "GET", "/api/impact?name=hv-01&type=server", nil, &ans)
	assert.Equal(t, impact.Degraded, affected(ans, "payments-api").Impact, "hv-02 is up again")

	// A resync replaces the source's set.
	res = failureResponse{}
	c.ok(200, "PUT", "/api/failures/zabbix", map[string]any{"down": []any{map[string]any{"ref": "e5", "name": "app02"}}}, &res)
	assert.Equal(t, store.FailureCounts{Added: 1, Cleared: 1}, res.Counts)
	assert.Nil(t, res.Impact)
	res = failureResponse{}
	c.ok(200, "PUT", "/api/failures/zabbix", map[string]any{"down": []any{}}, &res)
	assert.Equal(t, store.FailureCounts{Cleared: 1}, res.Counts)
	assert.Equal(t, 0, res.Held)
	c.ok(200, "GET", "/api/failures", nil, &list)
	require.Len(t, list.Failures, 1, "the other source's report stays")
	assert.Equal(t, "other-nms", list.Failures[0].Source)

	// A lease that runs out drops the failure.
	_, err = st.ReportFailures(ctx, "short", []store.FailureReport{{CI: ids["hv-02"]}}, nil, 50*time.Millisecond)
	require.NoError(t, err)
	time.Sleep(100 * time.Millisecond)
	held, err := st.ListFailures(ctx, "short")
	require.NoError(t, err)
	assert.Empty(t, held)

	// None of it is history.
	assert.Equal(t, changesBefore, changeCount(t, dsn), "no change_log rows")
	got, err := st.GetCI(ctx, ids["hv-01"])
	require.NoError(t, err)
	assert.Equal(t, "active", got.Status)

	// A report token reports for its source and asks for impact, nothing else.
	for _, bad := range []store.TokenSpec{
		{Name: "x", Scopes: []string{store.ScopeReport}},
		{Name: "x", Scopes: []string{store.ScopeReport}, Grant: &store.Grant{Source: "zabbix", Types: []string{"vm"}}},
		{Name: "x", Scopes: []string{store.ScopeReport, store.ScopeRead}, Grant: &store.Grant{Source: "zabbix"}},
	} {
		_, err := st.IssueToken(ctx, admin, bad)
		_, isProblem := schema.AsProblems(err)
		assert.True(t, isProblem, "%+v: %v", bad, err)
	}
	secret, err := st.IssueToken(ctx, admin, store.TokenSpec{Name: "zabbix", Scopes: []string{store.ScopeReport}, Grant: &store.Grant{Source: "zabbix"}})
	require.NoError(t, err)
	as := func(method, path string, body any) int {
		t.Helper()
		var rd io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			require.NoError(t, err)
			rd = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, srv.URL+path, rd)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+secret)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		return resp.StatusCode
	}
	down := map[string]any{"down": []any{map[string]any{"name": "hv-01"}}}
	assert.Equal(t, 200, as("POST", "/api/failures/zabbix", down))
	assert.Equal(t, 200, as("PUT", "/api/failures/zabbix", map[string]any{"down": []any{}}))
	assert.Equal(t, 403, as("POST", "/api/failures/other-nms", down))
	assert.Equal(t, 200, as("GET", "/api/impact?name=hv-01", nil))
	assert.Equal(t, 200, as("GET", "/api/cis/"+ids["hv-01"]+"/impact", nil))
	assert.Equal(t, 200, as("GET", "/api/failures", nil))
	assert.Equal(t, 403, as("GET", "/api/cis", nil))
	assert.Equal(t, 403, as("POST", "/api/ingest/zabbix", map[string]any{"mode": "delta", "items": []any{}}))

	// A storm: past the limit of new reports a minute from one source,
	// reports are still held but carry no impact answer. Refreshing a
	// report already held doesn't count as new.
	stormy := httptest.NewServer(api.New(st, nil, api.WithFailureStorm(3)))
	t.Cleanup(stormy.Close)
	sc := client{t, stormy.URL}
	report := func(ref, name string) failureResponse {
		t.Helper()
		var r failureResponse
		sc.ok(200, "POST", "/api/failures/proxy-nms", map[string]any{"down": []any{
			map[string]any{"ref": ref, "name": name},
		}}, &r)
		return r
	}
	for i, name := range []string{"hv-01", "hv-02", "app01"} {
		r := report(name, name)
		assert.Nil(t, r.Storm, name)
		assert.NotNil(t, r.Impact, name)
		assert.Equal(t, i+1, r.Held)
	}
	r := report("hv-01", "hv-01")
	assert.Nil(t, r.Storm, "a refresh is not a new report")
	r = report("app02", "app02")
	require.NotNil(t, r.Storm)
	assert.Equal(t, api.FailureStorm{ReportsLastMinute: 4, Limit: 3}, *r.Storm)
	assert.Nil(t, r.Impact)
	assert.Equal(t, 4, r.Held, "held all the same")
	require.NotNil(t, r.Down[0].CI)
	assert.Equal(t, "app02", r.Down[0].CI.Name)
	// Other sources are counted apart; 0 turns the guard off.
	off := httptest.NewServer(api.New(st, nil, api.WithFailureStorm(0)))
	t.Cleanup(off.Close)
	var o failureResponse
	client{t, off.URL}.ok(200, "POST", "/api/failures/proxy-nms", map[string]any{"down": []any{
		map[string]any{"ref": "x", "name": "payments"},
	}}, &o)
	assert.Nil(t, o.Storm)
	assert.NotNil(t, o.Impact)
	res = failureResponse{}
	sc.ok(200, "POST", "/api/failures/zabbix", map[string]any{"down": []any{
		map[string]any{"ref": "e9", "name": "app02"},
	}}, &res)
	assert.Nil(t, res.Storm)
}

func changeCount(t *testing.T, dsn string) int {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	require.NoError(t, err)
	defer conn.Close(context.Background())
	var n int
	require.NoError(t, conn.QueryRow(context.Background(), `SELECT count(*) FROM change_log`).Scan(&n))
	return n
}

// SPDX-License-Identifier: Apache-2.0

//go:build integration

package impact_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/impact"
	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

func TestMain(m *testing.M) { storetest.Main(m) }

const token = "ngcdb_impact_contract_test_token_not_secret"

// TestExampleAgainstServer builds the estate the example describes on a
// real server with the infra pack, asks for the impact of hv-01 as a
// monitoring system would (by name), and checks that the answer validates
// against the published schema, decodes strictly into the Go types, and
// equals the example once CI ids are replaced by type/name.
//
// hv-01 hosts app01. payments-api runs on app01 and app02 (a redundant
// pair); billing-api on app01 alone. The billing service can't run without
// billing-api (depends_on with impact: full); payments only degrades.
//
// To regenerate the example after an intended change, set
// NGCDB_WRITE_IMPACT_EXAMPLE to a file path and copy the answer written
// there into schema/examples/response.json (indented).
func TestExampleAgainstServer(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	a := store.Actor{Name: "token:admin", Source: "api"}
	pack, err := schema.LoadPaths(filepath.Join("..", "schema-packs", "infra"))
	require.NoError(t, err)
	for _, ct := range pack.CITypes {
		_, _, err := st.PutCIType(ctx, a, ct, false)
		require.NoError(t, err)
	}
	for _, rt := range pack.RelationshipTypes {
		_, _, err := st.PutRelationshipType(ctx, a, rt, false)
		require.NoError(t, err)
	}
	ids := map[string]string{}
	for _, c := range []struct{ typ, name, owner string }{
		{"server", "hv-01", "team-platform"},
		{"server", "hv-02", "team-platform"},
		{"vm", "app01", "team-platform"},
		{"vm", "app02", "team-platform"},
		{"application", "payments-api", "team-payments"},
		{"application", "billing-api", "team-billing"},
		{"service", "payments", "team-payments"},
		{"service", "billing", "team-billing"},
	} {
		ci, err := st.CreateCI(ctx, a, store.NewCI{Type: c.typ, Name: c.name, Owner: c.owner})
		require.NoError(t, err)
		ids[c.name] = ci.ID
	}
	for _, e := range []struct{ typ, from, to, attrs string }{
		{"runs_on", "app01", "hv-01", ""},
		{"runs_on", "app02", "hv-02", ""},
		{"deployed_on", "payments-api", "app01", ""},
		{"deployed_on", "payments-api", "app02", ""},
		{"deployed_on", "billing-api", "app01", ""},
		{"depends_on", "payments", "payments-api", ""},
		{"depends_on", "billing", "billing-api", `{"impact": "full"}`},
	} {
		var attrs json.RawMessage
		if e.attrs != "" {
			attrs = json.RawMessage(e.attrs)
		}
		_, _, err := st.PutRelationship(ctx, a, store.NewRelationship{
			Type: e.typ, FromCI: ids[e.from], ToCI: ids[e.to], Kind: schema.Intended, Attributes: attrs,
		}, false)
		require.NoError(t, err, e)
	}
	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/impact?name=hv-01&type=server", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.StatusCode, string(raw))
	if path := os.Getenv("NGCDB_WRITE_IMPACT_EXAMPLE"); path != "" {
		require.NoError(t, os.WriteFile(path, raw, 0o644))
	}

	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	require.NoError(t, err)
	assert.NoError(t, compileSchema(t).Validate(v), string(raw))
	var got impact.Response
	decodeStrict(t, raw, &got) // a new response field must reach the Go types and the schema

	b, err := os.ReadFile(examplePath)
	require.NoError(t, err)
	var want impact.Response
	decodeStrict(t, b, &want)
	assert.Equal(t, byName(want), byName(got))

	// An application failed on one host, with another failure assumed,
	// fits the schema too (members and assumed[].on).
	_, err = st.ReportFailures(ctx, "nms", []store.FailureReport{{CI: ids["payments-api"], On: ids["app02"], Ref: "e1"}}, nil, store.DefaultFailureLease)
	require.NoError(t, err)
	req, err = http.NewRequest(http.MethodGet, srv.URL+"/api/impact?name=payments-api&on.name=app01", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	raw, err = io.ReadAll(res.Body)
	require.NoError(t, err)
	v, err = jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	require.NoError(t, err)
	assert.NoError(t, compileSchema(t).Validate(v), string(raw))
	var on impact.Response
	decodeStrict(t, raw, &on)
	require.Len(t, on.Members, 1)
	require.Len(t, on.Assumed, 1)
	assert.Equal(t, "app02", on.Assumed[0].On.Name)
	assert.Equal(t, 1, on.Summary.Full, "payments-api, its last member gone")
}

// byName replaces every CI id in r with "type/name", so answers from
// different databases compare equal.
func byName(r impact.Response) impact.Response {
	names := map[string]string{}
	key := func(c impact.CI) string { return c.Type + "/" + c.Name }
	for _, c := range r.Start {
		names[c.ID] = key(c)
	}
	for _, a := range r.Impacted {
		names[a.CI.ID] = key(a.CI)
	}
	out := impact.Response{Summary: r.Summary}
	for _, c := range r.Start {
		c.ID = names[c.ID]
		out.Start = append(out.Start, c)
	}
	for _, a := range r.Impacted {
		a.CI.ID = names[a.CI.ID]
		a.Via.CI = names[a.Via.CI]
		out.Impacted = append(out.Impacted, a)
	}
	out.Summary.Named = nil
	for _, n := range r.Summary.Named {
		n.ID = names[n.ID]
		out.Summary.Named = append(out.Summary.Named, n)
	}
	return out
}

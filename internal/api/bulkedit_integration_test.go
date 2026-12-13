// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

func TestBulkEdit(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "token:admin", Source: "api"}
	_, _, err = st.PutCIType(ctx, admin, schema.CIType{Name: "host", AttributeSchema: json.RawMessage(`{"type":"object","properties":{
		"environment": {"type": "string", "enum": ["prod", "dev"]},
		"role": {"type": "array", "items": {"type": "string"}}}}`)}, false)
	require.NoError(t, err)
	mk := func(name string) store.CI {
		c, err := st.CreateCI(ctx, admin, store.NewCI{Type: "host", Name: name, Tags: []string{"legacy"},
			Intended: map[string]json.RawMessage{"environment": json.RawMessage(`"dev"`)}})
		require.NoError(t, err)
		return c
	}
	app01, app02 := mk("app01"), mk("app02")

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}

	var out struct{ CIs []store.CI }
	c.ok(http.StatusOK, "PATCH", "/api/cis", map[string]any{"source": "ui", "changes": []map[string]any{
		{"id": app01.ID, "owner": "web team", "tags": []string{"legacy", "pci"}, "intended": map[string]any{"environment": "prod", "role": []string{"web"}}},
		{"id": app02.ID, "owner": "web team"},
	}}, &out)
	require.Len(t, out.CIs, 2)
	assert.Equal(t, app01.ID, out.CIs[0].ID)
	assert.Equal(t, "web team", out.CIs[0].Owner)
	assert.Equal(t, []string{"legacy", "pci"}, out.CIs[0].Tags)
	assert.JSONEq(t, `"prod"`, string(out.CIs[0].Attributes["environment"].Intended.Value))
	assert.Equal(t, "web team", out.CIs[1].Owner)

	var hist []store.Change
	c.ok(http.StatusOK, "GET", "/api/cis/"+app01.ID+"/history", nil, &hist)
	assert.Len(t, hist, 3, "create, the fields, the intended values")
	assert.Equal(t, "ui", hist[0].Source)

	// Sending the same again writes nothing.
	c.ok(http.StatusOK, "PATCH", "/api/cis", map[string]any{"source": "ui", "changes": []map[string]any{
		{"id": app02.ID, "owner": "web team"},
	}}, &out)
	c.ok(http.StatusOK, "GET", "/api/cis/"+app02.ID+"/history", nil, &hist)
	assert.Len(t, hist, 2)

	// One bad change and nothing is written, the CI named in the error.
	code, body := c.do("PATCH", "/api/cis", map[string]any{"changes": []map[string]any{
		{"id": app02.ID, "owner": "db team"},
		{"id": app01.ID, "intended": map[string]any{"environment": "moon"}},
	}})
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	assert.Contains(t, string(body), "app01: ")
	var got store.CI
	c.ok(http.StatusOK, "GET", "/api/cis/"+app02.ID, nil, &got)
	assert.Equal(t, "web team", got.Owner, "rolled back")

	code, _ = c.do("PATCH", "/api/cis", map[string]any{"changes": []map[string]any{{"id": "00000000-0000-4000-8000-000000000000", "owner": "x"}}})
	assert.Equal(t, http.StatusNotFound, code)
	code, _ = c.do("PATCH", "/api/cis", map[string]any{"changes": []map[string]any{{"id": app01.ID}, {"id": app01.ID}}})
	assert.Equal(t, http.StatusUnprocessableEntity, code, "a CI listed twice")
	code, _ = c.do("PATCH", "/api/cis", map[string]any{"changes": []map[string]any{}})
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	code, _ = c.do("PATCH", "/api/cis", map[string]any{"changes": []map[string]any{{"id": app01.ID, "colour": "red"}}})
	assert.Equal(t, http.StatusBadRequest, code, "unknown fields are rejected")
}

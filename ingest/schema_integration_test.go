// SPDX-License-Identifier: Apache-2.0

//go:build integration

package ingest_test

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

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

func TestMain(m *testing.M) { storetest.Main(m) }

const token = "ngcdb_ingest_contract_test_token_not_secret"

// TestExamplesAgainstServer sends the example request to a real server with
// the infra pack and checks that the responses validate against the
// published schema and match the example responses (apart from ids).
func TestExamplesAgainstServer(t *testing.T) {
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
	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	respSchema := compileSchema(t, "response.schema.json")

	post := func(body []byte) ingest.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/ingest/proxmox", bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, res.StatusCode, string(raw))
		v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		require.NoError(t, err)
		assert.NoError(t, respSchema.Validate(v), string(raw))
		var out ingest.Response
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields() // a new response field must reach the Go types and the schema
		require.NoError(t, d.Decode(&out), string(raw))
		return out
	}
	// like compares a real response with an example, ignoring generated ids.
	like := func(example string, got ingest.Response) {
		t.Helper()
		var want ingest.Response
		decodeStrict(t, filepath.Join("schema", "examples", example), &want)
		assert.Equal(t, want.Source, got.Source)
		assert.Equal(t, want.Mode, got.Mode)
		assert.Equal(t, want.Counts, got.Counts)
		assert.Equal(t, want.StaleSkipped, got.StaleSkipped)
		assert.Equal(t, want.Errors, got.Errors)
		require.Len(t, got.Items, len(want.Items))
		for i := range want.Items {
			assert.Equal(t, want.Items[i].Index, got.Items[i].Index)
			assert.Equal(t, want.Items[i].Result, got.Items[i].Result)
			assert.Equal(t, want.Items[i].CIID == "", got.Items[i].CIID == "")
		}
	}

	body, err := os.ReadFile(filepath.Join("schema", "examples", "request.json"))
	require.NoError(t, err)
	like("response.json", post(body))

	// The same snapshot with an invalid value on the vm: that item fails
	// alone, and stale marking is skipped.
	var req ingest.Request
	require.NoError(t, json.Unmarshal(body, &req))
	req.Items[1].Observed["power_state"] = json.RawMessage(`"on"`)
	bad, err := json.Marshal(req)
	require.NoError(t, err)
	like("response-partial.json", post(bad))
}

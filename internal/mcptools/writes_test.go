// SPDX-License-Identifier: AGPL-3.0-only

package mcptools

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const ciID = "00000000-0000-4000-8000-000000000001"

func TestWriteToolsNeedTheOption(t *testing.T) {
	writes := []string{"create_ci", "update_ci", "relate_cis"}
	for _, write := range []bool{false, true} {
		cs, _ := connectWith(t, nil, Options{Write: write})
		res, err := cs.ListTools(context.Background(), nil)
		require.NoError(t, err)
		listed := map[string]bool{}
		for _, tool := range res.Tools {
			listed[tool.Name] = true
		}
		for _, name := range writes {
			assert.Equal(t, write, listed[name], "%s listed with Write=%v", name, write)
		}
		init := cs.InitializeResult()
		require.NotNil(t, init)
		assert.Equal(t, write, strings.Contains(init.Instructions, "create_ci"), "instructions mention writes with Write=%v", write)
	}
}

func TestWriteToolAnnotations(t *testing.T) {
	cs, _ := connectWith(t, nil, Options{Write: true})
	res, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	for _, tool := range res.Tools {
		require.NotNil(t, tool.Annotations, tool.Name)
		switch tool.Name {
		case "create_ci", "relate_cis":
			assert.False(t, tool.Annotations.ReadOnlyHint, tool.Name)
			require.NotNil(t, tool.Annotations.DestructiveHint, tool.Name)
			assert.False(t, *tool.Annotations.DestructiveHint, tool.Name)
		case "update_ci":
			assert.False(t, tool.Annotations.ReadOnlyHint)
			require.NotNil(t, tool.Annotations.DestructiveHint)
			assert.True(t, *tool.Annotations.DestructiveHint)
		default:
			assert.True(t, tool.Annotations.ReadOnlyHint, tool.Name)
		}
	}
}

func TestCreateCI(t *testing.T) {
	cs, api := connectWith(t, map[string]answer{
		"GET /api/v1/cis":  {200, `[]`},
		"POST /api/v1/cis": {201, `{"id": "` + ciID + `", "type": "vm", "name": "app03", "status": "planned"}`},
	}, Options{Write: true})
	text, isErr := call(t, cs, "create_ci", map[string]any{
		"type": "vm", "name": "app03", "tags": []string{"web"},
		"intended": map[string]any{"environment": "prod", "vcpus": 4},
	})
	require.False(t, isErr, text)
	assert.Contains(t, text, ciID)

	api.mu.Lock()
	require.Len(t, api.reqs, 2)
	look, create := api.reqs[0], api.reqs[1]
	api.mu.Unlock()
	assert.Equal(t, http.MethodGet, look.Method)
	assert.Equal(t, "vm", look.URL.Query().Get("type"))
	assert.Equal(t, "app03", look.URL.Query().Get("name"))
	assert.Equal(t, http.MethodPost, create.Method)
	assert.Equal(t, "application/json", create.Header.Get("Content-Type"))
	assert.Equal(t, "Bearer ngcdb_test_token_not_secret", create.Header.Get("Authorization"))
	assert.Equal(t, map[string]any{
		"type": "vm", "name": "app03", "status": "planned", "source": "mcp", "tags": []any{"web"},
		"intended": map[string]any{"environment": "prod", "vcpus": float64(4)},
	}, api.lastBody(t))
}

func TestCreateCIRefusesASameNamedCI(t *testing.T) {
	cs, api := connectWith(t, map[string]answer{
		"GET /api/v1/cis":  {200, `[{"id": "` + ciID + `", "type": "vm", "name": "app03", "status": "active"}]`},
		"POST /api/v1/cis": {201, `{"id": "00000000-0000-4000-8000-000000000002"}`},
	}, Options{Write: true})
	text, isErr := call(t, cs, "create_ci", map[string]any{"type": "vm", "name": "app03"})
	assert.True(t, isErr)
	assert.Contains(t, text, ciID)
	assert.Contains(t, text, "update_ci")
	assert.Equal(t, http.MethodGet, api.last().Method, "nothing was written")

	text, isErr = call(t, cs, "create_ci", map[string]any{"type": "vm", "name": "app03", "allow_duplicate": true, "status": "active"})
	require.False(t, isErr, text)
	assert.Equal(t, http.MethodPost, api.last().Method)
	assert.Equal(t, "active", api.lastBody(t)["status"])

	// A retired CI of the name is no reason to refuse.
	api.answers["GET /api/v1/cis"] = answer{200, `[{"id": "` + ciID + `", "type": "vm", "name": "app03", "status": "retired"}]`}
	text, isErr = call(t, cs, "create_ci", map[string]any{"type": "vm", "name": "app03"})
	require.False(t, isErr, text)
	assert.Equal(t, http.MethodPost, api.last().Method)
}

func TestUpdateCI(t *testing.T) {
	cs, api := connectWith(t, map[string]answer{
		"PATCH /api/v1/cis": {200, `{"cis": [{"id": "` + ciID + `", "name": "app03", "status": "active"}]}`},
	}, Options{Write: true})
	text, isErr := call(t, cs, "update_ci", map[string]any{
		"id": ciID, "status": "active", "tags": []string{}, "intended": map[string]any{"vcpus": 8},
	})
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"id": "`+ciID+`", "name": "app03", "status": "active"}`, text, "the CI, not the bulk envelope")
	assert.Equal(t, http.MethodPatch, api.last().Method)
	assert.Equal(t, map[string]any{
		"source": "mcp",
		"changes": []any{map[string]any{
			"id": ciID, "status": "active", "tags": []any{}, "intended": map[string]any{"vcpus": float64(8)},
		}},
	}, api.lastBody(t))

	n := len(api.reqs)
	text, isErr = call(t, cs, "update_ci", map[string]any{"id": ciID})
	assert.True(t, isErr)
	assert.Contains(t, text, "nothing to change")
	assert.Len(t, api.reqs, n, "nothing was sent")
}

func TestRelateCIs(t *testing.T) {
	to := "00000000-0000-4000-8000-000000000002"
	cs, api := connectWith(t, map[string]answer{
		"POST /api/v1/relationships": {201, `{"id": "00000000-0000-4000-8000-000000000003", "type": "depends_on"}`},
	}, Options{Write: true})
	text, isErr := call(t, cs, "relate_cis", map[string]any{
		"type": "depends_on", "from": ciID, "to": to, "attributes": map[string]any{"impact": "full"},
	})
	require.False(t, isErr, text)
	assert.Equal(t, http.MethodPost, api.last().Method)
	assert.Equal(t, map[string]any{
		"type": "depends_on", "from_ci": ciID, "to_ci": to, "kind": "intended", "source": "mcp",
		"attributes": map[string]any{"impact": "full"},
	}, api.lastBody(t))
}

func TestWriteErrorsReachTheAssistant(t *testing.T) {
	cs, _ := connectWith(t, map[string]answer{
		"POST /api/v1/cis": {http.StatusUnprocessableEntity,
			`{"error": "validation failed", "details": ["vcpus: got string, want integer"]}`},
	}, Options{Write: true})
	text, isErr := call(t, cs, "create_ci", map[string]any{"type": "vm", "name": "app04", "intended": map[string]any{"vcpus": "four"}})
	assert.True(t, isErr)
	assert.Contains(t, text, "422")
	assert.Contains(t, text, "vcpus: got string, want integer")
}

func TestRelateCIsTwiceIsUnchanged(t *testing.T) {
	to := "00000000-0000-4000-8000-000000000002"
	cs, api := connectWith(t, map[string]answer{
		"POST /api/v1/relationships": {http.StatusConflict, `{"error": "conflict: relationship 00000000-0000-4000-8000-000000000003 already exists"}`},
		"GET /api/v1/relationships": {200, `[{"id": "00000000-0000-4000-8000-000000000003", "type": "runs_on",
			"from_ci": "` + ciID + `", "to_ci": "` + to + `", "kind": "intended", "source": "ui"}]`},
	}, Options{Write: true})
	text, isErr := call(t, cs, "relate_cis", map[string]any{"type": "runs_on", "from": ciID, "to": to})
	require.False(t, isErr, text)
	assert.Contains(t, text, `"result":"unchanged"`)
	assert.Contains(t, text, "00000000-0000-4000-8000-000000000003")
	q := api.last().URL.Query()
	assert.Equal(t, ciID, q.Get("ci"))
	assert.Equal(t, "runs_on", q.Get("type"))

	// Any other conflict (a VM already runs on another server) stays an error.
	api.answers["POST /api/v1/relationships"] = answer{http.StatusConflict, `{"error": "cardinality: runs_on allows one"}`}
	text, isErr = call(t, cs, "relate_cis", map[string]any{"type": "runs_on", "from": ciID, "to": to})
	assert.True(t, isErr)
	assert.Contains(t, text, "cardinality")
}

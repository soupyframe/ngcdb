// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

func TestMain(m *testing.M) { storetest.Main(m) }

const testToken = "ngcdb_smoke_test_token_not_secret"

// TestSmoke is the MVP smoke test: apply the certificate type from YAML with
// ngcdbctl, create certificate CIs, set their intended domains, challenge and
// deploy targets, then query them by attribute and read back the values and
// the history, like any other type.
func TestSmoke(t *testing.T) {
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(context.Background(), testToken)
	require.NoError(t, err)
	srv := httptest.NewServer(api.New(st, nil))
	defer srv.Close()

	// 1. Apply only the certificate type from YAML (with the shared
	// definitions it uses), then diff: unchanged.
	certYAML := filepath.Join("..", "..", "schema-packs", "infra", "certificate.yaml")
	defsYAML := filepath.Join("..", "..", "schema-packs", "infra", "definitions.yaml")
	var out bytes.Buffer
	code, err := run([]string{"-url", srv.URL, "-token", testToken, "schema", "apply", certYAML, defsYAML}, &out)
	require.NoError(t, err, out.String())
	require.Zero(t, code)
	assert.Equal(t, "ci_type certificate: created\n", out.String())

	out.Reset()
	code, err = run([]string{"-url", srv.URL, "-token", testToken, "schema", "diff", "-exit-code", certYAML, defsYAML}, &out)
	require.NoError(t, err)
	assert.Zero(t, code, out.String())
	assert.Contains(t, out.String(), "ci_type certificate: unchanged")

	// A local edit shows up in diff, without touching the server.
	edited := filepath.Join(t.TempDir(), "certificate.yaml")
	data, err := os.ReadFile(certYAML)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(edited, bytes.Replace(data, []byte("display_name: TLS certificate"), []byte("display_name: X.509 certificate"), 1), 0o600))
	out.Reset()
	code, err = run([]string{"-url", srv.URL, "-token", testToken, "schema", "diff", "-exit-code", edited, defsYAML}, &out)
	require.NoError(t, err)
	assert.Equal(t, 1, code)
	assert.Contains(t, out.String(), `-   "display_name": "TLS certificate",`)
	assert.Contains(t, out.String(), `+   "display_name": "X.509 certificate",`)

	c := apiClient{t: t, base: srv.URL}

	// 2. Create a certificate CI, and a second one to query against.
	var ci store.CI
	c.call(http.MethodPost, "/api/v1/cis", `{"type":"certificate","name":"www.example.com","owner":"sre"}`, http.StatusCreated, &ci)
	require.NotEmpty(t, ci.ID)
	c.call(http.MethodPost, "/api/v1/cis",
		`{"type":"certificate","name":"api.example.com","intended":{"domains":["api.example.com"],"challenge":"http-01"}}`,
		http.StatusCreated, nil)

	// 3. Intended values, as GitOps would set them.
	c.call(http.MethodPut, "/api/v1/cis/"+ci.ID+"/attributes/domains",
		`{"kind":"intended","source":"gitops","value":["www.example.com","example.com"]}`, http.StatusOK, nil)
	c.call(http.MethodPost, "/api/v1/cis/"+ci.ID+"/attributes",
		`{"kind":"intended","source":"gitops","values":{"challenge":"dns-01","environment":"prod"}}`,
		http.StatusOK, nil)

	// Schema enforcement over HTTP: wrong kind, a value outside the enum and
	// an unknown key are 422. ngcdb keeps no observed certificate state.
	c.call(http.MethodPut, "/api/v1/cis/"+ci.ID+"/attributes/domains", `{"kind":"observed","value":["www.example.com"]}`, http.StatusUnprocessableEntity, nil)
	c.call(http.MethodPut, "/api/v1/cis/"+ci.ID+"/attributes/challenge", `{"kind":"intended","value":"email"}`, http.StatusUnprocessableEntity, nil)
	c.call(http.MethodPut, "/api/v1/cis/"+ci.ID+"/attributes/not_after", `{"kind":"observed","value":"2027-02-01T00:00:00Z"}`, http.StatusUnprocessableEntity, nil)

	// 4. Read back, with source, and query by attribute.
	var got store.CI
	c.call(http.MethodGet, "/api/v1/cis/"+ci.ID, "", http.StatusOK, &got)
	require.NotNil(t, got.Attributes["domains"].Intended)
	assert.JSONEq(t, `["www.example.com","example.com"]`, string(got.Attributes["domains"].Intended.Value))
	assert.Equal(t, "gitops", got.Attributes["domains"].Intended.Source)
	require.NotNil(t, got.Attributes["challenge"].Intended)
	assert.JSONEq(t, `"dns-01"`, string(got.Attributes["challenge"].Intended.Value))
	assert.Empty(t, got.Drift)

	var found []store.CI
	c.call(http.MethodGet, "/api/v1/cis?type=certificate&filter=intended.challenge:eq:dns-01", "", http.StatusOK, &found)
	require.Len(t, found, 1)
	assert.Equal(t, ci.ID, found[0].ID)
	c.call(http.MethodGet, "/api/v1/cis?type=certificate&filter=domains:contains:api.example.com", "", http.StatusOK, &found)
	require.Len(t, found, 1)
	assert.Equal(t, "api.example.com", found[0].Name)

	// 5. History: newest first, field-level diffs with kind and source.
	var hist []store.Change
	c.call(http.MethodGet, "/api/v1/cis/"+ci.ID+"/history", "", http.StatusOK, &hist)
	require.Len(t, hist, 3)
	assert.Equal(t, store.OpCreate, hist[2].Op)
	assert.Equal(t, "token:admin", hist[1].Actor)
	assert.Equal(t, "gitops", hist[1].Source)
	require.Len(t, hist[1].Diff, 1)
	assert.Equal(t, "attributes.domains", hist[1].Diff[0].Field)
	assert.Equal(t, "intended", hist[1].Diff[0].Kind)
	assert.Equal(t, "gitops", hist[0].Source)
	assert.Len(t, hist[0].Diff, 2)

	// DELETE retires, never removes; ?source= is recorded (the UI sends "ui").
	c.call(http.MethodDelete, "/api/v1/cis/"+ci.ID+"?source=ui", "", http.StatusOK, &got)
	assert.Equal(t, store.StatusRetired, got.Status)
	c.call(http.MethodGet, "/api/v1/cis/"+ci.ID+"/history", "", http.StatusOK, &hist)
	require.Len(t, hist, 4)
	assert.Equal(t, "ui", hist[0].Source)
}

func TestAuth(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	_, err := st.EnsureBootstrapToken(ctx, testToken)
	require.NoError(t, err)
	reader, err := st.CreateToken(ctx, store.Actor{Name: "test", Source: "api"}, "reader", "", []string{store.ScopeRead})
	require.NoError(t, err)
	srv := httptest.NewServer(api.New(st, nil))
	defer srv.Close()

	status := func(method, path, token string) int {
		req, err := http.NewRequest(method, srv.URL+path, bytes.NewReader([]byte(`{}`)))
		require.NoError(t, err)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		return resp.StatusCode
	}
	assert.Equal(t, http.StatusOK, status(http.MethodGet, "/healthz", ""))
	assert.Equal(t, http.StatusOK, status(http.MethodGet, "/readyz", ""))
	assert.Equal(t, http.StatusUnauthorized, status(http.MethodGet, "/api/v1/types", ""))
	assert.Equal(t, http.StatusUnauthorized, status(http.MethodGet, "/api/v1/types", "ngcdb_not_a_real_token_at_all"))
	assert.Equal(t, http.StatusOK, status(http.MethodGet, "/api/v1/types", reader))
	assert.Equal(t, http.StatusForbidden, status(http.MethodPost, "/api/v1/cis", reader))
	assert.Equal(t, http.StatusNotFound, status(http.MethodGet, "/api/v1/cis/not-a-uuid", reader))
	assert.Equal(t, http.StatusNotFound, status(http.MethodGet, "/api/v1/cis/00000000-0000-0000-0000-000000000000", reader))
}

type apiClient struct {
	t    *testing.T
	base string
}

func (c apiClient) call(method, path, body string, wantStatus int, out any) {
	c.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = bytes.NewReader([]byte(body))
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	require.NoError(c.t, err)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(c.t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	require.NoError(c.t, err)
	require.Equal(c.t, wantStatus, resp.StatusCode, "%s %s: %s", method, path, data)
	if out != nil {
		require.NoError(c.t, json.Unmarshal(data, out))
	}
}

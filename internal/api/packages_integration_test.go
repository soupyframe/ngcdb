// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"context"
	"encoding/json"
	"io"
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

func TestMain(m *testing.M) { storetest.Main(m) }

const token = "ngcdb_api_package_test_token_not_secret"

func TestPackageEndpoints(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	a := store.Actor{Name: "token:admin", Source: "ansible-facts"}
	_, _, err = st.PutCIType(ctx, a, schema.CIType{Name: "host",
		AttributeSchema: json.RawMessage(`{"type":"object","properties":{}}`)}, false)
	require.NoError(t, err)
	var ids []string
	for name, version := range map[string]string{"app01": "3.0.2-0ubuntu1.9", "app02": "3.0.2-0ubuntu1.15"} {
		c, err := st.CreateCI(ctx, a, store.NewCI{Type: "host", Name: name})
		require.NoError(t, err)
		_, err = st.ReplacePackages(ctx, a, c.ID, []store.Package{{Name: "openssl", Version: version, Arch: "amd64"}})
		require.NoError(t, err)
		ids = append(ids, c.ID)
	}
	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)

	get := func(path string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, body
	}

	code, body := get("/api/packages?name=openssl&version_lt=3.0.2-0ubuntu1.10")
	require.Equal(t, http.StatusOK, code, string(body))
	var installs []store.PackageInstall
	require.NoError(t, json.Unmarshal(body, &installs))
	require.Len(t, installs, 1, "1.9 < 1.10 < 1.15")
	assert.Equal(t, "app01", installs[0].CI.Name)
	assert.Equal(t, "host", installs[0].CI.Type)

	code, body = get("/api/packages?name=openssl&version_lte=3")
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	assert.Contains(t, string(body), "version_lte")

	code, _ = get("/api/packages")
	assert.Equal(t, http.StatusUnprocessableEntity, code, "name or name_prefix is required")

	code, body = get("/api/cis/" + ids[0] + "/packages")
	require.Equal(t, http.StatusOK, code)
	var pkgs []store.InstalledPackage
	require.NoError(t, json.Unmarshal(body, &pkgs))
	require.Len(t, pkgs, 1)
	assert.Equal(t, "ansible-facts", pkgs[0].Source)

	code, _ = get("/api/cis/00000000-0000-4000-8000-000000000000/packages")
	assert.Equal(t, http.StatusNotFound, code)
}

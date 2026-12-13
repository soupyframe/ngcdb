// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// Agent builds: any valid token may list and fetch them, an
// enrolment token included, and only files named like a build are served.
func TestAgentBuilds(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	_, _, err = st.PutCIType(ctx, store.Actor{Name: "t", Source: "api"}, schema.CIType{Name: "vm", AttributeSchema: json.RawMessage(`{"type":"object"}`)}, false)
	require.NoError(t, err)
	enrol, err := st.IssueToken(ctx, store.Actor{Name: "t", Source: "api"}, store.TokenSpec{Name: "agent-enrol",
		Scopes: []string{store.ScopeEnrol}, Grant: &store.Grant{Source: "agent", Types: []string{"vm"}}})
	require.NoError(t, err)

	dir := t.TempDir()
	write := func(name, body string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755))
	}
	write("ngcdb-agent_linux_amd64", "linux build")
	write("ngcdb-agent_windows_amd64.exe", "windows build")
	write("secret.txt", "not a build")
	require.NoError(t, os.Mkdir(filepath.Join(dir, "ngcdb-agent_linux_arm64"), 0o755)) // not a file

	get := func(srv *httptest.Server, path, tok string) (int, http.Header, string) {
		req, err := http.NewRequest("GET", srv.URL+path, nil)
		require.NoError(t, err)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, resp.Header, string(b)
	}

	sum := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

	srv := httptest.NewServer(api.New(st, nil, api.WithAgentDir(dir)))
	t.Cleanup(srv.Close)
	for _, tok := range []string{token, enrol} {
		code, _, body := get(srv, "/api/agent", tok)
		require.Equal(t, http.StatusOK, code, body)
		var out api.AgentBuilds
		require.NoError(t, json.Unmarshal([]byte(body), &out))
		assert.Equal(t, []api.AgentBuild{
			{OS: "linux", Arch: "amd64", File: "ngcdb-agent_linux_amd64", Size: 11, SHA256: sum("linux build")},
			{OS: "windows", Arch: "amd64", File: "ngcdb-agent_windows_amd64.exe", Size: 13, SHA256: sum("windows build")},
		}, out.Builds)

		code, hdr, body := get(srv, "/api/agent/ngcdb-agent_linux_amd64", tok)
		assert.Equal(t, http.StatusOK, code)
		assert.Equal(t, "linux build", body)
		assert.Equal(t, "application/octet-stream", hdr.Get("Content-Type"))
	}
	for _, p := range []string{"secret.txt", "ngcdb-agent_linux_arm64", "ngcdb-agent_plan9_386", "..%2Fsecret.txt", "ngcdb-agent_linux_amd64%2F..%2Fsecret.txt"} {
		code, _, body := get(srv, "/api/agent/"+p, token)
		assert.Equal(t, http.StatusNotFound, code, p)
		assert.NotContains(t, body, "not a build", p)
	}
	for _, p := range []string{"/api/agent", "/api/agent/ngcdb-agent_linux_amd64"} {
		code, _, _ := get(srv, p, "")
		assert.Equal(t, http.StatusUnauthorized, code, p)
	}

	// A server that holds none says so, rather than failing.
	none := httptest.NewServer(api.New(st, nil))
	t.Cleanup(none.Close)
	code, _, body := get(none, "/api/agent", token)
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, body, `"builds": []`)
	code, _, _ = get(none, "/api/agent/ngcdb-agent_linux_amd64", token)
	assert.Equal(t, http.StatusNotFound, code)
}

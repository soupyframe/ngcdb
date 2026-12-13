// SPDX-License-Identifier: AGPL-3.0-only

package ui_test

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/ui"
)

// newServer is the handler cmd/ngcdb serves: the UI in front of the API. The
// API gets a nil store, which is fine for requests that never reach it
// (static files) or are refused before touching it (no bearer token).
func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(ui.With(api.New(nil, nil)))
	t.Cleanup(srv.Close)
	return srv
}

func get(t *testing.T, srv *httptest.Server, method, path string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, nil)
	require.NoError(t, err)
	res, err := srv.Client().Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return res, string(b)
}

func TestStaticAssetsContentTypes(t *testing.T) {
	srv := newServer(t)
	cases := []struct {
		path, contentType, contains string
	}{
		{"/", "text/html; charset=utf-8", "<title>ngcdb</title>"},
		{"/react/ngcdb-react.js", "text/javascript; charset=utf-8", "ngcdb:token"},
		{"/theme.js", "text/javascript; charset=utf-8", "ngcdb:theme"},
		{"/style.css", "text/css; charset=utf-8", "--accent"},
	}
	for _, c := range cases {
		t.Run(c.path, func(t *testing.T) {
			res, body := get(t, srv, http.MethodGet, c.path)
			assert.Equal(t, http.StatusOK, res.StatusCode)
			assert.Equal(t, c.contentType, res.Header.Get("Content-Type"))
			assert.Equal(t, "nosniff", res.Header.Get("X-Content-Type-Options"))
			assert.Contains(t, res.Header.Get("Content-Security-Policy"), "script-src 'self'")
			assert.Contains(t, body, c.contains)
		})
	}
}

func TestHeadServesHeadersOnly(t *testing.T) {
	res, body := get(t, newServer(t), http.MethodHead, "/react/ngcdb-react.js")
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Equal(t, "text/javascript; charset=utf-8", res.Header.Get("Content-Type"))
	assert.Empty(t, body)
}

// The shell must never carry data: it is the same bytes for everyone and
// has no server-side templating.
func TestIndexIsStaticShell(t *testing.T) {
	_, body := get(t, newServer(t), http.MethodGet, "/")
	want, err := fs.ReadFile(ui.FS, "index.html")
	require.NoError(t, err)
	assert.Equal(t, string(want), body)
	assert.NotContains(t, body, "<script>", "inline scripts are blocked by the CSP")
}

func TestAPIRoutingUnaffected(t *testing.T) {
	srv := newServer(t)

	// API routes still reach the API (and its auth), not the UI.
	for _, p := range []string{"/api/types", "/api/cis", "/api/cis/00000000-0000-0000-0000-000000000001/history"} {
		res, body := get(t, srv, http.MethodGet, p)
		assert.Equal(t, http.StatusUnauthorized, res.StatusCode, p)
		assert.Equal(t, "application/json", res.Header.Get("Content-Type"), p)
		assert.Contains(t, body, "missing bearer token", p)
	}
	res, _ := get(t, srv, http.MethodPost, "/api/ingest/test")
	assert.Equal(t, http.StatusUnauthorized, res.StatusCode)

	res, body := get(t, srv, http.MethodGet, "/healthz")
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, body, `"ok"`)

	// Unknown paths, under /api or not, are 404s rather than the UI shell.
	for _, p := range []string{"/api/", "/api/style.css", "/app.js", "/nope", "/vendor/", "/vendor/missing.js"} {
		res, body := get(t, srv, http.MethodGet, p)
		assert.Equal(t, http.StatusNotFound, res.StatusCode, p)
		assert.NotContains(t, body, "<title>ngcdb</title>", p)
	}

	// Non-GET requests to UI paths are not served as files.
	res, body = get(t, srv, http.MethodPost, "/react/ngcdb-react.js")
	assert.NotEqual(t, http.StatusOK, res.StatusCode)
	assert.False(t, strings.Contains(body, "ngcdb:token"))
}

func TestEmbeddedFilesHaveSPDXHeader(t *testing.T) {
	for _, name := range []string{"index.html", "theme.js", "style.css", "react/ngcdb-react.js"} {
		b, err := fs.ReadFile(ui.FS, name)
		require.NoError(t, err)
		head := string(b[:min(len(b), 200)])
		assert.Contains(t, head, "SPDX-License-Identifier: AGPL-3.0-only", name)
		assert.NotContains(t, string(b), "\r", name+" must use LF line endings")
	}
}

// Sign-in routes (/auth/*) are not UI files: With passes every
// method on them to the next handler.
func TestAuthRoutesPassThrough(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Next", r.Method+" "+r.URL.Path)
	})
	h := ui.With(next)
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/auth/config"}, {http.MethodGet, "/auth/login"}, {http.MethodGet, "/auth/callback"}, {http.MethodPost, "/auth/logout"}, {http.MethodGet, "/auth/"},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(c.method, c.path, nil))
		assert.Equal(t, c.method+" "+c.path, w.Header().Get("X-Next"), c.path)
	}
}

// SPDX-License-Identifier: AGPL-3.0-only

// Package ui embeds ngcdb's web UI (index.html, theme.js, style.css and
// react/ngcdb-react.js, the React app built from web/) so the server binary
// serves it with no separate deploy step. The bundle is committed, so
// building the server needs no Node.
//
// The UI is a static shell: it holds no data. People sign in through the
// server's OpenID Connect provider, if it has one (an HttpOnly session
// cookie), or paste an API token, kept in sessionStorage. It calls the REST
// API under /api like any other client. Everything it renders is generated from each
// type's JSON Schema, so a new type or field needs no UI change.
package ui

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed index.html theme.js style.css react/ngcdb-react.js
var files embed.FS

// FS is the embedded UI, rooted at the directory holding index.html.
var FS fs.FS = files

// contentTypes is set explicitly rather than taken from the mime package,
// whose table on Windows comes partly from the registry (where .js has been
// known to map to text/plain).
var contentTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".css":  "text/css; charset=utf-8",
}

// csp allows only the UI's own scripts and API calls. Styles still allow
// 'unsafe-inline', left from the pre-React UI; the React UI sets no inline
// style attributes, so dropping it is its own change once checked in a
// browser.
const csp = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; " +
	"form-action 'none'; frame-ancestors 'none'"

// Handler serves the embedded files. "/" is index.html; any path that is not
// an embedded file gets a 404.
func Handler() http.Handler {
	fileServer := http.FileServerFS(FS)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := assetName(r.URL.Path)
		if !ok {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-cache")
		if ct, ok := contentTypes[path.Ext(name)]; ok {
			h.Set("Content-Type", ct)
		}
		fileServer.ServeHTTP(w, r)
	})
}

// assetName maps a URL path to an embedded file name, reporting whether one
// exists.
func assetName(urlPath string) (string, bool) {
	name := strings.TrimPrefix(path.Clean("/"+urlPath), "/")
	if name == "" {
		name = "index.html"
	}
	st, err := fs.Stat(FS, name)
	if err != nil || st.IsDir() {
		return "", false
	}
	return name, true
}

// With returns a handler that serves the UI's static files for GET and HEAD
// requests to "/" or an embedded file, and passes every other request,
// including anything under /api, to next unchanged.
func With(next http.Handler) http.Handler {
	static := Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			p := r.URL.Path
			if p != "/api" && !strings.HasPrefix(p, "/api/") {
				if _, ok := assetName(p); ok {
					static.ServeHTTP(w, r)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

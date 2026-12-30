// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/soupyframe/ngcdb/internal/mcptools"
	"github.com/soupyframe/ngcdb/internal/store"
)

// The MCP endpoint: the tools of cmd/ngcdb-mcp (internal/mcptools) over
// streamable HTTP at /mcp, so an assistant connects with a URL and a token
// instead of running a binary. Each tool call is a request to this
// server's own REST handlers, in-process, with the caller's bearer token,
// so it answers and writes exactly what that token may over the API. A
// token with the write scope is also offered the write tools.

// mcpPath is where the MCP endpoint is served.
const mcpPath = "/mcp"

func (s *Server) mcpRoutes() {
	h := mcp.NewStreamableHTTPHandler(s.mcpServer, &mcp.StreamableHTTPOptions{
		// Every request stands alone: no session to keep across replicas.
		Stateless:    true,
		JSONResponse: true,
		// The protection is against a browser page reaching a local server
		// through DNS rebinding; every request here needs a bearer token,
		// which a browser never adds by itself, and a reverse proxy on the
		// same host would trip it.
		DisableLocalhostProtection: true,
	})
	s.mux.Handle(mcpPath, s.authorize(allowMCP, h.ServeHTTP))
}

// allowMCP takes a bearer token with the read scope. A session cookie is
// refused: the tools ask the API with the caller's token.
func allowMCP(tok store.Token, r *http.Request) string {
	if bearer(r) == "" {
		return "the MCP endpoint takes a bearer token (Authorization: Bearer ngcdb_…)"
	}
	if !tok.HasScope(store.ScopeRead) {
		return `the MCP endpoint needs a token with the "read" scope`
	}
	return ""
}

// bearer is the request's bearer token, or "".
func bearer(r *http.Request) string {
	plain, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return strings.TrimSpace(plain)
}

// mcpServer builds the MCP server for one request, its tools asking this
// server with the request's token; the write tools only for a token that
// may write.
func (s *Server) mcpServer(r *http.Request) *mcp.Server {
	hc := &http.Client{Transport: inProcess{h: s, from: r}}
	tok, _ := r.Context().Value(ctxKey{}).(store.Token)
	return mcptools.NewServer(mcptools.NewClient("http://ngcdb.internal", bearer(r), hc),
		mcptools.Options{Write: tok.HasScope(store.ScopeWrite)})
}

// inProcess is an http.RoundTripper that serves a request with a handler
// in this process instead of over the network, as coming from where the
// request it is made for came from.
type inProcess struct {
	h    http.Handler
	from *http.Request
}

func (t inProcess) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	if req.Body == nil {
		req.Body = http.NoBody
	}
	req.RemoteAddr = t.from.RemoteAddr
	if v := t.from.Header.Values("X-Forwarded-For"); len(v) > 0 {
		req.Header["X-Forwarded-For"] = v
	}
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, req)
	return rec.Result(), nil
}

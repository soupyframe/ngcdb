// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// logLines collects a logger's JSON lines.
type logLines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// http takes the request lines logged since the last call.
func (l *logLines) http(t *testing.T) []map[string]any {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for dec := json.NewDecoder(&l.buf); dec.More(); {
		var m map[string]any
		require.NoError(t, dec.Decode(&m))
		if m["msg"] == "http" {
			out = append(out, m)
		}
	}
	l.buf.Reset()
	return out
}

// Every request's log line says who made it and from where, refused ones
// too, and never holds a credential.
func TestRequestLogNamesCaller(t *testing.T) {
	lines := &logLines{}
	e := newSignInEnvLog(t, nil, slog.New(slog.NewJSONHandler(lines, nil)))
	b := newBrowser(t, e.srv.URL)
	bearer := func(tok string) map[string]string { return map[string]string{"Authorization": "Bearer " + tok} }
	one := func() map[string]any {
		t.Helper()
		got := lines.http(t)
		require.Len(t, got, 1)
		return got[0]
	}

	b.do("GET", "/api/types", bearer(token), nil)
	l := one()
	assert.Equal(t, "token:admin", l["actor"])
	assert.Equal(t, "127.0.0.1", l["remote"])
	assert.NotContains(t, l, "forwarded_for", "asked directly")
	assert.EqualValues(t, http.StatusOK, l["status"])

	hdr := bearer(token)
	hdr["X-Forwarded-For"] = "203.0.113.9, 192.0.2.10"
	b.do("GET", "/api/types", hdr, nil)
	l = one()
	assert.Equal(t, "192.0.2.10", l["forwarded_for"], "what the proxy added, not what the client sent it")
	assert.Equal(t, "127.0.0.1", l["remote"])

	b.do("GET", "/api/types", bearer("ngcdb_wrong"), nil)
	l = one()
	assert.EqualValues(t, http.StatusUnauthorized, l["status"])
	assert.NotContains(t, l, "actor", "a bad token names nobody")
	assert.Equal(t, "127.0.0.1", l["remote"])

	// A tool call at /mcp is one request to the server and one inside it:
	// both are the caller's.
	hdr["Accept"], hdr["Content-Type"] = "application/json, text/event-stream", "application/json"
	resp, body := b.do("POST", "/mcp", hdr, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "list_vlans", "arguments": map[string]any{}}})
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	got := lines.http(t)
	require.GreaterOrEqual(t, len(got), 2)
	for _, l := range got {
		assert.Equal(t, "token:admin", l["actor"], l["path"])
		assert.Equal(t, "127.0.0.1", l["remote"], l["path"])
		assert.Equal(t, "192.0.2.10", l["forwarded_for"], l["path"])
	}

	// A person: signing in, asking, being refused, and signing out.
	require.Equal(t, http.StatusSeeOther, b.signIn(e.idp, person("1", "Ada", "reader"), nil, "").StatusCode)
	got = lines.http(t)
	require.Len(t, got, 2)
	assert.NotContains(t, got[0], "actor", "not known yet at /auth/login")
	who, _ := got[1]["actor"].(string)
	assert.Equal(t, "/auth/callback", got[1]["path"])
	assert.Regexp(t, `^user:.+`, who)

	b.do("GET", "/api/types", nil, nil)
	assert.Equal(t, who, one()["actor"])
	b.do("POST", "/api/cis", nil, map[string]any{})
	l = one()
	assert.EqualValues(t, http.StatusForbidden, l["status"])
	assert.Equal(t, who, l["actor"], "a refused request names who was refused")
	b.do("POST", "/auth/logout", nil, nil)
	assert.Equal(t, who, one()["actor"])
}

// SPDX-License-Identifier: AGPL-3.0-only

// Package mcptools is ngcdb's Model Context Protocol server: tools for
// assistants, each a call on the REST API with the caller's token. Every
// token gets the read tools (each a GET); a token with the write scope also
// gets a few write tools (create a CI, update one, relate two), which write
// intended values with source "mcp". cmd/ngcdb-mcp serves it over stdio
// against a server's URL; ngcdb serve serves it at /mcp over streamable
// HTTP, sending each request to its own handlers in-process (internal/api),
// so both speak only the REST API and its permission rules, and never touch
// the store.
package mcptools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// maxBody caps what one tool call reads from the server, so a huge answer
// can't flood the assistant's context (or this process).
const maxBody = 8 << 20

// Client makes requests to the ngcdb REST API.
type Client struct {
	base  string
	token string
	http  *http.Client
}

// NewClient asks the API at base (no trailing slash) with a bearer token.
func NewClient(base, token string, hc *http.Client) *Client {
	return &Client{base: strings.TrimRight(base, "/"), token: token, http: hc}
}

// CheckToken asks GET /api/me, so a wrong URL or token fails at start
// rather than on the first tool call. It answers the Options the token
// allows (the write tools for a token with the write scope) and says on
// logw (stderr, which MCP clients log) which tools it serves.
func CheckToken(ctx context.Context, c *Client, logw io.Writer) (Options, error) {
	var me struct {
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
	}
	if err := c.getJSON(ctx, "/api/v1/me", nil, &me); err != nil {
		return Options{}, fmt.Errorf("checking the token with %s: %w", c.base, err)
	}
	opts := Options{Write: slices.Contains(me.Scopes, "write") || slices.Contains(me.Scopes, "admin")}
	if opts.Write {
		fmt.Fprintf(logw, "ngcdb-mcp: token %q has scopes %v: serving the write tools (create_ci, update_ci, relate_cis) too; a read-only token serves only the read tools\n", me.Name, me.Scopes)
	}
	return opts, nil
}

// apiError is a non-2xx answer, with the server's error envelope.
type apiError struct {
	Status  int
	Message string
	Details []string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("%d %s", e.Status, http.StatusText(e.Status))
	if e.Message != "" {
		msg += ": " + e.Message
	}
	if len(e.Details) > 0 {
		msg += " (" + strings.Join(e.Details, "; ") + ")"
	}
	return msg
}

// get returns the body of GET base+path?q.
func (c *Client) get(ctx context.Context, path string, q url.Values) ([]byte, error) {
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return c.do(ctx, http.MethodGet, u, nil)
}

// send returns the body of a write (POST, PATCH) to base+path with body
// encoded as JSON.
func (c *Client) send(ctx context.Context, method, path string, body any) ([]byte, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return c.do(ctx, method, c.base+path, raw)
}

func (c *Client) do(ctx context.Context, method, u string, body []byte) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		e := &apiError{Status: resp.StatusCode}
		var env struct {
			Error   string          `json:"error"`
			Details json.RawMessage `json:"details"`
		}
		if json.Unmarshal(out, &env) == nil {
			e.Message = env.Error
			e.Details = detailStrings(env.Details)
		}
		return nil, e
	}
	if len(out) > maxBody {
		return nil, fmt.Errorf("the answer is larger than %d MiB; narrow the question (a type, a filter, a lower limit or depth)", maxBody>>20)
	}
	return out, nil
}

// getJSON decodes the body of GET base+path?q into out.
func (c *Client) getJSON(ctx context.Context, path string, q url.Values, out any) error {
	body, err := c.get(ctx, path, q)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

// detailStrings renders an error envelope's details, which are strings for
// most errors and objects for some (per-definition results).
func detailStrings(raw json.RawMessage) []string {
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, d := range list {
		var s string
		if json.Unmarshal(d, &s) == nil {
			out = append(out, s)
		} else {
			out = append(out, string(d))
		}
	}
	return out
}

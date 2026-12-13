// SPDX-License-Identifier: Apache-2.0

package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultTimeout bounds one Send when Client.HTTPClient is nil. A large
// snapshot is one transaction on the server, so it is generous.
const DefaultTimeout = 5 * time.Minute

// maxResponse caps how much of a response is read (one result per item).
const maxResponse = 64 << 20

// Client posts ingest requests to an ngcdb server. The zero value is not
// usable; set BaseURL, Token and Source (or use NewClient).
//
//	c := ingest.NewClient("https://ngcdb.example.local", os.Getenv("NGCDB_TOKEN"), "mycollector")
//	resp, err := c.Send(ctx, ingest.Request{Mode: ingest.ModeSnapshot, Scope: scope, Items: items})
//	if err != nil { ... }          // nothing was applied: transport error or *APIError
//	if !resp.OK() { ... }           // applied, but some items or edges failed: see resp.Errors
type Client struct {
	// BaseURL is the server, for example "https://ngcdb.example.local"
	// (a trailing slash is ignored).
	BaseURL string
	// Token is an API token with the write scope, one per collector.
	Token string
	// Source names the collector in the URL and in change_log
	// (^[a-z0-9][a-z0-9_.-]{0,62}$).
	Source string
	// HTTPClient sends the requests; nil means one with DefaultTimeout.
	HTTPClient *http.Client
	// UserAgent is sent if set.
	UserAgent string
}

// NewClient returns a Client with the default HTTP client.
func NewClient(baseURL, token, source string) *Client {
	return &Client{BaseURL: baseURL, Token: token, Source: source}
}

// APIError is a response other than 200: the request was rejected or the
// run failed as a whole, and nothing was applied. Message and Details come
// from the API's error envelope when there is one.
type APIError struct {
	StatusCode int
	Status     string // for example "422 Unprocessable Entity"
	Message    string
	Details    []string
}

func (e *APIError) Error() string {
	var b strings.Builder
	b.WriteString("ngcdb: ")
	b.WriteString(e.Status)
	if e.Message != "" {
		b.WriteString(": ")
		b.WriteString(e.Message)
	}
	if len(e.Details) > 0 {
		b.WriteString(": ")
		b.WriteString(strings.Join(e.Details, "; "))
	}
	return b.String()
}

// Send posts req to POST /api/ingest/{Source} and returns the server's
// response. An error means nothing was applied; check Response.OK for
// items or edges that failed in a run that did happen.
//
// Sending the same snapshot again is safe (it writes nothing), so a caller
// may retry after a transport error or a 5xx.
func (c *Client) Send(ctx context.Context, req Request) (Response, error) {
	var out Response
	switch {
	case c.BaseURL == "":
		return out, errors.New("ngcdb: no server URL")
	case c.Token == "":
		return out, errors.New("ngcdb: no API token")
	case c.Source == "":
		return out, errors.New("ngcdb: no ingest source name")
	}
	if err := c.post(ctx, "/api/v1/ingest/"+url.PathEscape(c.Source), req, http.StatusOK, &out); err != nil {
		return out, err
	}
	return out, nil
}

// Enrolment is the reply to POST /api/enrol: a new ingest token for one
// host. Token is the secret, returned this once.
type Enrolment struct {
	// Name is the token's name, "<source>:<host>".
	Name  string `json:"name"`
	Token string `json:"token"`
	Grant struct {
		// Source is the only ingest source the token may send.
		Source string `json:"source"`
		// Scope is the only scope it may send: {"host": <host>}.
		Scope map[string]string `json:"scope"`
		// Types are the item types it may send.
		Types []string `json:"types"`
	} `json:"grant"`
}

// Enrol trades an enrolment token (c.Token, scope "enrol") for host's own
// ingest token. c.Source is not used. A host that already has
// an active token gets a 409 *APIError: revoke that token to enrol again.
func (c *Client) Enrol(ctx context.Context, host string) (Enrolment, error) {
	var out Enrolment
	switch {
	case c.BaseURL == "":
		return out, errors.New("ngcdb: no server URL")
	case c.Token == "":
		return out, errors.New("ngcdb: no enrolment token")
	}
	err := c.post(ctx, "/api/v1/enrol", map[string]string{"host": host}, http.StatusCreated, &out)
	return out, err
}

// post sends body as JSON to path and decodes a want-status reply into out;
// any other status is an *APIError.
func (c *Client) post(ctx context.Context, path string, body any, want int, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("ngcdb: encode request: %w", err)
	}
	u := strings.TrimRight(c.BaseURL, "/") + path
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("ngcdb: %w", err)
	}
	hreq.Header.Set("Authorization", "Bearer "+c.Token)
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "application/json")
	if c.UserAgent != "" {
		hreq.Header.Set("User-Agent", c.UserAgent)
	}
	hc := c.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: DefaultTimeout}
	}
	resp, err := hc.Do(hreq)
	if err != nil {
		return fmt.Errorf("ngcdb: %w", err)
	}
	defer resp.Body.Close()
	data, err = io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return fmt.Errorf("ngcdb: read response: %w", err)
	}
	if resp.StatusCode != want {
		ae := &APIError{StatusCode: resp.StatusCode, Status: resp.Status}
		var env struct {
			Error   string   `json:"error"`
			Details []string `json:"details"`
		}
		if json.Unmarshal(data, &env) == nil && env.Error != "" {
			ae.Message, ae.Details = env.Error, env.Details
		} else if s := strings.TrimSpace(string(data)); len(s) <= 200 {
			ae.Message = s
		}
		return ae
	}
	// Lenient: fields added to the response by a newer server are ignored.
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("ngcdb: decode response: %w", err)
	}
	return nil
}

// OK reports whether every item and edge was applied.
func (r Response) OK() bool { return r.Counts.Failed == 0 && len(r.Errors) == 0 }

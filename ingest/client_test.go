// SPDX-License-Identifier: Apache-2.0

package ingest_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
)

func TestClientSend(t *testing.T) {
	var got ingest.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/v1/ingest/pbs.backup", r.URL.Path)
		assert.Equal(t, "Bearer ngcdb_test", r.Header.Get("Authorization"))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Equal(t, "collect-test/1", r.Header.Get("User-Agent"))
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		assert.NoError(t, d.Decode(&got))
		// A newer server may add fields; the client ignores them.
		_, _ = io.WriteString(w, `{"run_id":"r1","source":"pbs.backup","mode":"delta","counts":{"received":1,"created":1},
			"items":[{"index":0,"ci_id":"c1","result":"created"}],"errors":[],"added_later":true}`)
	}))
	defer srv.Close()

	c := ingest.NewClient(srv.URL+"/", "ngcdb_test", "pbs.backup")
	c.UserAgent = "collect-test/1"
	req := ingest.Request{Mode: ingest.ModeDelta, Items: []ingest.Item{
		{Type: "vm", Identity: map[string]json.RawMessage{"name": json.RawMessage(`"app01"`)}},
	}}
	resp, err := c.Send(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, "r1", resp.RunID)
	assert.Equal(t, 1, resp.Counts.Created)
	assert.True(t, resp.OK())
	assert.Equal(t, req.Items[0].Type, got.Items[0].Type)
}

func TestClientErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"envelope": {http.StatusUnprocessableEntity, `{"error":"validation failed","details":["mode must be \"snapshot\" or \"delta\""]}`,
			`ngcdb: 422 Unprocessable Entity: validation failed: mode must be "snapshot" or "delta"`},
		"plain text": {http.StatusBadGateway, "upstream down\n", "ngcdb: 502 Bad Gateway: upstream down"},
		"auth":       {http.StatusUnauthorized, `{"error":"invalid token"}`, "ngcdb: 401 Unauthorized: invalid token"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		_, err := ingest.NewClient(srv.URL, "t", "x").Send(context.Background(), ingest.Request{Mode: ingest.ModeDelta})
		srv.Close()
		require.Error(t, err, name)
		assert.Equal(t, tc.want, err.Error(), name)
		var ae *ingest.APIError
		require.True(t, errors.As(err, &ae), name)
		assert.Equal(t, tc.status, ae.StatusCode, name)
	}

	_, err := ingest.NewClient("http://example.invalid", "", "x").Send(context.Background(), ingest.Request{})
	assert.ErrorContains(t, err, "no API token")
}

func TestResponseOK(t *testing.T) {
	assert.True(t, ingest.Response{}.OK())
	assert.False(t, ingest.Response{Counts: ingest.Counts{Failed: 1}}.OK())
	edge := 0
	assert.False(t, ingest.Response{Errors: []ingest.ItemError{{Index: 0, Edge: &edge, Error: "no server CI matches"}}}.OK(),
		"an edge error does not fail the item but is not OK")
}

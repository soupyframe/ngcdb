// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/store"
)

// Ingest runs are listed and fetched over HTTP, so a partial run is visible.
func TestIngestRunsAPI(t *testing.T) {
	_, c, _ := newConfigServer(t)

	var ok, partial ingest.Response
	c.call(http.MethodPost, "/api/v1/ingest/proxmox",
		`{"mode":"snapshot","scope":{"cluster":"pve-a"},"items":[{"type":"server","identity":{"fqdn":"hv-01.example.local"}}]}`,
		http.StatusOK, &ok)
	c.call(http.MethodPost, "/api/v1/ingest/proxmox",
		`{"mode":"delta","items":[{"type":"server","identity":{"fqdn":"hv-02.example.local"}},{"type":"nope","name":"x"}]}`,
		http.StatusOK, &partial)

	var runs []store.IngestRun
	c.call(http.MethodGet, "/api/v1/ingest-runs?source=proxmox", "", http.StatusOK, &runs)
	require.Len(t, runs, 2)
	assert.Equal(t, partial.RunID, runs[0].ID, "newest first")
	assert.Equal(t, store.RunPartial, runs[0].Status)
	assert.Equal(t, "token:admin", runs[0].Actor)
	assert.Equal(t, store.RunSucceeded, runs[1].Status)

	c.call(http.MethodGet, "/api/v1/ingest-runs?status=partial", "", http.StatusOK, &runs)
	require.Len(t, runs, 1)
	c.call(http.MethodGet, "/api/v1/ingest-runs?source=zabbix", "", http.StatusOK, &runs)
	assert.Empty(t, runs)
	c.call(http.MethodGet, "/api/v1/ingest-runs?status=broken", "", http.StatusUnprocessableEntity, nil)

	var run store.IngestRun
	c.call(http.MethodGet, "/api/v1/ingest-runs/"+ok.RunID, "", http.StatusOK, &run)
	assert.Equal(t, store.RunSucceeded, run.Status)
	assert.JSONEq(t, `[]`, string(run.Errors))
	c.call(http.MethodGet, "/api/v1/ingest-runs/00000000-0000-0000-0000-000000000000", "", http.StatusNotFound, nil)
	c.call(http.MethodGet, "/api/v1/ingest-runs/not-a-uuid", "", http.StatusNotFound, nil)
}

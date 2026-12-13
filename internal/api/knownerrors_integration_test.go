// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"context"
	"encoding/json"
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

func TestKnownErrors(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, token)
	require.NoError(t, err)
	admin := store.Actor{Name: "token:admin", Source: "api"}
	_, _, err = st.PutCIType(ctx, admin, schema.CIType{Name: "host", AttributeSchema: json.RawMessage(`{"type":"object","properties":{}}`)}, false)
	require.NoError(t, err)
	app01, err := st.CreateCI(ctx, admin, store.NewCI{Type: "host", Name: "app01"})
	require.NoError(t, err)
	db01, err := st.CreateCI(ctx, admin, store.NewCI{Type: "host", Name: "db01"})
	require.NoError(t, err)

	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	c := client{t, srv.URL}

	// Create: status defaults to open; CIs are named, sorted, without repeats.
	var ke store.KnownError
	c.ok(http.StatusCreated, "POST", "/api/known-errors", map[string]any{
		"title": "  Backups time out after the storage upgrade ", "symptoms": "Nightly job fails with ETIMEDOUT",
		"ci_ids": []string{db01.ID, app01.ID, db01.ID}, "problem_ref": "PRB-1001", "source": "ui",
	}, &ke)
	assert.Equal(t, "KE-000001", ke.Ref)
	assert.Equal(t, "Backups time out after the storage upgrade", ke.Title)
	assert.Equal(t, store.KEOpen, ke.Status)
	require.Len(t, ke.CIs, 2)
	assert.Equal(t, []string{"app01", "db01"}, []string{ke.CIs[0].Name, ke.CIs[1].Name})
	assert.Len(t, ke.CIIDs, 2)

	// Invalid input is a 422 with every problem.
	code, b := c.do("POST", "/api/known-errors", map[string]any{"status": "closed", "ci_ids": []string{"nope", "00000000-0000-4000-8000-000000000000"}})
	assert.Equal(t, http.StatusUnprocessableEntity, code, "%s", b)
	assert.Contains(t, string(b), "title is required")
	assert.Contains(t, string(b), "status must be one of")
	assert.Contains(t, string(b), `\"nope\" is not a UUID`)
	code, _ = c.do("POST", "/api/known-errors", map[string]any{"title": "x", "severity": "high"})
	assert.Equal(t, http.StatusBadRequest, code, "unknown fields are rejected")

	// Patch: a workaround is found, db01 is no longer affected.
	var got store.KnownError
	c.ok(http.StatusOK, "PATCH", "/api/known-errors/"+ke.ID, map[string]any{
		"status": "workaround", "workaround": "Run the job at 02:00", "ci_ids": []string{app01.ID},
		"solution": "Raise the storage timeout to 60 minutes",
	}, &got)
	assert.Equal(t, "Raise the storage timeout to 60 minutes", got.Solution)
	assert.Equal(t, store.KEWorkaround, got.Status)
	assert.Equal(t, []string{app01.ID}, got.CIIDs)
	// The same patch again writes nothing.
	c.ok(http.StatusOK, "PATCH", "/api/known-errors/"+ke.ID, map[string]any{"status": "workaround", "ci_ids": []string{app01.ID}}, nil)

	var hist []store.Change
	c.ok(http.StatusOK, "GET", "/api/known-errors/"+ke.ID+"/history", nil, &hist)
	require.Len(t, hist, 2, "create and one update; the no-op left none")
	assert.Equal(t, store.OpUpdate, hist[0].Op)
	assert.ElementsMatch(t, []string{app01.ID, db01.ID}, hist[0].CIIDs, "the update touches the CI it dropped too")
	assert.Equal(t, "ui", hist[1].Source)

	// db01's history shows it being linked and unlinked.
	dbHist, err := st.History(ctx, db01.ID, 100)
	require.NoError(t, err)
	var keRows int
	for _, h := range dbHist {
		if h.Entity == store.EntityKnownError {
			keRows++
		}
	}
	assert.Equal(t, 2, keRows)

	// A second, fixed one.
	var fixed store.KnownError
	c.ok(http.StatusCreated, "POST", "/api/known-errors", map[string]any{"title": "TLS handshake failures", "status": "fixed",
		"ci_ids": []string{app01.ID}, "fix_ref": "CR-000042"}, &fixed)
	assert.Equal(t, "KE-000002", fixed.Ref)

	var list []store.KnownError
	c.ok(http.StatusOK, "GET", "/api/known-errors", nil, &list)
	assert.Equal(t, []string{"KE-000002", "KE-000001"}, []string{list[0].Ref, list[1].Ref}, "newest first")
	c.ok(http.StatusOK, "GET", "/api/known-errors?status=open,workaround", nil, &list)
	require.Len(t, list, 1)
	assert.Equal(t, ke.ID, list[0].ID)
	c.ok(http.StatusOK, "GET", "/api/known-errors?q=ke-000002", nil, &list)
	require.Len(t, list, 1)
	c.ok(http.StatusOK, "GET", "/api/known-errors?q=prb-1001", nil, &list)
	require.Len(t, list, 1, "the problem reference is searched")
	c.ok(http.StatusOK, "GET", "/api/known-errors?q=STORAGE%20TIMEOUT", nil, &list)
	require.Len(t, list, 1, "the solution is searched, ignoring case")
	assert.Equal(t, ke.ID, list[0].ID)
	c.ok(http.StatusOK, "GET", "/api/known-errors?q=cr-000042", nil, &list)
	require.Len(t, list, 1, "what fixed it is searched")
	c.ok(http.StatusOK, "GET", "/api/known-errors?q=100%25", nil, &list)
	assert.Empty(t, list, "% is literal")
	c.ok(http.StatusOK, "GET", "/api/known-errors?ci="+db01.ID, nil, &list)
	assert.Empty(t, list)
	code, _ = c.do("GET", "/api/known-errors?severity=high", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	code, _ = c.do("GET", "/api/known-errors?status=closed", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)

	// A CI's known errors: the active ones unless asked.
	c.ok(http.StatusOK, "GET", "/api/cis/"+app01.ID+"/known-errors", nil, &list)
	require.Len(t, list, 1)
	assert.Equal(t, ke.ID, list[0].ID)
	c.ok(http.StatusOK, "GET", "/api/cis/"+app01.ID+"/known-errors?status=fixed", nil, &list)
	require.Len(t, list, 1)
	assert.Equal(t, fixed.ID, list[0].ID)
	code, _ = c.do("GET", "/api/cis/00000000-0000-4000-8000-000000000000/known-errors", nil)
	assert.Equal(t, http.StatusNotFound, code)

	// Never deleted.
	code, _ = c.do("DELETE", "/api/known-errors/"+ke.ID, nil)
	assert.Equal(t, http.StatusMethodNotAllowed, code)

	// The audit log names it.
	var audit struct {
		Objects []store.AuditObject `json:"objects"`
	}
	c.ok(http.StatusOK, "GET", "/api/audit-log?entity=known_error", nil, &audit)
	var names []string
	for _, o := range audit.Objects {
		if o.Entity == store.EntityKnownError {
			names = append(names, o.Name)
		}
	}
	assert.ElementsMatch(t, []string{"KE-000001 Backups time out after the storage upgrade", "KE-000002 TLS handshake failures"}, names)
}

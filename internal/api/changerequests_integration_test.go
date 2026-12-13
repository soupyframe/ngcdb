// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

func TestChangeRequests(t *testing.T) {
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
	transition := func(id, to, note string) store.ChangeRequest {
		t.Helper()
		var out store.ChangeRequest
		c.ok(http.StatusOK, "POST", "/api/change-requests/"+id+"/transition", map[string]any{"to": to, "note": note, "source": "ui"}, &out)
		return out
	}

	// Create: a draft, low risk and impact, the requester is the writer;
	// CIs are named, in name order.
	var cr store.ChangeRequest
	c.ok(http.StatusCreated, "POST", "/api/change-requests", map[string]any{
		"title": "  Patch the database hosts ", "description": "Monthly OS updates",
		"cis":    []map[string]string{{"ci_id": db01.ID, "outage": "outage"}, {"ci_id": app01.ID}},
		"source": "ui",
	}, &cr)
	assert.Equal(t, "CR-000001", cr.Ref)
	assert.Equal(t, "Patch the database hosts", cr.Title)
	assert.Equal(t, store.CRDraft, cr.Status)
	assert.Equal(t, "admin", cr.Requester)
	assert.Equal(t, "low", cr.Risk)
	require.Len(t, cr.CIs, 2)
	assert.Equal(t, "app01", cr.CIs[0].Name)
	assert.Equal(t, "none", cr.CIs[0].Outage, "outage defaults to none")
	assert.Equal(t, "outage", cr.CIs[1].Outage)
	assert.False(t, cr.NeedsApproval)

	// Invalid input is a 422 with every problem; unknown fields a 400.
	code, b := c.do("POST", "/api/change-requests", map[string]any{
		"risk": "severe", "manager": "boss", "planned_start": "tomorrow",
		"cis": []map[string]string{{"ci_id": "nope"}, {"ci_id": app01.ID, "outage": "total"}},
	})
	assert.Equal(t, http.StatusUnprocessableEntity, code, "%s", b)
	for _, want := range []string{"title is required", "risk must be one of", `\"boss\" is not an email`, `\"tomorrow\" is not a time`,
		`\"nope\" is not a UUID`, "outage of CI"} {
		assert.Contains(t, string(b), want)
	}
	code, b = c.do("POST", "/api/change-requests", map[string]any{"title": "x", "planned_start": "2026-12-02T10:00:00Z", "planned_end": "2026-12-02T09:00:00Z"})
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	assert.Contains(t, string(b), "planned_end must be after planned_start")
	code, _ = c.do("POST", "/api/change-requests", map[string]any{"title": "x", "status": "approved"})
	assert.Equal(t, http.StatusBadRequest, code, "the status is not written by a create")

	// Submitting needs a window.
	code, b = c.do("POST", "/api/change-requests/"+cr.ID+"/transition", map[string]any{"to": "submitted"})
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	assert.Contains(t, string(b), "planned_start and planned_end are needed")
	// Jumping ahead is a conflict.
	code, b = c.do("POST", "/api/change-requests/"+cr.ID+"/transition", map[string]any{"to": "in_progress"})
	assert.Equal(t, http.StatusConflict, code)
	assert.Contains(t, string(b), "it can go to submitted, cancelled")

	// With a window, low risk is pre-approved by the system.
	c.ok(http.StatusOK, "PATCH", "/api/change-requests/"+cr.ID, map[string]any{
		"planned_start": "2026-12-05T22:00:00+01:00", "planned_end": "2026-12-05T23:30:00Z",
	}, &cr)
	assert.Equal(t, "2026-12-05T21:00:00Z", cr.PlannedStart.Format("2006-01-02T15:04:05Z07:00"), "kept in UTC")
	cr = transition(cr.ID, "submitted", "")
	assert.Equal(t, store.CRApproved, cr.Status)
	assert.True(t, cr.PreApproved)
	assert.Equal(t, store.SystemActor, cr.DecidedBy)

	var hist []store.Change
	c.ok(http.StatusOK, "GET", "/api/change-requests/"+cr.ID+"/history", nil, &hist)
	require.Len(t, hist, 4, "create, patch, submit, pre-approval")
	assert.Equal(t, "system", hist[0].Actor)
	assert.Equal(t, "token:admin", hist[1].Actor)
	assert.ElementsMatch(t, []string{app01.ID, db01.ID}, hist[0].CIIDs)

	// Editing an approved CR keeps it approved, even raising the risk;
	// the edit is logged. The same patch again writes nothing.
	c.ok(http.StatusOK, "PATCH", "/api/change-requests/"+cr.ID, map[string]any{"risk": "high"}, &cr)
	assert.Equal(t, store.CRApproved, cr.Status)
	assert.True(t, cr.NeedsApproval)
	c.ok(http.StatusOK, "PATCH", "/api/change-requests/"+cr.ID, map[string]any{"risk": "high", "planned_start": "2026-12-05T21:00:00Z"}, nil)
	c.ok(http.StatusOK, "GET", "/api/change-requests/"+cr.ID+"/history", nil, &hist)
	require.Len(t, hist, 5)

	// A high-impact CR needs the manager's email to submit, then waits.
	var big store.ChangeRequest
	c.ok(http.StatusCreated, "POST", "/api/change-requests", map[string]any{
		"title": "Replace the core switch", "impact": "high", "requester": "pat",
		"planned_start": "2026-12-05T23:00:00Z", "planned_end": "2026-12-06T02:00:00Z",
		"cis": []map[string]string{{"ci_id": db01.ID, "outage": "degraded"}},
	}, &big)
	assert.Equal(t, "pat", big.Requester)
	assert.Equal(t, "CR-000002", big.Ref)
	code, b = c.do("POST", "/api/change-requests/"+big.ID+"/transition", map[string]any{"to": "submitted"})
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	assert.Contains(t, string(b), "manager")
	c.ok(http.StatusOK, "PATCH", "/api/change-requests/"+big.ID, map[string]any{"manager": "manager@example.com"}, nil)
	big = transition(big.ID, "submitted", "")
	assert.Equal(t, store.CRSubmitted, big.Status)
	assert.False(t, big.PreApproved)

	// It overlaps the first on db01, so each lists the other.
	require.Len(t, big.Conflicts, 1)
	assert.Equal(t, cr.ID, big.Conflicts[0].ID)
	assert.Equal(t, []string{db01.ID}, big.Conflicts[0].CIIDs)
	var got store.ChangeRequest
	c.ok(http.StatusOK, "GET", "/api/change-requests/"+cr.ID, nil, &got)
	require.Len(t, got.Conflicts, 1)
	assert.Equal(t, big.ID, got.Conflicts[0].ID)
	// The form asks before saving.
	var conflicts []store.CRConflict
	q := url.Values{"ci": {app01.ID + "," + db01.ID}, "start": {"2026-12-06T01:00:00Z"}, "end": {"2026-12-06T03:00:00Z"}}
	c.ok(http.StatusOK, "GET", "/api/change-requests/conflicts?"+q.Encode(), nil, &conflicts)
	require.Len(t, conflicts, 1, "only the second reaches past midnight")
	assert.Equal(t, big.ID, conflicts[0].ID)
	q.Set("exclude", big.ID)
	c.ok(http.StatusOK, "GET", "/api/change-requests/conflicts?"+q.Encode(), nil, &conflicts)
	assert.Empty(t, conflicts)
	code, _ = c.do("GET", "/api/change-requests/conflicts?ci="+app01.ID, nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)

	// Rejected, back to draft clears the decision; then approved by a person.
	big = transition(big.ID, "rejected", "Not during the freeze")
	assert.Equal(t, "token:admin", big.DecidedBy)
	assert.Equal(t, "Not during the freeze", big.DecisionNote)
	assert.Empty(t, big.Conflicts, "a rejected CR lists no conflicts")
	big = transition(big.ID, "draft", "")
	assert.Empty(t, big.DecidedBy)
	assert.Nil(t, big.DecidedAt)
	transition(big.ID, "submitted", "")
	big = transition(big.ID, "approved", "OK after the freeze")
	assert.Equal(t, store.CRApproved, big.Status)
	assert.False(t, big.PreApproved)

	// Carried out: started, then failed needs a note.
	cr = transition(cr.ID, "in_progress", "")
	assert.NotNil(t, cr.StartedAt)
	code, b = c.do("POST", "/api/change-requests/"+cr.ID+"/transition", map[string]any{"to": "failed"})
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	assert.Contains(t, string(b), "say what went wrong")
	cr = transition(cr.ID, "failed", "db01 did not come back; rolled back")
	assert.Equal(t, "db01 did not come back; rolled back", cr.Outcome)
	assert.NotNil(t, cr.EndedAt)
	code, b = c.do("POST", "/api/change-requests/"+cr.ID+"/transition", map[string]any{"to": "succeeded"})
	assert.Equal(t, http.StatusConflict, code)
	assert.Contains(t, string(b), "final")
	code, _ = c.do("POST", "/api/change-requests/"+cr.ID+"/transition", map[string]any{"to": "done"})
	assert.Equal(t, http.StatusUnprocessableEntity, code)

	// Lists.
	var list []store.ChangeRequest
	c.ok(http.StatusOK, "GET", "/api/change-requests", nil, &list)
	assert.Equal(t, []string{"CR-000002", "CR-000001"}, []string{list[0].Ref, list[1].Ref}, "newest first")
	c.ok(http.StatusOK, "GET", "/api/change-requests?status=approved,in_progress", nil, &list)
	require.Len(t, list, 1)
	assert.Equal(t, big.ID, list[0].ID)
	c.ok(http.StatusOK, "GET", "/api/change-requests?q=MANAGER@EXAMPLE", nil, &list)
	require.Len(t, list, 1, "people are searched, ignoring case")
	c.ok(http.StatusOK, "GET", "/api/change-requests?q=rolled%20back", nil, &list)
	require.Len(t, list, 1, "the outcome is searched")
	c.ok(http.StatusOK, "GET", "/api/change-requests?ci="+app01.ID, nil, &list)
	require.Len(t, list, 1)
	c.ok(http.StatusOK, "GET", "/api/change-requests?from=2026-12-06T00:00:00Z&to=2026-12-07", nil, &list)
	require.Len(t, list, 1, "the planned window overlaps")
	assert.Equal(t, big.ID, list[0].ID)
	code, _ = c.do("GET", "/api/change-requests?severity=high", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	code, _ = c.do("GET", "/api/change-requests?from=soon", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, code)

	// A CI's change requests: the active ones unless asked.
	c.ok(http.StatusOK, "GET", "/api/cis/"+db01.ID+"/change-requests", nil, &list)
	require.Len(t, list, 1)
	assert.Equal(t, big.ID, list[0].ID)
	c.ok(http.StatusOK, "GET", "/api/cis/"+db01.ID+"/change-requests?status=failed", nil, &list)
	require.Len(t, list, 1)
	assert.Equal(t, cr.ID, list[0].ID)
	code, _ = c.do("GET", "/api/cis/00000000-0000-4000-8000-000000000000/change-requests", nil)
	assert.Equal(t, http.StatusNotFound, code)

	// db01's history shows the change requests touching it.
	dbHist, err := st.History(ctx, db01.ID, 100)
	require.NoError(t, err)
	var crRows int
	for _, h := range dbHist {
		if h.Entity == store.EntityChangeRequest {
			crRows++
		}
	}
	assert.Positive(t, crRows)

	// Never deleted.
	code, _ = c.do("DELETE", "/api/change-requests/"+cr.ID, nil)
	assert.Equal(t, http.StatusMethodNotAllowed, code)

	// The audit log names them.
	var audit struct {
		Objects []store.AuditObject `json:"objects"`
	}
	c.ok(http.StatusOK, "GET", "/api/audit-log?entity=change_request", nil, &audit)
	var names []string
	for _, o := range audit.Objects {
		if o.Entity == store.EntityChangeRequest {
			names = append(names, o.Name)
		}
	}
	assert.ElementsMatch(t, []string{"CR-000001 Patch the database hosts", "CR-000002 Replace the core switch"}, names)
}

// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

type auditEnv struct {
	t   *testing.T
	st  *store.Store
	dsn string
	url string
}

func newAuditEnv(t *testing.T) *auditEnv {
	t.Helper()
	st, dsn := storetest.New(t)
	_, err := st.EnsureBootstrapToken(context.Background(), token)
	require.NoError(t, err)
	srv := httptest.NewServer(api.New(st, nil))
	t.Cleanup(srv.Close)
	return &auditEnv{t, st, dsn, srv.URL}
}

func (e *auditEnv) get(tok, query string) (int, string) {
	e.t.Helper()
	req, err := http.NewRequest(http.MethodGet, e.url+"/api/audit-log"+query, nil)
	require.NoError(e.t, err)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(e.t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	require.NoError(e.t, err)
	return resp.StatusCode, string(b)
}

func (e *auditEnv) page(tok, query string) store.AuditPage {
	e.t.Helper()
	code, body := e.get(tok, query)
	require.Equal(e.t, http.StatusOK, code, "%s: %s", query, body)
	var p store.AuditPage
	require.NoError(e.t, json.Unmarshal([]byte(body), &p))
	return p
}

func (e *auditEnv) newToken(name string, scopes ...string) string {
	e.t.Helper()
	secret, _, err := e.st.NewToken(context.Background(), store.Actor{Name: "cli", Source: "cli"}, store.TokenSpec{Name: name, Scopes: scopes})
	require.NoError(e.t, err)
	return secret
}

func entitiesOf(p store.AuditPage) []string {
	out := []string{}
	for _, c := range p.Changes {
		if !slices.Contains(out, c.Entity) {
			out = append(out, c.Entity)
		}
	}
	slices.Sort(out)
	return out
}

func objectOf(t *testing.T, p store.AuditPage, entity, id string) store.AuditObject {
	t.Helper()
	for _, o := range p.Objects {
		if o.Entity == entity && o.ID == id {
			return o
		}
	}
	t.Fatalf("no object %s/%s in %+v", entity, id, p.Objects)
	return store.AuditObject{}
}

// TestAuditLogNames makes one of everything, deletes what can be deleted,
// and checks each change still says what it was about.
func TestAuditLogNames(t *testing.T) {
	ctx := context.Background()
	e := newAuditEnv(t)
	alice := store.Actor{Name: "user:alice", Source: "ui"}
	must := func(err error) { t.Helper(); require.NoError(t, err) }

	_, _, err := e.st.PutCIType(ctx, alice, schema.CIType{Name: "vm", AttributeSchema: json.RawMessage(`{"type":"object","properties":{"environment":{"type":"string"}}}`)}, false)
	must(err)
	_, _, err = e.st.PutRelationshipType(ctx, alice, schema.RelationshipType{Name: "runs_on", InverseName: "hosts", FromTypes: []string{"vm"}, ToTypes: []string{"vm"}, Cardinality: schema.ManyToMany, Layer: "virtual"}, false)
	must(err)
	a, err := e.st.CreateCI(ctx, alice, store.NewCI{Type: "vm", Name: "app01"})
	must(err)
	b, err := e.st.CreateCI(ctx, alice, store.NewCI{Type: "vm", Name: "hv-01"})
	must(err)
	kept, _, err := e.st.PutRelationship(ctx, alice, store.NewRelationship{Type: "runs_on", FromCI: a.ID, ToCI: b.ID, Kind: schema.Intended}, false)
	must(err)
	cut, _, err := e.st.PutRelationship(ctx, alice, store.NewRelationship{Type: "runs_on", FromCI: b.ID, ToCI: a.ID, Kind: schema.Intended}, false)
	must(err)
	must(e.st.DeleteRelationship(ctx, alice, cut.ID))
	c := client{t, e.url}
	var vlan, prefix, addr struct{ ID string }
	c.ok(http.StatusCreated, http.MethodPost, "/api/vlans", map[string]any{"vid": 20, "name": "servers", "site": "dc1"}, &vlan)
	c.ok(http.StatusCreated, http.MethodPost, "/api/prefixes", map[string]any{"prefix": "192.0.2.0/24", "vlan_id": vlan.ID}, &prefix)
	c.ok(http.StatusCreated, http.MethodPost, "/api/ip-addresses", map[string]any{"address": "192.0.2.10", "ci_id": a.ID, "dns_name": "app01.example.com"}, &addr)
	c.ok(http.StatusOK, http.MethodPatch, "/api/prefixes/"+prefix.ID, map[string]any{"scan": true}, nil)
	c.ok(http.StatusOK, http.MethodPost, "/api/seen-addresses/ping", map[string]any{"prefix": "192.0.2.0/24",
		"addresses": []map[string]any{{"address": "192.0.2.20", "methods": []string{"icmp"}}}}, nil)
	var seen []struct{ ID string }
	c.ok(http.StatusOK, http.MethodGet, "/api/seen-addresses", nil, &seen)
	require.Len(t, seen, 1)
	c.ok(http.StatusNoContent, http.MethodDelete, "/api/seen-addresses/"+seen[0].ID, nil, nil)
	before := e.page(token, "?limit=500")
	for _, want := range []store.AuditObject{
		{Entity: "vlan", ID: vlan.ID, Name: "20 servers (dc1)"},
		{Entity: "ip_prefix", ID: prefix.ID, Name: "192.0.2.0/24"},
		{Entity: "ip_address", ID: addr.ID, Name: "192.0.2.10"},
	} {
		assert.Equal(t, want, objectOf(t, before, want.Entity, want.ID))
	}
	for _, p := range []string{"/api/ip-addresses/" + addr.ID, "/api/prefixes/" + prefix.ID, "/api/vlans/" + vlan.ID} {
		c.ok(http.StatusNoContent, http.MethodDelete, p, nil, nil)
	}
	c.ok(http.StatusCreated, http.MethodPut, "/api/policies/has-env", map[string]any{"type": "vm", "require": []string{"environment:exists"}}, nil)
	c.ok(http.StatusNoContent, http.MethodDelete, "/api/policies/has-env", nil, nil)
	c.ok(http.StatusCreated, http.MethodPut, "/api/config-contexts/ntp", map[string]any{"scope_kind": "instance", "scope_value": a.ID, "data": map[string]any{"ntp": "192.0.2.1"}}, nil)
	var ke struct{ ID string }
	c.ok(http.StatusCreated, http.MethodPost, "/api/known-errors", map[string]any{"title": "Backups time out", "ci_ids": []string{a.ID}}, &ke)
	var cr struct{ ID string }
	c.ok(http.StatusCreated, http.MethodPost, "/api/change-requests", map[string]any{"title": "Patch app01", "cis": []map[string]string{{"ci_id": a.ID}}}, &cr)
	var dis struct{ ID string }
	c.ok(http.StatusCreated, http.MethodPost, "/api/dismissals", map[string]any{"queue": "placement", "key": "application/cron.service"}, &dis)
	c.ok(http.StatusNoContent, http.MethodDelete, "/api/dismissals/"+dis.ID, nil, nil)
	var rng struct{ ID string }
	c.ok(http.StatusCreated, http.MethodPost, "/api/ip-ranges", map[string]any{"start_address": "192.0.2.100", "end_address": "192.0.2.199", "status": "dhcp"}, &rng)
	c.ok(http.StatusNoContent, http.MethodDelete, "/api/ip-ranges/"+rng.ID, nil, nil)

	u, err := e.st.UpsertUser(ctx, store.UserClaims{Issuer: "https://idp.example.com", Subject: "oid-1", Preferred: "alice", DisplayName: "Alice", Email: "alice@example.com"})
	must(err)
	secret, _, err := e.st.CreateSession(ctx, u.ID, []string{"read"}, time.Hour)
	must(err)
	_, err = e.st.RevokeSession(ctx, alice, secret)
	must(err)

	p := e.page(token, "?limit=500")
	assert.Nil(t, p.Next)
	assert.Nil(t, p.SearchedTo)
	assert.Empty(t, p.Hidden)
	assert.True(t, slices.IsSortedFunc(p.Changes, func(x, y store.Change) int { return cmp.Compare(y.ID, x.ID) }), "newest first")
	assert.Equal(t, slices.Sorted(slices.Values(store.AuditEntities)), entitiesOf(p), "one of every entity")
	assert.Equal(t, "placement: application/cron.service", objectOf(t, p, store.EntityDismissal, dis.ID).Name, "a dismissal taken back, named from its last row")
	assert.Equal(t, "192.0.2.20 (ping)", objectOf(t, p, store.EntitySeenAddress, seen[0].ID).Name, "a deleted sighting, named from its last row")
	assert.Equal(t, "192.0.2.100-192.0.2.199", objectOf(t, p, store.EntityIPRange, rng.ID).Name, "a deleted range, named from its last row")
	id := func(entity string) string {
		for _, c := range p.Changes {
			if c.Entity == entity {
				return c.EntityID
			}
		}
		t.Fatalf("no %s", entity)
		return ""
	}
	for _, want := range []store.AuditObject{
		{Entity: "ci", ID: a.ID, Name: "app01", Type: "vm"},
		{Entity: "ci_type", ID: "vm", Name: "vm"},
		{Entity: "relationship_type", ID: "runs_on", Name: "runs_on"},
		{Entity: "relationship", ID: kept.ID, Type: "runs_on", From: a.ID, To: b.ID},
		{Entity: "relationship", ID: cut.ID, Type: "runs_on", From: b.ID, To: a.ID, Gone: true},
		{Entity: "vlan", ID: vlan.ID, Name: "20 servers (dc1)", Gone: true},
		{Entity: "ip_prefix", ID: prefix.ID, Name: "192.0.2.0/24", Gone: true},
		{Entity: "ip_address", ID: addr.ID, Name: "192.0.2.10", Gone: true},
		{Entity: "policy", ID: id("policy"), Name: "has-env", Gone: true},
		{Entity: "config_context", ID: id("config_context"), Name: "ntp"},
		{Entity: "known_error", ID: ke.ID, Name: "KE-000001 Backups time out"},
		{Entity: "change_request", ID: cr.ID, Name: "CR-000001 Patch app01"},
		{Entity: "api_token", ID: id("api_token"), Name: "admin"},
		{Entity: "app_user", ID: u.ID, Name: "alice"},
		{Entity: "session", ID: id("session"), Name: "alice"},
	} {
		assert.Equal(t, want, objectOf(t, p, want.Entity, want.ID))
	}

	// What a page mentions is named even when it isn't what changed: the
	// CIs a relationship joins, the VLAN in a prefix's diff.
	p = e.page(token, "?entity=ip_prefix")
	assert.Equal(t, "20 servers (dc1)", objectOf(t, p, "vlan", vlan.ID).Name)
	p = e.page(token, "?entity=relationship&entity_id="+cut.ID+"&op=delete")
	require.Len(t, p.Changes, 1)
	assert.Equal(t, "app01", objectOf(t, p, "ci", a.ID).Name)
	assert.Equal(t, "hv-01", objectOf(t, p, "ci", b.ID).Name)

	// A purged session leaves its row, which names nobody.
	conn, err := pgx.Connect(ctx, e.dsn)
	must(err)
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, `DELETE FROM session`)
	must(err)
	p = e.page(token, "?entity=session")
	require.Len(t, p.Changes, 1)
	assert.Equal(t, store.AuditObject{Entity: "session", ID: p.Changes[0].EntityID, Gone: true}, objectOf(t, p, "session", p.Changes[0].EntityID))
}

// TestAuditLogAccess: a reader sees every change but those to tokens,
// people and sessions, whose own history is the admin's.
func TestAuditLogAccess(t *testing.T) {
	ctx := context.Background()
	e := newAuditEnv(t)
	sys := store.Actor{Name: "cli", Source: "cli"}
	_, _, err := e.st.PutCIType(ctx, sys, schema.CIType{Name: "vm", AttributeSchema: json.RawMessage(`{"type":"object","properties":{}}`)}, false)
	require.NoError(t, err)
	u, err := e.st.UpsertUser(ctx, store.UserClaims{Issuer: "https://idp.example.com", Subject: "oid-1", Preferred: "alice", DisplayName: "Alice", Email: "alice@example.com"})
	require.NoError(t, err)
	_, _, err = e.st.CreateSession(ctx, u.ID, []string{"read"}, time.Hour)
	require.NoError(t, err)
	_, err = e.st.RevokeUserSessions(ctx, sys, u.ID)
	require.NoError(t, err)
	reader, editor := e.newToken("reader", "read"), e.newToken("editor", "read", "write")

	p := e.page(token, "")
	assert.Equal(t, []string{"api_token", "app_user", "ci_type", "session"}, entitiesOf(p))
	assert.Empty(t, p.Hidden)
	for name, tok := range map[string]string{"reader": reader, "editor": editor} {
		p := e.page(tok, "")
		assert.Equal(t, []string{"ci_type"}, entitiesOf(p), name)
		assert.Equal(t, store.AdminEntities, p.Hidden, name)
		_, body := e.get(tok, "")
		for _, private := range []string{"alice", "editor", "idp.example.com"} {
			assert.NotContains(t, body, private, name)
		}
		// No filter reaches them either.
		for _, entity := range store.AdminEntities {
			for _, query := range []string{"?entity=" + entity, "?entity=" + entity + "&entity_id=" + u.ID, "?entity=ci," + entity, "?entity=ci&entity=" + entity} {
				code, body := e.get(tok, query)
				assert.Equal(t, http.StatusForbidden, code, "%s %s", name, query)
				assert.Contains(t, body, "admin")
			}
		}
		assert.Empty(t, e.page(tok, "?actor=user:alice").Changes, name)
		p = e.page(tok, "?entity=ci_type")
		assert.Len(t, p.Changes, 1)
		assert.Empty(t, p.Hidden, "nothing asked for was left out")
	}

	// Narrow tokens and no token.
	agent, _, err := e.st.NewToken(ctx, sys, store.TokenSpec{Name: "agent", Scopes: []string{"ingest"}, Grant: &store.Grant{Source: "agent", Scope: map[string]string{"host": "app01"}, Types: []string{"vm"}}})
	require.NoError(t, err)
	zabbix, _, err := e.st.NewToken(ctx, sys, store.TokenSpec{Name: "zabbix", Scopes: []string{"report"}, Grant: &store.Grant{Source: "zabbix"}})
	require.NoError(t, err)
	for _, tok := range []string{agent, zabbix, e.newToken("writer", "write")} {
		code, _ := e.get(tok, "")
		assert.Equal(t, http.StatusForbidden, code)
	}
	code, _ := e.get("", "")
	assert.Equal(t, http.StatusUnauthorized, code)
}

func TestAuditLogFilters(t *testing.T) {
	ctx := context.Background()
	e := newAuditEnv(t)
	sys := store.Actor{Name: "cli", Source: "cli"}
	_, _, err := e.st.PutCIType(ctx, sys, schema.CIType{Name: "vm", AttributeSchema: json.RawMessage(`{"type":"object","properties":{}}`)}, false)
	require.NoError(t, err)
	// A person and a token of one name, and a token whose name has a comma.
	ids := []string{}
	for i, name := range []string{"user:alice", "token:alice", "token:user:alice", "token:a,b"} {
		c, err := e.st.CreateCI(ctx, store.Actor{Name: name, Source: "ui"}, store.NewCI{Type: "vm", Name: fmt.Sprintf("vm-%d", i)})
		require.NoError(t, err)
		ids = append(ids, c.ID)
	}
	owner := "team-web"
	_, err = e.st.UpdateCI(ctx, store.Actor{Name: "user:alice", Source: "api"}, ids[1], store.CIPatch{Owner: &owner})
	require.NoError(t, err)

	found := func(query string) []string {
		t.Helper()
		out := []string{}
		for _, c := range e.page(token, query).Changes {
			out = append(out, c.Op+" "+c.EntityID)
		}
		return out
	}
	create := func(i int) string { return "create " + ids[i] }
	update := func(i int) string { return "update " + ids[i] }
	assert.Equal(t, []string{update(1), create(0)}, found("?actor=user:alice"))
	assert.Equal(t, []string{create(1)}, found("?actor=token:alice"))
	assert.Equal(t, []string{create(2)}, found("?actor=token:user:alice"))
	assert.Equal(t, []string{create(3)}, found("?actor=token:a,b"))
	assert.Equal(t, []string{update(1), create(1), create(0)}, found("?actor=user:alice&actor=token:alice"))
	assert.Equal(t, []string{update(1)}, found("?entity=ci&op=update"))
	assert.Equal(t, []string{update(1), create(3), create(2), create(1), create(0)}, found("?entity=ci&op=update,create"))
	assert.Equal(t, []string{update(1)}, found("?source=api"))
	assert.Equal(t, []string{update(1), create(1)}, found("?entity=ci&entity_id="+url.QueryEscape(ids[1])))
	assert.Empty(t, found("?entity=policy"))
	assert.Empty(t, found("?entity=ci&since=now%2B1h"))
	assert.Len(t, found("?entity=ci&since=1h"), 5)
	assert.Empty(t, found("?entity=ci&until=1h"), "nothing is that old")

	// Paging: each page goes on where the last ended.
	p := e.page(token, "?entity=ci&limit=2")
	require.Len(t, p.Changes, 2)
	require.NotNil(t, p.Next)
	q := e.page(token, fmt.Sprintf("?entity=ci&limit=3&before=%d", *p.Next))
	assert.Len(t, q.Changes, 3)
	assert.Nil(t, q.Next)
	assert.Less(t, q.Changes[0].ID, p.Changes[1].ID)

	for _, bad := range []string{
		"?actr=user:alice", "?entity=host", "?op=retire", "?limit=0", "?limit=501", "?limit=x", "?before=0", "?before=-1",
		"?entity_id=" + ids[0], "?entity=ci,policy&entity_id=" + ids[0], "?since=yesterday", "?since=now-1h&until=now-2h",
		"?limit=1&limit=2", "?offset=5",
	} {
		code, body := e.get(token, bad)
		assert.Equal(t, http.StatusUnprocessableEntity, code, "%s: %s", bad, body)
	}
}

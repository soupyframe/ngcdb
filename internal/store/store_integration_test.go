// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

func TestMain(m *testing.M) { storetest.Main(m) }

var admin = store.Actor{Name: "token:test", Source: "api"}

func applyInfra(t *testing.T, st *store.Store) {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	pack, err := schema.LoadPaths(filepath.Join(filepath.Dir(file), "..", "..", "schema-packs", "infra"))
	require.NoError(t, err)
	ctx := context.Background()
	for _, ct := range pack.CITypes {
		_, res, err := st.PutCIType(ctx, admin, ct, false)
		require.NoError(t, err)
		require.Equal(t, store.Created, res)
	}
	for _, rt := range pack.RelationshipTypes {
		_, res, err := st.PutRelationshipType(ctx, admin, rt, false)
		require.NoError(t, err)
		require.Equal(t, store.Created, res)
	}
}

func raw(s string) json.RawMessage { return json.RawMessage(s) }

func TestTypeApplyIsIdempotentAndVersioned(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	applyInfra(t, st)

	cert, err := st.GetCIType(ctx, "certificate")
	require.NoError(t, err)
	assert.Equal(t, 1, cert.Version)

	_, res, err := st.PutCIType(ctx, admin, cert, false)
	require.NoError(t, err)
	assert.Equal(t, store.Unchanged, res)

	cert.Description = "changed"
	updated, res, err := st.PutCIType(ctx, admin, cert, false)
	require.NoError(t, err)
	assert.Equal(t, store.Updated, res)
	assert.Equal(t, 2, updated.Version)

	h, err := st.EntityHistory(ctx, store.EntityCIType, "certificate", 10)
	require.NoError(t, err)
	require.Len(t, h, 2, "create + one update; the no-op left no entry")
	assert.Equal(t, store.OpUpdate, h[0].Op)

	_, _, err = st.PutCIType(ctx, admin, cert, true)
	assert.ErrorIs(t, err, store.ErrConflict)
}

func TestNewTypeAndFieldWithoutRedeploy(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()

	def := schema.CIType{Name: "widget", AttributeSchema: raw(`{"type":"object","properties":{"colour":{"type":"string"}}}`)}
	_, _, err := st.PutCIType(ctx, admin, def, false)
	require.NoError(t, err)
	c, err := st.CreateCI(ctx, admin, store.NewCI{Type: "widget", Name: "w1", Intended: map[string]json.RawMessage{"colour": raw(`"red"`)}})
	require.NoError(t, err)

	_, err = st.SetAttributes(ctx, admin, c.ID, schema.Intended, map[string]json.RawMessage{"size": raw(`3`)})
	require.Error(t, err, "size isn't in the schema yet")

	// Add the field at runtime: the cached validator must pick up the new version.
	def.AttributeSchema = raw(`{"type":"object","properties":{"colour":{"type":"string"},"size":{"type":"integer"}}}`)
	_, res, err := st.PutCIType(ctx, admin, def, false)
	require.NoError(t, err)
	require.Equal(t, store.Updated, res)
	changed, err := st.SetAttributes(ctx, admin, c.ID, schema.Intended, map[string]json.RawMessage{"size": raw(`3`)})
	require.NoError(t, err)
	assert.Equal(t, []string{"size"}, changed)
}

// webService is a neutral example type with observed keys and a drift
// mapping (the infra pack's certificate type is intended-only).
var webService = schema.CIType{Name: "web_service", IdentityKeys: []string{"name"}, AttributeSchema: raw(`{
	"type": "object",
	"properties": {
		"hostnames": {"type": "array", "items": {"type": "string"},
			"x-ngcdb-kinds": ["intended"], "x-ngcdb-observed-as": "served_names", "x-ngcdb-compare": "set"},
		"served_names": {"type": "array", "items": {"type": "string"}, "x-ngcdb-kinds": ["observed"]},
		"server": {"type": "string", "x-ngcdb-kinds": ["observed"]}
	}
}`)}

func TestAttributesKindsHistoryAndDrift(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	_, _, err := st.PutCIType(ctx, admin, webService, false)
	require.NoError(t, err)

	c, err := st.CreateCI(ctx, admin, store.NewCI{Type: "web_service", Name: "www"})
	require.NoError(t, err)

	_, err = st.SetAttributes(ctx, admin, c.ID, schema.Intended,
		map[string]json.RawMessage{"hostnames": raw(`["www.example.com","example.com"]`)})
	require.NoError(t, err)
	prober := store.Actor{Name: "token:prober", Source: "http-probe"}
	_, err = st.SetAttributes(ctx, prober, c.ID, schema.Observed,
		map[string]json.RawMessage{"served_names": raw(`["www.example.com"]`), "server": raw(`"nginx"`)})
	require.NoError(t, err)

	// Writing the same value again is a no-op with no history entry.
	changed, err := st.SetAttributes(ctx, prober, c.ID, schema.Observed, map[string]json.RawMessage{"server": raw(`"nginx"`)})
	require.NoError(t, err)
	assert.Empty(t, changed)

	// Kind restrictions from the schema hold.
	_, err = st.SetAttributes(ctx, admin, c.ID, schema.Observed, map[string]json.RawMessage{"hostnames": raw(`["x.example.com"]`)})
	_, isProblems := schema.AsProblems(err)
	assert.True(t, isProblems)

	got, err := st.GetCI(ctx, c.ID)
	require.NoError(t, err)
	require.NotNil(t, got.Attributes["hostnames"].Intended)
	assert.Nil(t, got.Attributes["hostnames"].Observed)
	assert.Equal(t, "http-probe", got.Attributes["served_names"].Observed.Source)
	require.Len(t, got.Drift, 1)
	assert.Equal(t, "hostnames", got.Drift[0].Key)
	assert.Equal(t, "served_names", got.Drift[0].ObservedKey)

	h, err := st.History(ctx, c.ID, 50)
	require.NoError(t, err)
	require.Len(t, h, 3) // create, intended hostnames, observed served_names+server
	assert.Equal(t, store.OpCreate, h[2].Op)
	assert.Equal(t, "http-probe", h[0].Source)
	assert.Equal(t, "token:prober", h[0].Actor)
}

func TestChangeLogIsAppendOnly(t *testing.T) {
	st, dsn := storetest.New(t)
	ctx := context.Background()
	applyInfra(t, st)

	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, `UPDATE change_log SET actor = 'mallory'`)
	assert.ErrorContains(t, err, "append-only")
	_, err = conn.Exec(ctx, `DELETE FROM change_log`)
	assert.ErrorContains(t, err, "append-only")
	_, err = conn.Exec(ctx, `TRUNCATE change_log`)
	assert.ErrorContains(t, err, "append-only")
}

func TestRelationshipRules(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	applyInfra(t, st)

	mk := func(typ, name string) string {
		c, err := st.CreateCI(ctx, admin, store.NewCI{Type: typ, Name: name})
		require.NoError(t, err)
		return c.ID
	}
	vm, hv1, hv2, cert := mk("vm", "app01"), mk("server", "hv-01"), mk("server", "hv-02"), mk("certificate", "app.example.com")

	r, res, err := st.PutRelationship(ctx, admin, store.NewRelationship{Type: "runs_on", FromCI: vm, ToCI: hv1, Kind: schema.Intended}, true)
	require.NoError(t, err)
	assert.Equal(t, store.Created, res)

	// many_to_one: the VM can't run on a second server (same kind)...
	_, _, err = st.PutRelationship(ctx, admin, store.NewRelationship{Type: "runs_on", FromCI: vm, ToCI: hv2, Kind: schema.Intended}, true)
	assert.ErrorIs(t, err, store.ErrConflict)
	// ...but an observed edge may disagree with the intended one: that's drift.
	_, _, err = st.PutRelationship(ctx, admin, store.NewRelationship{Type: "runs_on", FromCI: vm, ToCI: hv2, Kind: schema.Observed}, true)
	require.NoError(t, err)

	// End types are enforced.
	_, _, err = st.PutRelationship(ctx, admin, store.NewRelationship{Type: "runs_on", FromCI: hv1, ToCI: vm, Kind: schema.Intended}, true)
	_, isProblems := schema.AsProblems(err)
	assert.True(t, isProblems)

	// Edge attributes are validated.
	_, _, err = st.PutRelationship(ctx, admin, store.NewRelationship{Type: "secured_by", FromCI: vm, ToCI: cert, Kind: schema.Intended, Attributes: raw(`{"port":70000}`)}, true)
	_, isProblems = schema.AsProblems(err)
	assert.True(t, isProblems)
	_, _, err = st.PutRelationship(ctx, admin, store.NewRelationship{Type: "secured_by", FromCI: vm, ToCI: cert, Kind: schema.Intended, Attributes: raw(`{"port":443}`)}, true)
	require.NoError(t, err)

	// History shows the edge on both ends; deleting it is logged too.
	require.NoError(t, st.DeleteRelationship(ctx, admin, r.ID))
	h, err := st.History(ctx, hv1, 10)
	require.NoError(t, err)
	require.Len(t, h, 3) // create hv1, create edge, delete edge
	assert.Equal(t, store.OpDelete, h[0].Op)

	// A CI type in use can't be deleted.
	assert.ErrorIs(t, st.DeleteCIType(ctx, admin, "vm"), store.ErrConflict)
}

func TestLoadLinks(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	applyInfra(t, st)

	mk := func(typ, name, status string) string {
		c, err := st.CreateCI(ctx, admin, store.NewCI{Type: typ, Name: name, Status: status})
		require.NoError(t, err)
		return c.ID
	}
	app01, app02, old01 := mk("vm", "app01", ""), mk("vm", "app02", ""), mk("vm", "old01", "")
	hv, cert := mk("server", "hv-01", ""), mk("certificate", "www.example.com", "")
	put := func(a store.Actor, typ, from, to string, kind schema.Kind, attrs string) {
		t.Helper()
		_, _, err := st.PutRelationship(ctx, a, store.NewRelationship{Type: typ, FromCI: from, ToCI: to, Kind: kind, Attributes: raw(attrs)}, false)
		require.NoError(t, err)
	}
	proxmox := store.Actor{Name: "token:proxmox", Source: "proxmox"}
	gitops := store.Actor{Name: "token:gitops", Source: "gitops"}
	put(admin, "runs_on", app01, hv, schema.Intended, `{}`)
	put(proxmox, "runs_on", app01, hv, schema.Observed, `{}`)
	put(admin, "secured_by", app01, cert, schema.Intended, `{"port":443}`)
	put(gitops, "secured_by", app01, cert, schema.Intended, `{"port":8443}`) // newer source wins
	put(proxmox, "secured_by", app02, cert, schema.Observed, `{"port":443}`)
	put(admin, "secured_by", old01, cert, schema.Intended, `{"port":443}`)
	retired := store.StatusRetired
	_, err := st.UpdateCI(ctx, admin, old01, store.CIPatch{Status: &retired})
	require.NoError(t, err)

	cis, err := st.ListCIs(ctx, store.CIFilter{Limit: 100})
	require.NoError(t, err)
	require.NoError(t, st.LoadLinks(ctx, cis))
	got := map[string]string{}
	for _, c := range cis {
		b, err := json.Marshal(c.Relationships)
		require.NoError(t, err)
		got[c.Name] = string(b)
	}
	assert.JSONEq(t, `{
		"runs_on": [{"id":"`+hv+`","type":"server","name":"hv-01","status":"active","intended":{},"observed":{}}],
		"secured_by": [{"id":"`+cert+`","type":"certificate","name":"www.example.com","status":"active","intended":{"port":8443}}]
	}`, got["app01"])
	assert.JSONEq(t, `{"hosts": [{"id":"`+app01+`","type":"vm","name":"app01","status":"active","intended":{},"observed":{}}]}`, got["hv-01"])
	assert.JSONEq(t, `{"secures": [
		{"id":"`+app01+`","type":"vm","name":"app01","status":"active","intended":{"port":8443}},
		{"id":"`+app02+`","type":"vm","name":"app02","status":"active","observed":{"port":443}}
	]}`, got["www.example.com"], "edges from a retired CI are left out")
	assert.JSONEq(t, `{"secured_by": [{"id":"`+cert+`","type":"certificate","name":"www.example.com","status":"active","intended":{"port":443}}]}`,
		got["old01"], "a retired CI still lists its own links to live CIs")
}

func TestApplicationsAndServices(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	applyInfra(t, st)

	mk := func(typ, name string) string {
		c, err := st.CreateCI(ctx, admin, store.NewCI{Type: typ, Name: name})
		require.NoError(t, err)
		return c.ID
	}
	app01, app02, db01 := mk("vm", "app01"), mk("vm", "app02"), mk("vm", "db01")
	shopApp, pg, shop := mk("application", "shop-web"), mk("application", "shop-db"), mk("service", "shop")
	cert := mk("certificate", "shop.example.com")
	put := func(typ, from, to, attrs string) error {
		_, _, err := st.PutRelationship(ctx, admin, store.NewRelationship{Type: typ, FromCI: from, ToCI: to, Kind: schema.Intended, Attributes: raw(attrs)}, true)
		return err
	}
	// A cluster: one application deployed on several hosts.
	require.NoError(t, put("deployed_on", shopApp, app01, `{}`))
	require.NoError(t, put("deployed_on", shopApp, app02, `{}`))
	require.NoError(t, put("deployed_on", pg, db01, `{}`))
	require.NoError(t, put("depends_on", shopApp, pg, `{"port":5432}`))
	require.NoError(t, put("depends_on", shop, shopApp, `{}`))

	// End types are enforced.
	for name, err := range map[string]error{
		"vm deployed_on vm":             put("deployed_on", app01, db01, `{}`),
		"app deployed_on certificate":   put("deployed_on", shopApp, cert, `{}`),
		"application depends_on vm":     put("depends_on", shopApp, db01, `{}`),
		"certificate depends_on app":    put("depends_on", cert, pg, `{}`),
		"depends_on port out of range":  put("depends_on", shop, pg, `{"port":0}`),
		"depends_on unknown edge field": put("depends_on", shop, pg, `{"protocol":"tcp"}`),
	} {
		_, isProblems := schema.AsProblems(err)
		assert.True(t, isProblems, name)
	}

	// Each end sees the edge under the type or its inverse name.
	cis, err := st.ListCIs(ctx, store.CIFilter{Limit: 100})
	require.NoError(t, err)
	require.NoError(t, st.LoadLinks(ctx, cis))
	names := func(c store.CI, rel string) []string {
		var out []string
		for _, l := range c.Relationships[rel] {
			out = append(out, l.Name)
		}
		return out
	}
	byName := map[string]store.CI{}
	for _, c := range cis {
		byName[c.Name] = c
	}
	assert.Equal(t, []string{"app01", "app02"}, names(byName["shop-web"], "deployed_on"))
	assert.Equal(t, []string{"shop-db"}, names(byName["shop-web"], "depends_on"))
	assert.Equal(t, []string{"shop"}, names(byName["shop-web"], "depended_on_by"))
	assert.Equal(t, []string{"shop-web"}, names(byName["app01"], "hosts_applications"))
	assert.Equal(t, []string{"shop-web"}, names(byName["shop-db"], "depended_on_by"))
	assert.JSONEq(t, `{"port":5432}`, string(byName["shop-db"].Relationships["depended_on_by"][0].Intended))
}

func TestTokens(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()

	created, err := st.EnsureBootstrapToken(ctx, "ngcdb_bootstrap_test_token_value")
	require.NoError(t, err)
	assert.True(t, created)
	created, err = st.EnsureBootstrapToken(ctx, "ngcdb_another_token_value_1234")
	require.NoError(t, err)
	assert.False(t, created, "only when no token exists")

	tok, err := st.LookupToken(ctx, "ngcdb_bootstrap_test_token_value")
	require.NoError(t, err)
	assert.Equal(t, "admin", tok.Name)
	assert.True(t, tok.HasScope(store.ScopeWrite))
	assert.True(t, tok.HasScope(store.ScopeAdmin))

	_, err = st.LookupToken(ctx, "ngcdb_wrong")
	assert.ErrorIs(t, err, store.ErrBadToken)

	plain, err := st.CreateToken(ctx, admin, "reader", "", []string{store.ScopeRead})
	require.NoError(t, err)
	tok, err = st.LookupToken(ctx, plain)
	require.NoError(t, err)
	assert.False(t, tok.HasScope(store.ScopeWrite))
}

// A revoked token stops authenticating at once, drops out of the default
// list, and frees its name for a new token.
func TestRevokeToken(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	alice, err := st.CreateToken(ctx, admin, "alice", "", nil)
	require.NoError(t, err)
	_, err = st.CreateToken(ctx, admin, "bob", "", []string{store.ScopeRead})
	require.NoError(t, err)
	_, err = st.CreateToken(ctx, admin, "alice", "", nil)
	assert.ErrorIs(t, err, store.ErrConflict, "two active tokens can't share a name")

	toks, err := st.ListTokens(ctx, false)
	require.NoError(t, err)
	require.Len(t, toks, 2)
	assert.Equal(t, "alice", toks[0].Name)
	assert.Equal(t, "bob", toks[1].Name)
	assert.Nil(t, toks[0].RevokedAt)

	revoked, err := st.RevokeToken(ctx, admin, "alice")
	require.NoError(t, err)
	assert.Equal(t, toks[0].ID, revoked.ID)
	require.NotNil(t, revoked.RevokedAt)
	_, err = st.LookupToken(ctx, alice)
	assert.ErrorIs(t, err, store.ErrBadToken)
	_, err = st.RevokeToken(ctx, admin, "alice")
	assert.ErrorIs(t, err, store.ErrNotFound, "already revoked")

	toks, err = st.ListTokens(ctx, false)
	require.NoError(t, err)
	require.Len(t, toks, 1)
	assert.Equal(t, "bob", toks[0].Name)
	toks, err = st.ListTokens(ctx, true)
	require.NoError(t, err)
	assert.Len(t, toks, 2)

	// The name is free again; revoking by ID works too (any case).
	again, err := st.CreateToken(ctx, admin, "alice", "", nil)
	require.NoError(t, err)
	tok, err := st.LookupToken(ctx, again)
	require.NoError(t, err)
	_, err = st.RevokeToken(ctx, admin, strings.ToUpper(tok.ID))
	require.NoError(t, err)
	_, err = st.LookupToken(ctx, again)
	assert.ErrorIs(t, err, store.ErrBadToken)

	_, err = st.RevokeToken(ctx, admin, "nobody")
	assert.ErrorIs(t, err, store.ErrNotFound)
}

// Two admins revoking each other at once leave one: the API never revokes
// the last active admin token. The CLI may.
func TestRevokeKeepsAnAdmin(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	for range 10 {
		codes := make(chan error, 2)
		for _, name := range []string{"a", "b"} {
			_, err := st.CreateToken(ctx, admin, name, "", []string{store.ScopeAdmin})
			require.NoError(t, err)
		}
		for _, name := range []string{"a", "b"} {
			go func() {
				_, err := st.RevokeTokenKeepAdmin(ctx, admin, name)
				codes <- err
			}()
		}
		refused := 0
		for range 2 {
			if err := <-codes; err != nil {
				assert.ErrorIs(t, err, store.ErrConflict)
				refused++
			}
		}
		assert.Equal(t, 1, refused)

		left, err := st.ListTokens(ctx, false)
		require.NoError(t, err)
		require.Len(t, left, 1)
		assert.Equal(t, []string{"read", "write", "admin"}, left[0].Scopes)
		h, err := st.EntityHistory(ctx, store.EntityAPIToken, left[0].ID, 10)
		require.NoError(t, err)
		assert.Len(t, h, 1, "a refused revocation is not logged")
		_, err = st.RevokeToken(ctx, admin, left[0].ID)
		require.NoError(t, err)
	}
}

// A type that is deleted and created again starts at version 1 with a new
// schema: the cached validator of the old type must not be reused.
func TestRecreatedTypeUsesItsNewSchema(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	_, _, err := st.PutCIType(ctx, admin, schema.CIType{Name: "gizmo",
		AttributeSchema: raw(`{"type":"object","properties":{"size":{"type":"integer"}}}`)}, false)
	require.NoError(t, err)
	// A rejected write compiles and caches the validator and leaves no CI behind.
	_, err = st.CreateCI(ctx, admin, store.NewCI{Type: "gizmo", Name: "x", Intended: map[string]json.RawMessage{"size": raw(`"big"`)}})
	require.Error(t, err)

	require.NoError(t, st.DeleteCIType(ctx, admin, "gizmo"))
	ct, _, err := st.PutCIType(ctx, admin, schema.CIType{Name: "gizmo",
		AttributeSchema: raw(`{"type":"object","properties":{"colour":{"type":"string"}}}`)}, false)
	require.NoError(t, err)
	require.Equal(t, 1, ct.Version)

	_, err = st.CreateCI(ctx, admin, store.NewCI{Type: "gizmo", Name: "x", Intended: map[string]json.RawMessage{"colour": raw(`"red"`)}})
	assert.NoError(t, err, "colour is in the new schema")
	_, err = st.CreateCI(ctx, admin, store.NewCI{Type: "gizmo", Name: "y", Intended: map[string]json.RawMessage{"size": raw(`3`)}})
	assert.Error(t, err, "size was only in the old schema")
}

// Attribute values larger than a btree index entry (about 2.7 kB) must be
// storable, and identity lookups must still find them.
func TestLargeAttributeValue(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	applyInfra(t, st)

	domains := make([]string, 400)
	for i := range domains {
		domains[i] = fmt.Sprintf("%x.example.com", sha256.Sum256([]byte{byte(i), byte(i >> 8)}))[:40] + ".example.com"
	}
	big, err := json.Marshal(domains)
	require.NoError(t, err)
	require.Greater(t, len(big), 10000)

	c, err := st.CreateCI(ctx, admin, store.NewCI{Type: "certificate", Name: "big.example.com",
		Intended: map[string]json.RawMessage{"domains": big}})
	require.NoError(t, err)

	id, err := st.FindCIByIdentity(ctx, "certificate", "domains", big)
	require.NoError(t, err)
	assert.Equal(t, c.ID, id)
	_, err = st.FindCIByIdentity(ctx, "certificate", "domains", raw(`["other.example.com"]`))
	assert.ErrorIs(t, err, store.ErrNotFound)

	// A negative offset is treated as zero rather than failing in SQL.
	cis, err := st.ListCIs(ctx, store.CIFilter{Offset: -1})
	require.NoError(t, err)
	assert.Len(t, cis, 1)
}

// With x-ngcdb-sources, the most trusted source's value is the effective
// one, however old; without it, the most recent write wins.
func TestSourcePrecedence(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	def := schema.CIType{Name: "gadget", AttributeSchema: raw(`{
		"type": "object",
		"x-ngcdb-sources": ["proxmox", "ansible-facts"],
		"properties": {
			"vcpus": {"type": "integer"},
			"os": {"type": "string", "x-ngcdb-sources": ["ansible-facts"]}
		}
	}`)}
	_, _, err := st.PutCIType(ctx, admin, def, false)
	require.NoError(t, err)
	c, err := st.CreateCI(ctx, admin, store.NewCI{Type: "gadget", Name: "app01"})
	require.NoError(t, err)

	proxmox := store.Actor{Name: "token:proxmox", Source: "proxmox"}
	facts := store.Actor{Name: "token:facts", Source: "ansible-facts"}
	observe := func(a store.Actor, key, value string) {
		t.Helper()
		_, err := st.SetAttributes(ctx, a, c.ID, schema.Observed, map[string]json.RawMessage{key: raw(value)})
		require.NoError(t, err)
	}
	observe(facts, "os", `"Rocky 9.4"`)
	observe(proxmox, "vcpus", `4`)
	observe(proxmox, "os", `"l26"`)
	observe(facts, "vcpus", `3`) // newer, but less trusted
	observe(admin, "vcpus", `8`) // newest, from an unlisted source

	got, err := st.GetCI(ctx, c.ID)
	require.NoError(t, err)
	vcpus := got.Attributes["vcpus"]
	assert.JSONEq(t, `4`, string(vcpus.Observed.Value))
	assert.Equal(t, "proxmox", vcpus.Observed.Source)
	require.Len(t, vcpus.Other, 2)
	assert.Equal(t, "ansible-facts", vcpus.Other[0].Source, "others follow the ranking")
	assert.Equal(t, "api", vcpus.Other[1].Source)
	osAttr := got.Attributes["os"]
	assert.JSONEq(t, `"Rocky 9.4"`, string(osAttr.Observed.Value), "the property's own ranking wins")
	assert.Equal(t, "ansible-facts", osAttr.Observed.Source)

	// Drift compares with the effective (trusted) value.
	_, err = st.SetAttributes(ctx, admin, c.ID, schema.Intended, map[string]json.RawMessage{"vcpus": raw(`4`)})
	require.NoError(t, err)
	got, err = st.GetCI(ctx, c.ID)
	require.NoError(t, err)
	assert.Empty(t, got.Drift)

	// Drop the ranking: the most recent write wins again, with no restart.
	def.AttributeSchema = raw(`{"type":"object","properties":{"vcpus":{"type":"integer"},"os":{"type":"string"}}}`)
	_, _, err = st.PutCIType(ctx, admin, def, false)
	require.NoError(t, err)
	got, err = st.GetCI(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, "api", got.Attributes["vcpus"].Observed.Source)
	assert.Equal(t, "proxmox", got.Attributes["os"].Observed.Source)
	require.Len(t, got.Drift, 1)
	assert.JSONEq(t, `8`, string(got.Drift[0].Observed))
}

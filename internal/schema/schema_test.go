// SPDX-License-Identifier: AGPL-3.0-only

package schema_test

import (
	"encoding/json"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/schema"
)

func infraPackDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok)
	return filepath.Join(filepath.Dir(file), "..", "..", "schema-packs", "infra")
}

func loadInfra(t *testing.T) *schema.Pack {
	t.Helper()
	pack, err := schema.LoadPaths(infraPackDir(t))
	require.NoError(t, err)
	return pack
}

func ciType(t *testing.T, pack *schema.Pack, name string) schema.CIType {
	t.Helper()
	for _, ct := range pack.CITypes {
		if ct.Name == name {
			return ct
		}
	}
	t.Fatalf("type %q not in pack", name)
	return schema.CIType{}
}

func TestInfraPackLoads(t *testing.T) {
	pack := loadInfra(t)
	var names []string
	for _, ct := range pack.CITypes {
		names = append(names, ct.Name)
	}
	assert.ElementsMatch(t, []string{"application", "backup_datastore", "certificate", "cluster", "container", "database", "endpoint", "management_controller", "server", "service", "vip", "vm",
		"aks_cluster", "api_connection", "api_management_api", "api_management_service", "app_service_plan", "app_service_site", "azure_sql_server", "cosmosdb_account", "event_grid_topic", "logic_app_workflow", "service_principal", "servicebus_entity", "servicebus_namespace", "storage_account"}, names)
	require.Len(t, pack.RelationshipTypes, 18)
	assert.Equal(t, schema.ManyToOne, pack.RelationshipTypes[0].Cardinality)
	for _, ct := range pack.CITypes {
		assert.Equal(t, ct.Name == "vm" || ct.Name == "server", schema.InventoryHost(ct.AttributeSchema),
			"%s: only hosts are in the Ansible inventory", ct.Name)
	}
}

func TestApplicationAndServiceTypes(t *testing.T) {
	pack := loadInfra(t)
	app, err := schema.Compile("ci_type/application", ciType(t, pack, "application").AttributeSchema)
	require.NoError(t, err)
	assert.NoError(t, app.ValidateValue("product", schema.Intended, json.RawMessage(`"postgresql"`)))
	assert.NoError(t, app.ValidateValue("product", schema.Intended, json.RawMessage(`"Example Shop Suite"`)), "the vendor's own name, not a slug")
	assert.Error(t, app.ValidateValue("product", schema.Intended, json.RawMessage(`""`)))
	assert.Error(t, app.ValidateValue("version", schema.Intended, json.RawMessage(`"16.4"`)), "versions are the packages' on the hosts")
	assert.NoError(t, app.ValidateValue("url", schema.Intended, json.RawMessage(`"https://shop.example.com/"`)))
	assert.Error(t, app.ValidateValue("url", schema.Intended, json.RawMessage(`"not a url"`)))
	assert.Error(t, app.ValidateValue("listen_ports", schema.Observed, json.RawMessage(`[443, 443]`)))
	assert.Equal(t, []schema.Drift(nil), app.Drift(
		map[string]json.RawMessage{"listen_ports": json.RawMessage(`[80, 443]`)},
		map[string]json.RawMessage{"listen_ports": json.RawMessage(`[443, 80]`)}), "ports compare as a set")

	svc, err := schema.Compile("ci_type/service", ciType(t, pack, "service").AttributeSchema)
	require.NoError(t, err)
	assert.NoError(t, svc.ValidateValue("criticality", schema.Intended, json.RawMessage(`"high"`)))
	assert.Error(t, svc.ValidateValue("criticality", schema.Observed, json.RawMessage(`"high"`)), "services are declared, not discovered")
	assert.NoError(t, svc.ValidateValue("support_hours", schema.Intended, json.RawMessage(`"24x7"`)))
	assert.NoError(t, svc.ValidateValue("environment", schema.Intended, json.RawMessage(`"prod"`)))
}

func TestCertificateHoldsIntendedFieldsOnly(t *testing.T) {
	cert := ciType(t, loadInfra(t), "certificate")
	c, err := schema.Compile("ci_type/certificate", cert.AttributeSchema)
	require.NoError(t, err)

	ok := json.RawMessage(`["www.example.com","*.example.com"]`)
	assert.NoError(t, c.ValidateValue("domains", schema.Intended, ok))
	assert.Error(t, c.ValidateValue("domains", schema.Observed, ok), "domains is intended-only")
	assert.NoError(t, c.ValidateValue("challenge", schema.Intended, json.RawMessage(`"dns-01"`)))
	assert.Error(t, c.ValidateValue("challenge", schema.Intended, json.RawMessage(`"email"`)))
	assert.Error(t, c.ValidateValue("deploy_targets", schema.Intended, json.RawMessage(`["app01.example.local:443"]`)),
		"where a certificate is served is a secured_by edge, not an attribute")

	err = c.ValidateValue("domains", schema.Intended, json.RawMessage(`["not a host"]`))
	require.Error(t, err)
	p, isProblems := schema.AsProblems(err)
	require.True(t, isProblems)
	assert.Contains(t, p[0], "domains")

	// ngcdb keeps no observed certificate state.
	for _, key := range []string{"domains", "challenge", "environment"} {
		assert.Error(t, c.ValidateValue(key, schema.Observed, json.RawMessage(`null`)), key)
	}
	assert.Error(t, c.ValidateValue("not_after", schema.Observed, json.RawMessage(`"2027-01-01T00:00:00Z"`)), "unknown keys are rejected")
}

// webService compiles the neutral example type in testdata, which has
// observed keys and a drift mapping.
func webService(t *testing.T) *schema.Compiled {
	t.Helper()
	pack, err := schema.LoadPaths(filepath.Join("testdata", "web_service.yaml"))
	require.NoError(t, err)
	ws := ciType(t, pack, "web_service")
	c, err := schema.Compile("ci_type/web_service", ws.AttributeSchema)
	require.NoError(t, err)
	return c
}

func TestKindsAndFormat(t *testing.T) {
	c := webService(t)

	ok := json.RawMessage(`["www.example.com","example.com"]`)
	assert.NoError(t, c.ValidateValue("hostnames", schema.Intended, ok))
	assert.Error(t, c.ValidateValue("hostnames", schema.Observed, ok), "hostnames is intended-only")
	assert.NoError(t, c.ValidateValue("served_names", schema.Observed, ok))
	assert.Error(t, c.ValidateValue("served_names", schema.Intended, ok), "served_names is observed-only")

	assert.Error(t, c.ValidateValue("last_checked", schema.Observed, json.RawMessage(`"tomorrow"`)), "format is asserted")
	assert.NoError(t, c.ValidateValue("last_checked", schema.Observed, json.RawMessage(`"2027-01-01T00:00:00Z"`)))
	assert.Error(t, c.ValidateValue("bogus", schema.Intended, json.RawMessage(`1`)), "unknown keys are rejected")
}

func TestDriftUsesObservedAsAndSetCompare(t *testing.T) {
	c := webService(t)

	intended := map[string]json.RawMessage{"hostnames": json.RawMessage(`["a.example.com","b.example.com"]`)}

	// Same names, different order: no drift.
	assert.Empty(t, c.Drift(intended, map[string]json.RawMessage{"served_names": json.RawMessage(`["b.example.com","a.example.com"]`)}))
	// Nothing observed yet: no drift.
	assert.Empty(t, c.Drift(intended, nil))
	// Missing name: drift, reported against the observed key.
	d := c.Drift(intended, map[string]json.RawMessage{"served_names": json.RawMessage(`["a.example.com"]`)})
	require.Len(t, d, 1)
	assert.Equal(t, "hostnames", d[0].Key)
	assert.Equal(t, "served_names", d[0].ObservedKey)
}

func TestCheckRejectsBadDefinitions(t *testing.T) {
	cases := map[string]string{
		"bad name": `kind: ci_type
name: Bad-Name`,
		"identity not a prop": `kind: ci_type
name: x
identity_keys: [serial]`,
		"bad kinds": `kind: ci_type
name: x
attribute_schema:
  type: object
  properties:
    a: {type: string, x-ngcdb-kinds: [desired]}`,
		"observed-as missing": `kind: ci_type
name: x
attribute_schema:
  type: object
  properties:
    a: {type: string, x-ngcdb-observed-as: b}`,
		"invalid json schema": `kind: ci_type
name: x
attribute_schema:
  type: object
  properties:
    a: {type: 7}`,
		"unknown field": `kind: ci_type
name: x
colour: blue`,
		"bad cardinality": `kind: relationship_type
name: r
inverse_name: rr
cardinality: lots`,
		"unknown kind": `kind: widget
name: x`,
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := schema.Parse("test.yaml", []byte(doc))
			assert.Error(t, err)
		})
	}
}

func TestSameCITypeIgnoresFormatting(t *testing.T) {
	a := schema.CIType{Name: "x", AttributeSchema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}}}`)}
	b := schema.CIType{Name: "x", IdentityKeys: []string{}, AttributeSchema: json.RawMessage("{\n \"properties\": {\"a\": {\"type\": \"string\"}}, \"type\": \"object\"}"), Version: 3}
	assert.True(t, schema.SameCIType(a, b))
	b.Description = "changed"
	assert.False(t, schema.SameCIType(a, b))
}

func TestAdditionalProperties(t *testing.T) {
	c, err := schema.Compile("t", json.RawMessage(`{"type":"object","additionalProperties":{"type":"string"}}`))
	require.NoError(t, err)
	assert.NoError(t, c.ValidateValue("anything", schema.Observed, json.RawMessage(`"x"`)))
	assert.Error(t, c.ValidateValue("anything", schema.Observed, json.RawMessage(`1`)))
}

// The cache must not hand back a validator for a different schema that
// happens to carry the same id and version (a type deleted and recreated).
func TestCacheKeysOnSchemaNotOnlyVersion(t *testing.T) {
	c := schema.NewCache()
	first, err := c.Get("ci_type/gizmo", 1, json.RawMessage(`{"type":"object","properties":{"size":{"type":"integer"}}}`))
	require.NoError(t, err)
	same, err := c.Get("ci_type/gizmo", 1, json.RawMessage(`{"type":"object","properties":{"size":{"type":"integer"}}}`))
	require.NoError(t, err)
	assert.Same(t, first, same, "unchanged schema is served from the cache")

	other, err := c.Get("ci_type/gizmo", 1, json.RawMessage(`{"type":"object","properties":{"colour":{"type":"string"}}}`))
	require.NoError(t, err)
	assert.True(t, other.Has("colour"))
	assert.False(t, other.Has("size"))
}

// Databases, clusters and virtual addresses (docs/modelling.md, section 6).
func TestClusterTypes(t *testing.T) {
	pack := loadInfra(t)
	compile := func(name string) *schema.Compiled {
		c, err := schema.Compile("ci_type/"+name, ciType(t, pack, name).AttributeSchema)
		require.NoError(t, err)
		return c
	}
	db := compile("database")
	assert.NoError(t, db.ValidateValue("database_ref", schema.Observed, json.RawMessage(`"mssql@sql01/Orders"`)))
	assert.Error(t, db.ValidateValue("database_ref", schema.Observed, json.RawMessage(`"Orders"`)), "a name alone repeats across instances")
	assert.Error(t, db.ValidateValue("database_ref", schema.Intended, json.RawMessage(`"mssql@sql01/Orders"`)), "collectors set it")
	assert.Equal(t, []string{"database_ref", "azure_resource_id"}, ciType(t, pack, "database").IdentityKeys, "Azure databases by their ARM ID")

	cl := compile("cluster")
	assert.NoError(t, cl.ValidateValue("mode", schema.Intended, json.RawMessage(`"active_passive"`)))
	assert.Error(t, cl.ValidateValue("mode", schema.Intended, json.RawMessage(`"hot_standby"`)))
	assert.NoError(t, cl.ValidateValue("product", schema.Intended, json.RawMessage(`"mssql-availability-group"`)))

	vip := compile("vip")
	assert.Equal(t, []string{"address"}, vip.IPKeys(), "IPAM and resolve find a CI by its virtual address")
	assert.NoError(t, vip.ValidateValue("address", schema.Intended, json.RawMessage(`"192.0.2.50"`)))
	assert.NoError(t, vip.ValidateValue("address", schema.Intended, json.RawMessage(`"2001:db8::50"`)))
	assert.Error(t, vip.ValidateValue("address", schema.Intended, json.RawMessage(`"ag-prod-listener"`)))
	assert.NoError(t, vip.ValidateValue("dns_name", schema.Intended, json.RawMessage(`"ag-prod-listener.example.local"`)))
	assert.Equal(t, []string{"address", "dns_name"}, ciType(t, pack, "vip").IdentityKeys)

	rels := map[string]schema.RelationshipType{}
	for _, rt := range pack.RelationshipTypes {
		rels[rt.Name] = rt
	}
	assert.Equal(t, schema.Impact{Direction: "none", Mode: "none"}, rels["held_by"].Impact, "where a VIP is now never carries impact")
	assert.Equal(t, "full", rels["hosted_in"].Impact.Mode)
	assert.Equal(t, "impact", schema.ImpactModeKey(rels["depends_on"].AttributeSchema), "one dependency can be marked full")
	for _, name := range []string{"has_member", "deployed_on", "routes_to"} {
		assert.Equal(t, "redundant", rels[name].Impact.Mode, "%s: down only when every member is", name)
	}
	assert.Equal(t, "full", rels["fronts"].Impact.Mode)
	assert.Contains(t, rels["deployed_on"].ToTypes, "cluster", "a failover cluster instance runs on its cluster")
	assert.Subset(t, rels["depends_on"].ToTypes, []string{"database", "vip"})
	var rollups []string
	for _, r := range rels["depends_on"].Rollups {
		rollups = append(rollups, r.Name)
	}
	assert.Equal(t, []string{"host", "application", "service"}, rollups, "observed traffic rolls up to depends_on")
}

func TestRelationshipTypeImpactMode(t *testing.T) {
	rt := func(props string) schema.RelationshipType {
		return schema.RelationshipType{Name: "depends_on", InverseName: "depended_on_by",
			AttributeSchema: json.RawMessage(`{"type":"object","properties":{` + props + `}}`)}
	}
	ok := rt(`"impact":{"type":"string","enum":["full","degraded"],"x-ngcdb-impact-mode":true}`)
	require.NoError(t, ok.Check())
	assert.Equal(t, "impact", schema.ImpactModeKey(ok.AttributeSchema))
	assert.Empty(t, schema.ImpactModeKey(rt(`"port":{"type":"integer"}`).AttributeSchema))

	for props, want := range map[string]string{
		`"impact":{"type":"string","x-ngcdb-impact-mode":true}`:                                             "needs an enum",
		`"impact":{"type":"string","enum":["full","fatal"],"x-ngcdb-impact-mode":true}`:                     `"fatal"`,
		`"impact":{"type":"string","enum":["full"],"x-ngcdb-impact-mode":"yes"}`:                            "must be true",
		`"a":{"enum":["full"],"x-ngcdb-impact-mode":true},"b":{"enum":["none"],"x-ngcdb-impact-mode":true}`: "only one property",
	} {
		bad := rt(props)
		err := bad.Check()
		require.Error(t, err, props)
		assert.Contains(t, err.Error(), want, props)
	}
}

func TestRelationshipTypeRollups(t *testing.T) {
	base := func() schema.RelationshipType {
		return schema.RelationshipType{Name: "depends_on", InverseName: "depended_on_by",
			Rollups: []schema.Rollup{{Name: "host", Path: []string{"connects_to|consumes", "listens_on"}}}}
	}
	ok := base()
	require.NoError(t, ok.Check())
	assert.Equal(t, [][]string{{"connects_to", "consumes"}, {"listens_on"}}, ok.Rollups[0].Steps())
	assert.Contains(t, ok.Definition(), `"rollups"`)
	assert.True(t, schema.SameRelationshipType(ok, base()))
	other := base()
	other.Rollups[0].Path = []string{"connects_to", "listens_on"}
	assert.False(t, schema.SameRelationshipType(ok, other), "a changed rule is a changed type")
	plain := schema.RelationshipType{Name: "runs_on", InverseName: "hosts"}
	require.NoError(t, plain.Check())
	assert.NotContains(t, plain.Definition(), "rollups", "types without rules read as before")

	bad := base()
	bad.Rollups = append(bad.Rollups,
		schema.Rollup{Name: "host", Path: []string{"listens_on"}},
		schema.Rollup{Name: "Bad", FromTypes: []string{"Vm"}},
		schema.Rollup{Name: "steps", Path: []string{"a||b", "c d"}},
	)
	err := bad.Check()
	require.Error(t, err)
	for _, want := range []string{`"host" used twice`, `name "Bad"`, `type "Vm"`, "at least one step", `"a||b"`, `"c d"`} {
		assert.Contains(t, err.Error(), want)
	}
}

func TestRelationshipTypeRollupMatch(t *testing.T) {
	rt := func(m schema.RollupMatch, path ...string) schema.RelationshipType {
		return schema.RelationshipType{Name: "depends_on", InverseName: "depended_on_by",
			Rollups: []schema.Rollup{{Name: "application", Path: path, Match: &m}}}
	}
	path := []string{"deployed_on", "connects_to|consumes", "exposed_by"}
	ok := rt(schema.RollupMatch{Step: path[1], Attribute: "processes", Names: path[0]}, path...)
	require.NoError(t, ok.Check())
	assert.Contains(t, ok.Definition(), `"match"`)
	other := rt(schema.RollupMatch{Step: path[1], Attribute: "services", Names: path[0]}, path...)
	require.NoError(t, other.Check())
	assert.False(t, schema.SameRelationshipType(ok, other), "a changed match is a changed type")

	for want, bad := range map[string]schema.RelationshipType{
		`match.step: "connects_to" is not a step`: rt(schema.RollupMatch{Step: "connects_to", Attribute: "processes", Names: path[0]}, path...),
		`comes after`:           rt(schema.RollupMatch{Step: path[1], Attribute: "processes", Names: path[2]}, path...),
		`more than once`:        rt(schema.RollupMatch{Step: "a", Attribute: "processes", Names: "a"}, "a", "a"),
		`match.attribute: "P-"`: rt(schema.RollupMatch{Step: path[1], Attribute: "P-", Names: path[0]}, path...),
	} {
		err := bad.Check()
		require.Error(t, err, want)
		assert.Contains(t, err.Error(), want)
	}
}

func TestRelationshipTypeDeclaredBy(t *testing.T) {
	base := func() schema.RelationshipType {
		return schema.RelationshipType{Name: "depends_on", InverseName: "depended_on_by", DeclaredBy: []string{"azure"}}
	}
	ok := base()
	require.NoError(t, ok.Check())
	assert.Contains(t, ok.Definition(), `"declared_by"`)
	assert.True(t, schema.SameRelationshipType(ok, base()))
	other := base()
	other.DeclaredBy = nil
	assert.False(t, schema.SameRelationshipType(ok, other), "a changed list is a changed type")
	assert.NotContains(t, other.Definition(), "declared_by", "types without it read as before")

	bad := base()
	bad.DeclaredBy = []string{"azure", "Azure", "azure"}
	err := bad.Check()
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"Azure" is not a source name`)
	assert.Contains(t, err.Error(), `"azure" listed twice`)

	var depends schema.RelationshipType
	for _, rt := range loadInfra(t).RelationshipTypes {
		if rt.Name == "depends_on" {
			depends = rt
		}
	}
	assert.Equal(t, []string{"azure"}, depends.DeclaredBy, "Azure's edges come from configuration")
}

// A container is known by its host and Compose service or name, never by
// the engine's container ID, which changes on every recreate.
func TestManagementControllerType(t *testing.T) {
	pack := loadInfra(t)
	var mc schema.CIType
	for _, ct := range pack.CITypes {
		if ct.Name == "management_controller" {
			mc = ct
		}
	}
	require.Equal(t, "management_controller", mc.Name)
	assert.Equal(t, []string{"mac_address", "fqdn", "name"}, mc.IdentityKeys)
	assert.Contains(t, string(mc.AttributeSchema), `"x-ngcdb-detail":true`, "a detail of its server")
	c, err := schema.Compile(mc.Name, mc.AttributeSchema)
	require.NoError(t, err)
	assert.True(t, c.IsVersion("firmware_version"))
	assert.Equal(t, []string{"address"}, c.IPKeys(), "IPAM counts the controller's address")
	for _, k := range c.Keys() {
		assert.NotContains(t, k, "password", "no credentials, ever")
		assert.NotContains(t, k, "user", "no credentials, ever")
	}

	var manages schema.RelationshipType
	for _, rt := range pack.RelationshipTypes {
		if rt.Name == "manages" {
			manages = rt
		}
	}
	require.Equal(t, "manages", manages.Name)
	assert.Equal(t, schema.OneToOne, manages.Cardinality)
	assert.Equal(t, "none", string(manages.Impact.Mode), "a controller failing never takes its server down")
}

func TestContainerType(t *testing.T) {
	pack := loadInfra(t)
	ct := ciType(t, pack, "container")
	assert.Equal(t, []string{"container_ref"}, ct.IdentityKeys)
	c, err := schema.Compile("ci_type/container", ct.AttributeSchema)
	require.NoError(t, err)
	val := func(key, v string) error {
		return c.ValidateValue(key, schema.Observed, json.RawMessage(strconv.Quote(v)))
	}
	assert.NoError(t, val("container_ref", "app01.example.local/shop/web"))
	assert.NoError(t, val("container_ref", "app01.example.local/registry"))
	assert.Error(t, val("container_ref", "app01.example.local"))
	assert.Error(t, val("container_id", "0123abcd"), "no container ID attribute")
}

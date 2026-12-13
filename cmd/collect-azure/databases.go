// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/soupyframe/ngcdb/ingest"
)

// Azure SQL and Cosmos DB, as Resource Graph spells them. The databases go
// to the infra pack's generic database type, hosted_in their server or
// account, so Azure and on-premises databases are one list.
const (
	typeSQLServer = "microsoft.sql/servers"
	typeSQLDB     = "microsoft.sql/servers/databases"
	typeSQLMI     = "microsoft.sql/managedinstances"
	typeSQLMIDB   = "microsoft.sql/managedinstances/databases"
	typeCosmos    = "microsoft.documentdb/databaseaccounts"
)

// parentID is the resource a child resource's ARM ID names before its own
// two segments: a database's server.
func parentID(id string) string {
	parts := strings.Split(strings.TrimRight(id, "/"), "/")
	if len(parts) < 3 {
		return ""
	}
	return strings.ToLower(strings.Join(parts[:len(parts)-2], "/"))
}

func hostedIn(ciType, id string) ingest.Edge {
	return ingest.Edge{Type: "hosted_in", To: ingest.Ref{Type: ciType,
		Identity: map[string]json.RawMessage{"azure_resource_id": jsonValue(id)}}}
}

// entraOnly is whether a server's administrators block enforces Entra-only
// authentication; nil if it doesn't say.
type sqlAdministrators struct {
	EntraOnly *bool `json:"azureADOnlyAuthentication"`
}

func sqlServerItem(r resource, sub subscription) (ingest.Item, string) {
	item, obs := baseItem("azure_sql_server", r, sub)
	var p struct {
		FQDN                string             `json:"fullyQualifiedDomainName"`
		Version             string             `json:"version"`
		State               string             `json:"state"`
		PublicNetworkAccess string             `json:"publicNetworkAccess"`
		MinimalTLSVersion   string             `json:"minimalTlsVersion"`
		Administrators      *sqlAdministrators `json:"administrators"`
	}
	_ = json.Unmarshal(r.Properties, &p)
	obs.str("server_kind", "logical_server")
	obs.str("fqdn", strings.ToLower(p.FQDN))
	obs.str("version", p.Version)
	obs.str("state", p.State)
	obs.str("public_network_access", p.PublicNetworkAccess)
	obs.str("minimal_tls_version", p.MinimalTLSVersion)
	if p.Administrators != nil {
		obs.boolp("entra_only_auth", p.Administrators.EntraOnly)
	}
	return item, strings.ToLower(p.FQDN)
}

func sqlMIItem(r resource, sub subscription) (ingest.Item, string) {
	item, obs := baseItem("azure_sql_server", r, sub)
	var sku struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(r.SKU, &sku)
	var p struct {
		FQDN                string             `json:"fullyQualifiedDomainName"`
		State               string             `json:"state"`
		PublicNetworkAccess string             `json:"publicNetworkAccess"`
		MinimalTLSVersion   string             `json:"minimalTlsVersion"`
		Administrators      *sqlAdministrators `json:"administrators"`
		VCores              *int               `json:"vCores"`
		StorageSizeInGB     *int               `json:"storageSizeInGB"`
		LicenseType         string             `json:"licenseType"`
		SubnetID            string             `json:"subnetId"`
	}
	_ = json.Unmarshal(r.Properties, &p)
	obs.str("server_kind", "managed_instance")
	obs.str("fqdn", strings.ToLower(p.FQDN))
	obs.str("state", p.State)
	obs.str("public_network_access", p.PublicNetworkAccess)
	obs.str("minimal_tls_version", p.MinimalTLSVersion)
	if p.Administrators != nil {
		obs.boolp("entra_only_auth", p.Administrators.EntraOnly)
	}
	obs.str("sku_name", sku.Name)
	obs.intp("vcores", p.VCores)
	obs.intp("storage_size_gb", p.StorageSizeInGB)
	obs.str("license_type", p.LicenseType)
	obs.str("vnet_subnet_id", strings.ToLower(p.SubnetID))
	return item, strings.ToLower(p.FQDN)
}

// systemDatabase is a logical server's master database, which Resource
// Graph lists like any other ("v12.0,system").
func systemDatabase(r resource) bool {
	return strings.EqualFold(r.Name, "master") || slices.Contains(strings.Split(strings.ToLower(r.Kind), ","), "system")
}

// databaseItem is an Azure database as the generic database type: its
// server or account host and name as database_ref, hosted_in the parent.
func databaseItem(r resource, sub subscription, product, parentType, host string) (ingest.Item, observed) {
	item, obs := baseItem("database", r, sub)
	obs.str("product", product)
	obs.str("db_name", r.Name)
	if host != "" {
		obs.str("database_ref", host+"/"+r.Name)
	}
	if parent := parentID(r.ID); parent != "" {
		item.Relationships = append(item.Relationships, hostedIn(parentType, parent))
	}
	return item, obs
}

func sqlDatabaseItem(r resource, sub subscription, host string) ingest.Item {
	item, obs := databaseItem(r, sub, "azure-sql", "azure_sql_server", host)
	var sku struct {
		Name string `json:"name"`
		Tier string `json:"tier"`
	}
	_ = json.Unmarshal(r.SKU, &sku)
	var p struct {
		Status                  string `json:"status"`
		Collation               string `json:"collation"`
		MaxSizeBytes            *int64 `json:"maxSizeBytes"`
		ElasticPoolID           string `json:"elasticPoolId"`
		ZoneRedundant           *bool  `json:"zoneRedundant"`
		CurrentBackupRedundancy string `json:"currentBackupStorageRedundancy"`
		RequestedBackup         string `json:"requestedBackupStorageRedundancy"`
	}
	_ = json.Unmarshal(r.Properties, &p)
	obs.str("status", p.Status)
	obs.str("collation", p.Collation)
	if p.MaxSizeBytes != nil && *p.MaxSizeBytes >= 0 {
		obs["max_size_mb"] = jsonValue(*p.MaxSizeBytes >> 20)
	}
	obs.str("sku_name", sku.Name)
	obs.str("sku_tier", sku.Tier)
	if p.ElasticPoolID != "" {
		obs.str("elastic_pool", p.ElasticPoolID[strings.LastIndex(p.ElasticPoolID, "/")+1:])
	}
	obs.boolp("zone_redundant", p.ZoneRedundant)
	obs.str("backup_redundancy", cmp.Or(p.CurrentBackupRedundancy, p.RequestedBackup))
	return item
}

func sqlMIDatabaseItem(r resource, sub subscription, host string) ingest.Item {
	item, obs := databaseItem(r, sub, "azure-sql-mi", "azure_sql_server", host)
	var p struct {
		Status    string `json:"status"`
		Collation string `json:"collation"`
	}
	_ = json.Unmarshal(r.Properties, &p)
	obs.str("status", p.Status)
	obs.str("collation", p.Collation)
	return item
}

// --- Cosmos DB ----------------------------------------------------------

type cosmosAccount struct {
	Kind        string `json:"-"`
	Endpoint    string `json:"documentEndpoint"`
	Consistency struct {
		Level string `json:"defaultConsistencyLevel"`
	} `json:"consistencyPolicy"`
	WriteLocations []cosmosLocation `json:"writeLocations"`
	ReadLocations  []cosmosLocation `json:"readLocations"`
	MultiWrite     *bool            `json:"enableMultipleWriteLocations"`
	AutoFailover   *bool            `json:"enableAutomaticFailover"`
	PublicAccess   string           `json:"publicNetworkAccess"`
	LocalAuthOff   *bool            `json:"disableLocalAuth"`
	MinimalTLS     string           `json:"minimalTlsVersion"`
	FreeTier       *bool            `json:"enableFreeTier"`
	BackupPolicy   struct {
		Type string `json:"type"`
	} `json:"backupPolicy"`
	Capabilities []struct {
		Name string `json:"name"`
	} `json:"capabilities"`
}

type cosmosLocation struct {
	Name     string `json:"locationName"`
	Priority int    `json:"failoverPriority"`
}

func decodeCosmos(r resource) cosmosAccount {
	var p cosmosAccount
	_ = json.Unmarshal(r.Properties, &p)
	p.Kind = r.Kind
	return p
}

func (p cosmosAccount) has(capability string) bool {
	return slices.ContainsFunc(p.Capabilities, func(c struct {
		Name string `json:"name"`
	}) bool {
		return strings.EqualFold(c.Name, capability)
	})
}

// api is the API the account serves, and the ARM collection its databases
// are listed under.
func (p cosmosAccount) api() (string, string) {
	switch {
	case strings.EqualFold(p.Kind, "MongoDB") || p.has("EnableMongo"):
		return "mongodb", "mongodbDatabases"
	case p.has("EnableCassandra"):
		return "cassandra", "cassandraKeyspaces"
	case p.has("EnableGremlin"):
		return "gremlin", "gremlinDatabases"
	case p.has("EnableTable"):
		return "table", "tables"
	}
	return "nosql", "sqlDatabases"
}

// regionName turns a location's display name ("West Europe") into the
// name the rest of ARM uses ("westeurope").
func regionName(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, " ", ""))
}

func regions(locs []cosmosLocation) []string {
	locs = slices.Clone(locs)
	slices.SortStableFunc(locs, func(a, b cosmosLocation) int { return cmp.Compare(a.Priority, b.Priority) })
	out := make([]string, 0, len(locs))
	for _, l := range locs {
		out = append(out, regionName(l.Name))
	}
	return out
}

func cosmosItem(r resource, sub subscription) (ingest.Item, string) {
	item, obs := baseItem("cosmosdb_account", r, sub)
	p := decodeCosmos(r)
	api, _ := p.api()
	obs.str("api", api)
	if p.has("EnableServerless") {
		obs.str("capacity_mode", "serverless")
	} else {
		obs.str("capacity_mode", "provisioned")
	}
	obs.str("endpoint", strings.ToLower(p.Endpoint))
	obs.str("consistency_level", p.Consistency.Level)
	if w := regions(p.WriteLocations); len(w) > 0 {
		obs["write_locations"] = jsonValue(w)
	}
	if rd := regions(p.ReadLocations); len(rd) > 0 {
		obs["read_locations"] = jsonValue(rd)
	}
	obs.boolp("multiple_write_locations", p.MultiWrite)
	obs.boolp("automatic_failover", p.AutoFailover)
	obs.str("public_network_access", p.PublicAccess)
	obs.boolp("local_auth_disabled", p.LocalAuthOff)
	obs.str("minimal_tls_version", p.MinimalTLS)
	obs.str("backup_policy", p.BackupPolicy.Type)
	obs.boolp("free_tier", p.FreeTier)
	host := ""
	if u, err := url.Parse(p.Endpoint); err == nil {
		host = strings.ToLower(u.Hostname())
	}
	return item, host
}

// cosmosDBs is one account's databases, or why they couldn't be listed.
type cosmosDBs struct {
	rows []resource
	err  error
}

// cosmosDatabases lists every account's databases, in parallel.
func (c *collector) cosmosDatabases(ctx context.Context, accounts []resource) map[string]cosmosDBs {
	out := map[string]cosmosDBs{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, max(c.concurrency, 1))
	for _, a := range accounts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			_, collection := decodeCosmos(a).api()
			rows, err := c.arm.cosmosDatabases(ctx, strings.ToLower(a.ID), collection)
			mu.Lock()
			out[strings.ToLower(a.ID)] = cosmosDBs{rows: rows, err: err}
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

func cosmosDatabaseItem(r resource, account resource, sub subscription, host string) ingest.Item {
	// A database row carries neither the account's region nor its tags.
	r.Location = cmp.Or(r.Location, account.Location)
	r.SubscriptionID = cmp.Or(r.SubscriptionID, account.SubscriptionID)
	item, _ := databaseItem(r, sub, "cosmosdb", "cosmosdb_account", host)
	return item
}

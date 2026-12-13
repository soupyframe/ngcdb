// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/soupyframe/ngcdb/ingest"
)

// Microsoft Graph (-entra): the tenant's own app registrations and their
// service principals, one snapshot per tenant
// (docs/requirements/azure-service-principals.md). It needs the
// application permission Application.Read.All; Resource Graph doesn't
// cover Entra ID.

// graphList reads every page of a Microsoft Graph or ARM list, following
// nextLink; only its path is kept, so the base URL (and the token's
// audience) stays ours.
func graphList[T any](ctx context.Context, a *armClient, path string) ([]T, error) {
	var all []T
	for path != "" {
		var page struct {
			Value     []T    `json:"value"`
			NextLink  string `json:"nextLink"`
			ODataNext string `json:"@odata.nextLink"`
		}
		if err := a.do(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Value...)
		path = ""
		if next := cmp.Or(page.ODataNext, page.NextLink); next != "" {
			u, err := url.Parse(next)
			if err != nil {
				return nil, fmt.Errorf("unexpected nextLink: %w", err)
			}
			path = u.RequestURI()
		}
	}
	return all, nil
}

// graphCredential is what Graph returns for a secret (passwordCredentials)
// or a certificate (keyCredentials). Only metadata is decoded: the
// structure has no field for a value, so none is ever kept.
type graphCredential struct {
	KeyID       string `json:"keyId"`
	DisplayName string `json:"displayName"`
	Start       string `json:"startDateTime"`
	End         string `json:"endDateTime"`
}

type graphApplication struct {
	ID                  string            `json:"id"`
	AppID               string            `json:"appId"`
	DisplayName         string            `json:"displayName"`
	PasswordCredentials []graphCredential `json:"passwordCredentials"`
	KeyCredentials      []graphCredential `json:"keyCredentials"`
	Owners              []struct {
		DisplayName       string `json:"displayName"`
		UserPrincipalName string `json:"userPrincipalName"`
	} `json:"owners"`
}

type graphServicePrincipal struct {
	ID                   string            `json:"id"`
	AppID                string            `json:"appId"`
	AccountEnabled       *bool             `json:"accountEnabled"`
	ServicePrincipalType string            `json:"servicePrincipalType"`
	PasswordCredentials  []graphCredential `json:"passwordCredentials"`
	KeyCredentials       []graphCredential `json:"keyCredentials"`
}

// entraCollector reads one tenant.
type entraCollector struct {
	graph    *armClient // Graph's base URL and a token for it
	tenant   string     // the tenant ID, lower-cased
	prefixes []string   // only app registrations whose name starts with one (ignoring case); none: all
	now      func() time.Time
}

const credentialSelect = "keyId,displayName,startDateTime,endDateTime"

func (e *entraCollector) collect(ctx context.Context) (ingest.Request, error) {
	apps, err := graphList[graphApplication](ctx, e.graph,
		"/v1.0/applications?$select=id,appId,displayName,passwordCredentials,keyCredentials"+
			"&$expand="+url.QueryEscape("owners($select=id,displayName,userPrincipalName)")+"&$top=999")
	if err != nil {
		return ingest.Request{}, fmt.Errorf("list applications: %w", err)
	}
	// The tenant's own service principals: those of app registrations it
	// owns, not Microsoft's or other vendors' enterprise applications.
	sps, err := graphList[graphServicePrincipal](ctx, e.graph,
		"/v1.0/servicePrincipals?$filter="+url.QueryEscape("appOwnerOrganizationId eq "+e.tenant)+
			"&$select=id,appId,accountEnabled,servicePrincipalType,passwordCredentials,keyCredentials&$count=true&$top=999")
	if err != nil {
		return ingest.Request{}, fmt.Errorf("list service principals: %w", err)
	}
	byApp := map[string]graphServicePrincipal{}
	for _, sp := range sps {
		byApp[strings.ToLower(sp.AppID)] = sp
	}
	req := ingest.Request{Mode: ingest.ModeSnapshot, Scope: map[string]string{"tenant": e.tenant}, Items: []ingest.Item{}}
	slices.SortFunc(apps, func(a, b graphApplication) int {
		return cmp.Compare(strings.ToLower(a.AppID), strings.ToLower(b.AppID))
	})
	for _, app := range apps {
		if app.AppID == "" || !e.wanted(app.DisplayName) {
			continue
		}
		var sp *graphServicePrincipal
		if s, ok := byApp[strings.ToLower(app.AppID)]; ok {
			sp = &s
		}
		req.Items = append(req.Items, e.item(app, sp))
	}
	return req, nil
}

func (e *entraCollector) wanted(name string) bool {
	if len(e.prefixes) == 0 {
		return true
	}
	return slices.ContainsFunc(e.prefixes, func(p string) bool {
		return strings.HasPrefix(strings.ToLower(name), strings.ToLower(p))
	})
}

func (e *entraCollector) item(app graphApplication, sp *graphServicePrincipal) ingest.Item {
	appID := strings.ToLower(app.AppID)
	obs := observed{}
	obs["azure_app_id"] = jsonValue(appID)
	obs.str("azure_application_object_id", strings.ToLower(app.ID))
	obs.str("azure_tenant_id", e.tenant)
	creds := map[string]map[string]any{}
	add := func(kind string, list []graphCredential) {
		for _, c := range list {
			if c.KeyID == "" {
				continue
			}
			entry := map[string]any{"kind": kind, "key_id": strings.ToLower(c.KeyID)}
			if c.DisplayName != "" {
				entry["display_name"] = c.DisplayName
			}
			if t, ok := graphTime(c.Start); ok {
				entry["start_date"] = t
			}
			if t, ok := graphTime(c.End); ok {
				entry["end_date"] = t
			}
			creds[kind+"/"+strings.ToLower(c.KeyID)] = entry
		}
	}
	add("secret", app.PasswordCredentials)
	add("certificate", app.KeyCredentials)
	if sp != nil {
		obs.str("azure_object_id", strings.ToLower(sp.ID))
		obs.boolp("account_enabled", sp.AccountEnabled)
		obs.str("sp_type", spType(sp.ServicePrincipalType))
		// A principal may hold credentials of its own (SAML signing certificates).
		add("secret", sp.PasswordCredentials)
		add("certificate", sp.KeyCredentials)
	} else {
		obs.str("sp_type", "application")
	}
	list := make([]map[string]any, 0, len(creds))
	for _, c := range creds {
		list = append(list, c)
	}
	end := func(c map[string]any) string { s, _ := c["end_date"].(string); return s }
	slices.SortFunc(list, func(a, b map[string]any) int {
		return cmp.Or(cmp.Compare(end(a), end(b)), cmp.Compare(a["kind"].(string), b["kind"].(string)),
			cmp.Compare(a["key_id"].(string), b["key_id"].(string)))
	})
	if len(list) > 0 {
		obs["credentials"] = jsonValue(list)
	}
	if at := expiresAt(list, e.now()); at != "" {
		obs["credential_expires_at"] = jsonValue(at)
	}
	var owners []string
	for _, o := range app.Owners {
		if n := cmp.Or(o.UserPrincipalName, o.DisplayName); n != "" {
			owners = append(owners, n)
		}
	}
	slices.Sort(owners)
	owners = slices.Compact(owners)
	if len(owners) > 0 {
		obs["owners"] = jsonValue(owners)
	}
	return ingest.Item{Type: "service_principal", Name: cmp.Or(app.DisplayName, appID),
		Identity: map[string]json.RawMessage{"azure_app_id": jsonValue(appID)},
		Observed: obs, Relationships: []ingest.Edge{}}
}

// expiresAt is when the soonest credential still valid at now expires, or
// the latest end if every one has: an old secret left behind after a
// rotation doesn't keep the principal failing a policy for ever, and one
// that has run out with no successor still does.
func expiresAt(creds []map[string]any, now time.Time) string {
	cut := now.UTC().Format(time.RFC3339)
	latest := ""
	for _, c := range creds { // sorted by end_date
		end, _ := c["end_date"].(string)
		if end == "" {
			continue
		}
		if end > cut {
			return end
		}
		latest = end
	}
	return latest
}

// graphTime normalises a Graph timestamp to RFC 3339 in UTC, to the second.
func graphTime(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return "", false
	}
	return t.UTC().Truncate(time.Second).Format(time.RFC3339), true
}

func spType(s string) string {
	switch strings.ToLower(s) {
	case "managedidentity":
		return "managed_identity"
	case "legacy":
		return "legacy"
	case "socialidp":
		return "social_idp"
	}
	return "application"
}

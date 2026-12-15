// SPDX-License-Identifier: AGPL-3.0-only

package mcptools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/soupyframe/ngcdb/internal/version"
)

// instructions tell the assistant how ngcdb's answers fit together.
const instructions = `ngcdb is a CMDB: configuration items (CIs) of schema-defined types (vm, server, application, endpoint, service, ...) with intended values (what should be) and observed values (what collectors saw), linked by typed relationships.

Start with describe_types to learn the types, their attribute names and the relationship types; describe_types with type gives one type's full definition (JSON types, enums, descriptions) when you need it to write a filter. Attribute keys and relationship names are what find_cis and count_cis filters use. For "how many", use count_cis, never a count of find_cis results: find_cis returns a page (truncated says more match). Most tools take CI IDs (UUIDs): find them with find_cis. impact also takes a name (a CI's name, FQDN or process) or an address directly.

impact answers "what breaks if X fails"; changes_near answers "what changed around X" (upstream by impact rules, plus neighbours); path finds how two CIs are connected.`

// writeInstructions are added when the token may write.
const writeInstructions = `

Writes: create_ci, update_ci and relate_cis write intended values (what should be), recorded in the change log with your token as the actor and source "mcp". Collectors fill in observed values; never invent them. Before creating a CI, look for it with find_cis (by type and name, and by any identity key you know): create_ci refuses a second CI of a type with the same name unless told it is a different one. Read the type's definition with describe_types (type) first, so attribute keys and enum values are right; a value the schema refuses is an error listing why. A new CI is planned unless the person says it already runs. Do only the writes the person asked for, and say what you changed.`

// readOnly marks a tool as reading ngcdb only.
var readOnly = &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: new(bool)}

// Options says which tools a server offers.
type Options struct {
	// Write adds the write tools (create_ci, update_ci, relate_cis). Give
	// it only for a token with the write scope: the server refuses the
	// writes of any other, so the tools would only fail.
	Write bool
}

// NewServer builds the MCP server: every read tool, and the write tools
// when opts.Write is set.
func NewServer(c *Client, opts Options) *mcp.Server {
	instr := instructions
	if opts.Write {
		instr += writeInstructions
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "ngcdb", Title: "ngcdb CMDB", Version: version.Get().Version},
		&mcp.ServerOptions{Instructions: instr})
	if opts.Write {
		addWriteTools(s, c)
	}

	add(s, "describe_types", "The CI types (name, display name, description, identity keys and attribute names) and the relationship types (allowed end types, inverse name, cardinality, impact rule). Give type for one CI type's full definition, with each attribute's JSON type, enum and description; properties for every type's attributes in that detail (large).",
		func(ctx context.Context, in describeTypesIn) (any, error) {
			if in.Type != "" {
				return c.get(ctx, "/api/v1/types/"+url.PathEscape(in.Type), nil)
			}
			return describeTypes(ctx, c, in.Properties)
		})

	add(s, "find_cis", findCIsDoc, func(ctx context.Context, in findCIsIn) (any, error) {
		q := params{}
		q.str("type", in.Type)
		q.str("name", in.Name)
		q.str("status", in.Status)
		q.str("tag", in.Tag)
		for _, f := range in.Filter {
			q.add("filter", f)
		}
		if in.Drift != nil {
			q.set("drift", strconv.FormatBool(*in.Drift))
		}
		q.str("match", in.Match)
		q.str("sort", in.Sort)
		limit := clamp(in.Limit, 50, 500)
		q.set("limit", strconv.Itoa(limit+1)) // one more, to tell whether more match
		q.num("offset", in.Offset)
		if in.Relationships {
			q.set("relationships", "true")
		}
		body, err := c.get(ctx, "/api/v1/cis", url.Values(q))
		if err != nil {
			return nil, err
		}
		return ciPageOf(body, limit, max(in.Offset, 0), in.Full)
	})

	add(s, "count_cis", countCIsDoc, func(ctx context.Context, in countCIsIn) (any, error) {
		q := params{}
		q.str("type", in.Type)
		q.str("name", in.Name)
		q.str("status", in.Status)
		q.str("tag", in.Tag)
		for _, f := range in.Filter {
			q.add("filter", f)
		}
		if in.Drift != nil {
			q.set("drift", strconv.FormatBool(*in.Drift))
		}
		q.str("match", in.Match)
		q.set("count", "true")
		return c.get(ctx, "/api/v1/cis", url.Values(q))
	})

	add(s, "get_ci", "One CI by ID: its attributes (effective intended and observed values, with source and time, and other sources' values), drift (intended keys whose observed value differs) and relationships (outgoing by relationship type, incoming by inverse name).",
		func(ctx context.Context, in ciIn) (any, error) {
			return c.get(ctx, ciPath(in.ID, ""), url.Values{"relationships": {"true"}})
		})

	add(s, "ci_history", "A CI's change_log: every change to it, newest first, with the field-level diff, actor and source.",
		func(ctx context.Context, in ciIn) (any, error) {
			return c.get(ctx, ciPath(in.ID, "/history"), nil)
		})

	add(s, "ci_config", "A CI's rendered configuration: the config contexts that match it merged with its intended values, as Ansible would see them, with the context each leaf comes from.",
		func(ctx context.Context, in ciIn) (any, error) {
			return c.get(ctx, ciPath(in.ID, "/config"), nil)
		})

	add(s, "ci_packages", "The software packages installed on a CI (name, version, arch, repo, source, first seen).",
		func(ctx context.Context, in ciIn) (any, error) {
			return c.get(ctx, ciPath(in.ID, "/packages"), nil)
		})

	add(s, "impact", impactDoc, func(ctx context.Context, in impactIn) (any, error) {
		q := params{}
		q.list("ci", in.CI)
		q.str("name", in.Name)
		q.str("address", in.Address)
		q.str("type", in.Type)
		for k, v := range in.Match {
			raw, err := json.Marshal(v)
			if err != nil {
				return nil, fmt.Errorf("match.%s: %w", k, err)
			}
			q.set("match."+k, string(raw))
		}
		q.str("on.ci", in.OnCI)
		q.str("on.name", in.OnName)
		q.str("on.address", in.OnAddress)
		q.str("on.type", in.OnType)
		q.str("failures", in.Failures)
		q.str("details", in.Details)
		in.graphIn.set(q)
		return c.get(ctx, "/api/v1/impact", url.Values(q))
	})

	add(s, "path", "A shortest chain of relationships between two CIs, following edges either way, ignoring impact rules; each hop names the relationship in the direction of travel. found is false when there is none within depth.",
		func(ctx context.Context, in pathIn) (any, error) {
			q := params{}
			q.str("from", in.From)
			q.str("to", in.To)
			in.graphIn.set(q)
			return c.get(ctx, "/api/v1/path", url.Values(q))
		})

	add(s, "changes_near", "Recent changes (change_log rows) on the given CIs and the CIs near them, newest first: near means upstream by impact rules (what a failure of could reach these CIs: their hypervisor, what they depend on) plus direct neighbours, or with around=all every CI within depth. Use it to answer \"what changed before this broke\". Each change lists the near CIs it touches; each CI says how it is reached.",
		func(ctx context.Context, in changesIn) (any, error) {
			q := params{}
			q.list("ci", in.CI)
			q.str("since", in.Since)
			q.str("until", in.Until)
			q.str("around", in.Around)
			q.num("limit", in.Limit)
			in.graphIn.set(q)
			return c.get(ctx, "/api/v1/changes", url.Values(q))
		})

	add(s, "compliance", "Compliance policies evaluated now: per policy the CIs checked, passed and failed, and for each failing CI the requirements it fails with the values compared. Give ci for one CI's results against every policy that covers it.",
		func(ctx context.Context, in complianceIn) (any, error) {
			if in.CI != "" {
				return c.get(ctx, ciPath(in.CI, "/compliance"), nil)
			}
			q := params{}
			q.list("policy", in.Policy)
			return c.get(ctx, "/api/v1/compliance", url.Values(q))
		})

	add(s, "list_policies", "The compliance policy definitions (type or types, statuses, selector and require filters, and require_any groups of which one filter must hold).",
		func(ctx context.Context, in struct{}) (any, error) {
			return c.get(ctx, "/api/v1/policies", nil)
		})

	add(s, "find_packages", "Which CIs have a package installed: by exact name or name prefix, optionally narrowed by version (exact, or version_lt/le/gt/ge compared the way rpm and dpkg do), CI type and status (default: all but retired).",
		func(ctx context.Context, in packagesIn) (any, error) {
			q := params{}
			q.str("name", in.Name)
			q.str("name_prefix", in.NamePrefix)
			q.str("version", in.Version)
			q.str("version_lt", in.VersionLT)
			q.str("version_le", in.VersionLE)
			q.str("version_gt", in.VersionGT)
			q.str("version_ge", in.VersionGE)
			q.str("type", in.Type)
			q.str("status", in.Status)
			q.set("limit", strconv.Itoa(clamp(in.Limit, 200, 1000)))
			return c.get(ctx, "/api/v1/packages", url.Values(q))
		})

	add(s, "resolve_ip", "Everything ngcdb knows about one IP address: the prefixes holding it (most specific first) with their VLAN, its address record (reservation, DHCP, device, DNS name) and the CIs using it, with the attribute each one holds it in.",
		func(ctx context.Context, in resolveIn) (any, error) {
			return c.get(ctx, "/api/v1/resolve", url.Values{"ip": {in.IP}})
		})

	add(s, "list_prefixes", "IPAM prefixes, optionally those within a CIDR, containing an address or CIDR, on a site, on a VLAN (its ID) or with a status.",
		func(ctx context.Context, in prefixesIn) (any, error) {
			q := params{}
			q.str("within", in.Within)
			q.str("contains", in.Contains)
			q.str("site", in.Site)
			q.str("vlan_id", in.VLANID)
			q.str("status", in.Status)
			return c.get(ctx, "/api/v1/prefixes", url.Values(q))
		})

	add(s, "prefix_usage", "How a prefix is used: its address records, the CIs using addresses in it, its gateway, its ranges and the share taken (used_percent).",
		func(ctx context.Context, in idIn) (any, error) {
			return c.get(ctx, "/api/v1/prefixes/"+url.PathEscape(in.ID)+"/usage", nil)
		})

	add(s, "free_addresses", "The lowest free addresses of a prefix: no record, in no CI attribute, never seen by the network sweep, not the gateway, and outside every range and child prefix. Only lists them; it allocates nothing.",
		func(ctx context.Context, in freeIn) (any, error) {
			return c.get(ctx, "/api/v1/prefixes/"+url.PathEscape(in.ID)+"/free", url.Values{"limit": {strconv.Itoa(clamp(in.Limit, 1, 1000))}})
		})

	add(s, "free_subnets", "The lowest free child subnets of one length inside a prefix (\"a free /26 in 10.0.0.0/16\"): none overlaps a child prefix or a range, or holds an address in use. Only lists them; it allocates nothing.",
		func(ctx context.Context, in freeSubnetsIn) (any, error) {
			return c.get(ctx, "/api/v1/prefixes/"+url.PathEscape(in.ID)+"/free-prefixes",
				url.Values{"bits": {strconv.Itoa(in.Bits)}, "limit": {strconv.Itoa(clamp(in.Limit, 1, 100))}})
		})

	add(s, "list_ip_ranges", "IPAM ranges (DHCP pools and reserved blocks, never handed out), optionally those overlapping a CIDR, holding an address or with a status (dhcp, reserved).",
		func(ctx context.Context, in rangesIn) (any, error) {
			q := params{}
			q.str("overlaps", in.Overlaps)
			q.str("contains", in.Contains)
			q.str("status", in.Status)
			return c.get(ctx, "/api/v1/ip-ranges", url.Values(q))
		})

	add(s, "list_vlans", "The IPAM VLANs (site, VID, name, status).",
		func(ctx context.Context, in struct{}) (any, error) {
			return c.get(ctx, "/api/v1/vlans", nil)
		})

	add(s, "list_ip_addresses", "IPAM address records, optionally those within a CIDR, assigned to a CI, with a DNS name or with a status.",
		func(ctx context.Context, in addressesIn) (any, error) {
			q := params{}
			q.str("within", in.Within)
			q.str("ci_id", in.CIID)
			q.str("dns_name", in.DNSName)
			q.str("status", in.Status)
			return c.get(ctx, "/api/v1/ip-addresses", url.Values(q))
		})

	add(s, "edge_drift", "Dependencies seen vs declared: undeclared pairs (observed traffic implies a dependency, e.g. a host connecting to another's endpoint, but no intended edge declares it; those a person dismissed as not a dependency are listed apart as dismissed) and unseen intended edges nothing confirms. A pair's matched names the processes it was attributed by; guessed means no process was reported, so every application on the host was taken. unmatched lists connections whose process no application on the host claims. Optionally for one relationship type or one CI.",
		func(ctx context.Context, in rollupIn) (any, error) {
			q := params{}
			q.str("relationship", in.Relationship)
			q.str("ci", in.CI)
			return c.get(ctx, "/api/v1/edge-drift", url.Values(q))
		})

	add(s, "audit_log", "Every change ngcdb recorded (change_log), newest first, filtered by actor (as stored: user:<handle>, token:<name>, cli, system), entity, entity_id, op, source and a time window. Paged: pass the answer's next as before.",
		func(ctx context.Context, in auditIn) (any, error) {
			q := params{}
			for _, a := range in.Actor {
				q.add("actor", a)
			}
			q.list("entity", in.Entity)
			q.str("entity_id", in.EntityID)
			q.list("op", in.Op)
			q.list("source", in.Source)
			q.str("since", in.Since)
			q.str("until", in.Until)
			q.num("before", in.Before)
			q.num("limit", in.Limit)
			return c.get(ctx, "/api/v1/audit-log", url.Values(q))
		})

	add(s, "ingest_runs", "Collector runs (POST /api/ingest): source, scope, status (running, succeeded, partial, failed), counts, errors and unresolved edges. Give id for one run.",
		func(ctx context.Context, in runsIn) (any, error) {
			if in.ID != "" {
				return c.get(ctx, "/api/v1/ingest-runs/"+url.PathEscape(in.ID), nil)
			}
			q := params{}
			q.str("source", in.Source)
			q.str("status", in.Status)
			return c.get(ctx, "/api/v1/ingest-runs", url.Values(q))
		})

	add(s, "reported_failures", "The failures monitoring systems have reported and ngcdb holds as context for impact answers (not CI state), oldest first, optionally from one source.",
		func(ctx context.Context, in failuresIn) (any, error) {
			q := params{}
			q.str("source", in.Source)
			return c.get(ctx, "/api/v1/failures", url.Values(q))
		})

	return s
}

// add registers a read-only tool whose handler returns raw JSON ([]byte)
// or a value to encode. Errors, the server's included, become tool errors
// the assistant sees, with the server's details.
func add[In any](s *mcp.Server, name, desc string, h func(context.Context, In) (any, error)) {
	addTool(s, name, desc, readOnly, h)
}

// addTool is add with the tool's annotations.
func addTool[In any](s *mcp.Server, name, desc string, ann *mcp.ToolAnnotations, h func(context.Context, In) (any, error)) {
	mcp.AddTool(s, &mcp.Tool{Name: name, Description: desc, Annotations: ann},
		func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
			out, err := h(ctx, in)
			if err != nil {
				return nil, nil, err
			}
			var text []byte
			switch v := out.(type) {
			case []byte:
				var buf bytes.Buffer
				if json.Compact(&buf, v) == nil {
					text = buf.Bytes()
				} else {
					text = v
				}
			default:
				if text, err = json.Marshal(v); err != nil {
					return nil, nil, err
				}
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(text)}}}, nil, nil
		})
}

// params builds a query string, skipping empty values.
type params url.Values

func (p params) str(k, v string) {
	if v != "" {
		url.Values(p).Set(k, v)
	}
}

func (p params) num(k string, v int) {
	if v > 0 {
		url.Values(p).Set(k, strconv.Itoa(v))
	}
}

// list sets a comma-separated list parameter.
func (p params) list(k string, v []string) {
	if len(v) > 0 {
		url.Values(p).Set(k, strings.Join(v, ","))
	}
}

func (p params) add(k, v string) { url.Values(p).Add(k, v) }
func (p params) set(k, v string) { url.Values(p).Set(k, v) }

// clamp returns v, or def when unset, at most most.
func clamp(v, def, most int) int {
	if v <= 0 {
		return def
	}
	return min(v, most)
}

func ciPath(id, suffix string) string {
	return "/api/v1/cis/" + url.PathEscape(id) + suffix
}

// graphIn holds the parameters every graph question takes.
type graphIn struct {
	Depth int      `json:"depth,omitempty" jsonschema:"how many relationships to follow (impact and path default 10, max 50; changes_near default 3)"`
	Kind  string   `json:"kind,omitempty" jsonschema:"follow only edges of this kind: intended (declared) or observed (seen by collectors); default both"`
	Layer []string `json:"layer,omitempty" jsonschema:"follow only relationship types in these layers: physical, virtual, network, application, service, business"`
}

func (g graphIn) set(q params) {
	q.num("depth", g.Depth)
	q.str("kind", g.Kind)
	q.list("layer", g.Layer)
}

type describeTypesIn struct {
	Type       string `json:"type,omitempty" jsonschema:"a CI type name, for its full definition"`
	Properties bool   `json:"properties,omitempty" jsonschema:"every type's attributes with their JSON types, enums and descriptions (large); by default only their names"`
}

const findCIsDoc = `Search CIs. Narrow by type, exact name, status (active, stale, retired), tag, and filters in ngcdb's filter language, all of which must hold (or any, with match=any):
  [kind.]key:op[:value]  an attribute; kind is intended or observed (default: either); op is eq, ne, lt, le, gt, ge, contains, exists or missing; times compare as times and take now, now-12h, now+30d
  [kind.]rel.<name>:op[:value]  linked CIs, by relationship type (outgoing) or inverse name (incoming): exists, missing, contains (a linked CI's name) or a count (eq ... ge)
  pkg.<package>:op[:version]  an installed package: exists, missing, eq, ne, contains, lt ... ge (every installed version must hold)
  seen.<source>:op[:time]  when an ingest source (agent, proxmox, ...) last reported the CI: exists, missing, lt ... ge
Examples: observed.os:contains:Debian, environment:eq:prod, rel.runs_on:missing, pkg.openssl:lt:3.0.13, seen.agent:lt:now-24h.
Answers are a page: cis (compact: effective intended and observed values, drift keys; set full for every source's values with times), count, and truncated when more CIs match than were returned (then page with offset, narrow the question, or use count_cis for how many). Never count CIs with this tool.`

const countCIsDoc = `How many CIs match: total, by_type and by_status. Takes find_cis's type, name, status, tag, filter, drift and match, in the same filter language. Every status counts unless status is given (retired CIs too): by_status splits them. Use it for every "how many" question.`

type countCIsIn struct {
	Type   string   `json:"type,omitempty" jsonschema:"CI type name (see describe_types)"`
	Name   string   `json:"name,omitempty" jsonschema:"exact CI name"`
	Status string   `json:"status,omitempty" jsonschema:"active, stale or retired; default every status"`
	Tag    string   `json:"tag,omitempty" jsonschema:"a tag the CI has"`
	Filter []string `json:"filter,omitempty" jsonschema:"filters, as find_cis describes them"`
	Drift  *bool    `json:"drift,omitempty" jsonschema:"only CIs with (true) or without (false) drift"`
	Match  string   `json:"match,omitempty" jsonschema:"all (default) or any: how filters and drift combine"`
}

type findCIsIn struct {
	Type          string   `json:"type,omitempty" jsonschema:"CI type name (see describe_types)"`
	Name          string   `json:"name,omitempty" jsonschema:"exact CI name"`
	Status        string   `json:"status,omitempty" jsonschema:"active, stale or retired"`
	Tag           string   `json:"tag,omitempty" jsonschema:"a tag the CI has"`
	Filter        []string `json:"filter,omitempty" jsonschema:"filters, as described above"`
	Drift         *bool    `json:"drift,omitempty" jsonschema:"only CIs with (true) or without (false) drift"`
	Match         string   `json:"match,omitempty" jsonschema:"all (default) or any: how filters and drift combine"`
	Sort          string   `json:"sort,omitempty" jsonschema:"[-][kind.]key: order by an attribute, - for descending"`
	Limit         int      `json:"limit,omitempty" jsonschema:"at most this many CIs (default 50, max 500)"`
	Offset        int      `json:"offset,omitempty" jsonschema:"skip this many, to page"`
	Relationships bool     `json:"relationships,omitempty" jsonschema:"include each CI's relationships"`
	Full          bool     `json:"full,omitempty" jsonschema:"the server's full CI objects instead of the compact form"`
}

type ciIn struct {
	ID string `json:"id" jsonschema:"the CI's ID (a UUID; find it with find_cis)"`
}

type idIn struct {
	ID string `json:"id" jsonschema:"the prefix's ID (from list_prefixes)"`
}

const impactDoc = `What a failure (or change) of one or more CIs affects, following each relationship type's impact rule: every CI reached, full (down) or degraded, with its depth and the relationship it was reached through, its redundant groups (members, how many down), and a summary (counts by type, owners, named services). Failures monitoring systems have reported count too, so the second node of a pair failing takes the pair down; the answer's assumed lists them.

Name the start by ci (IDs), or as a monitoring system knows it: name (a CI's name, or an identity value such as an FQDN, or a process name) or address (an IP), each narrowed by type; with an address and type endpoint, match picks the port ({"port": 5432}). on_name / on_address / on_ci (with on_type) asks about a CI that failed only on one host: an application down on that host alone.`

type impactIn struct {
	CI        []string       `json:"ci,omitempty" jsonschema:"CI IDs that fail"`
	Name      string         `json:"name,omitempty" jsonschema:"the failing CI as a monitoring system names it (name, FQDN, process), instead of ci"`
	Address   string         `json:"address,omitempty" jsonschema:"the failing CI by an IP address it uses, instead of ci"`
	Type      string         `json:"type,omitempty" jsonschema:"narrow name or address to this CI type"`
	Match     map[string]any `json:"match,omitempty" jsonschema:"with address and a type such as endpoint: the values that pick the target, e.g. {\"port\": 5432}"`
	OnCI      string         `json:"on_ci,omitempty" jsonschema:"the CI (ID) the failure is on, for a failure on one host only"`
	OnName    string         `json:"on_name,omitempty" jsonschema:"the host the failure is on, by name"`
	OnAddress string         `json:"on_address,omitempty" jsonschema:"the host the failure is on, by address"`
	OnType    string         `json:"on_type,omitempty" jsonschema:"narrow on_name or on_address to this type"`
	Failures  string         `json:"failures,omitempty" jsonschema:"ignore to leave reported failures out of the answer (default: count them)"`
	Details   string         `json:"details,omitempty" jsonschema:"include to list detail CIs (a host's ports) too; default omit"`
	graphIn
}

type pathIn struct {
	From string `json:"from" jsonschema:"a CI ID"`
	To   string `json:"to" jsonschema:"a CI ID"`
	graphIn
}

type changesIn struct {
	CI     []string `json:"ci" jsonschema:"CI IDs"`
	Since  string   `json:"since,omitempty" jsonschema:"start of the window: a time (RFC 3339 or YYYY-MM-DD), now-DUR, or a duration back from until such as 24h or 7d (default 24h)"`
	Until  string   `json:"until,omitempty" jsonschema:"end of the window, in the same forms (default now); an alert's time"`
	Around string   `json:"around,omitempty" jsonschema:"causes (default: upstream and neighbours) or all (every CI within depth)"`
	Limit  int      `json:"limit,omitempty" jsonschema:"at most this many changes (default 200, max 1000)"`
	graphIn
}

type complianceIn struct {
	Policy []string `json:"policy,omitempty" jsonschema:"policy names (default: all)"`
	CI     string   `json:"ci,omitempty" jsonschema:"a CI ID, for its results instead"`
}

type packagesIn struct {
	Name       string `json:"name,omitempty" jsonschema:"exact package name"`
	NamePrefix string `json:"name_prefix,omitempty" jsonschema:"package name prefix, instead of name"`
	Version    string `json:"version,omitempty" jsonschema:"exact version"`
	VersionLT  string `json:"version_lt,omitempty" jsonschema:"versions older than this"`
	VersionLE  string `json:"version_le,omitempty" jsonschema:"versions up to this"`
	VersionGT  string `json:"version_gt,omitempty" jsonschema:"versions newer than this"`
	VersionGE  string `json:"version_ge,omitempty" jsonschema:"versions from this"`
	Type       string `json:"type,omitempty" jsonschema:"CI type"`
	Status     string `json:"status,omitempty" jsonschema:"CI status (comma-separated; default all but retired)"`
	Limit      int    `json:"limit,omitempty" jsonschema:"at most this many rows (default 200, max 1000)"`
}

type resolveIn struct {
	IP string `json:"ip" jsonschema:"an IPv4 or IPv6 address"`
}

type prefixesIn struct {
	Within   string `json:"within,omitempty" jsonschema:"prefixes inside this CIDR"`
	Contains string `json:"contains,omitempty" jsonschema:"prefixes containing this address or CIDR"`
	Site     string `json:"site,omitempty" jsonschema:"site"`
	VLANID   string `json:"vlan_id,omitempty" jsonschema:"VLAN ID (the UUID, not the VID)"`
	Status   string `json:"status,omitempty" jsonschema:"status"`
}

type freeIn struct {
	ID    string `json:"id" jsonschema:"the prefix's ID (from list_prefixes)"`
	Limit int    `json:"limit,omitempty" jsonschema:"how many addresses (default 1, max 1000)"`
}

type freeSubnetsIn struct {
	ID    string `json:"id" jsonschema:"the prefix's ID (from list_prefixes)"`
	Bits  int    `json:"bits" jsonschema:"the subnets' prefix length, longer than the prefix's (26 for a /26)"`
	Limit int    `json:"limit,omitempty" jsonschema:"how many subnets (default 1, max 100)"`
}

type rangesIn struct {
	Overlaps string `json:"overlaps,omitempty" jsonschema:"ranges with an address inside this CIDR"`
	Contains string `json:"contains,omitempty" jsonschema:"ranges holding this address"`
	Status   string `json:"status,omitempty" jsonschema:"dhcp or reserved"`
}

type addressesIn struct {
	Within  string `json:"within,omitempty" jsonschema:"records inside this CIDR"`
	CIID    string `json:"ci_id,omitempty" jsonschema:"records assigned to this CI"`
	DNSName string `json:"dns_name,omitempty" jsonschema:"records with this DNS name"`
	Status  string `json:"status,omitempty" jsonschema:"status"`
}

type rollupIn struct {
	Relationship string `json:"relationship,omitempty" jsonschema:"relationship type, such as depends_on"`
	CI           string `json:"ci,omitempty" jsonschema:"only pairs involving this CI (ID)"`
}

type auditIn struct {
	Actor    []string `json:"actor,omitempty" jsonschema:"actors as stored: user:<handle>, token:<name>, cli, system"`
	Entity   []string `json:"entity,omitempty" jsonschema:"ci, relationship, ci_type, relationship_type, config_context, policy, vlan, ip_prefix, ip_address (api_token, app_user and session need an admin token)"`
	EntityID string   `json:"entity_id,omitempty" jsonschema:"one row's ID, with one entity"`
	Op       []string `json:"op,omitempty" jsonschema:"create, update, delete"`
	Source   []string `json:"source,omitempty" jsonschema:"sources (api, ui, a collector's name, ...)"`
	Since    string   `json:"since,omitempty" jsonschema:"a time, now-DUR or a duration (no default)"`
	Until    string   `json:"until,omitempty" jsonschema:"a time or now-DUR"`
	Before   int      `json:"before,omitempty" jsonschema:"the previous page's next, to page back"`
	Limit    int      `json:"limit,omitempty" jsonschema:"rows per page (default 100, max 500)"`
}

type runsIn struct {
	ID     string `json:"id,omitempty" jsonschema:"one run's ID"`
	Source string `json:"source,omitempty" jsonschema:"collector source name"`
	Status string `json:"status,omitempty" jsonschema:"running, succeeded, partial or failed"`
}

type failuresIn struct {
	Source string `json:"source,omitempty" jsonschema:"the reporting source (a monitoring system)"`
}

// typeSummary is describe_types' view of one CI type.
type typeSummary struct {
	Name         string                     `json:"name"`
	DisplayName  string                     `json:"display_name,omitempty"`
	Description  string                     `json:"description,omitempty"`
	IdentityKeys []string                   `json:"identity_keys"`
	Attributes   []string                   `json:"attributes,omitempty"`
	Properties   map[string]propertySummary `json:"properties,omitempty"`
	OpenKeys     bool                       `json:"open_keys,omitempty"`
}

type propertySummary struct {
	Type        any    `json:"type,omitempty"`
	Items       any    `json:"items,omitempty"`
	Enum        []any  `json:"enum,omitempty"`
	Format      string `json:"format,omitempty"`
	Description string `json:"description,omitempty"`
	Kinds       []any  `json:"kinds,omitempty"`
}

// relSummary is describe_types' view of one relationship type.
type relSummary struct {
	Name        string          `json:"name"`
	InverseName string          `json:"inverse_name"`
	Description string          `json:"description,omitempty"`
	FromTypes   []string        `json:"from_types"`
	ToTypes     []string        `json:"to_types"`
	Cardinality string          `json:"cardinality"`
	Layer       string          `json:"layer"`
	Impact      json.RawMessage `json:"impact"`
}

// describeTypes lists the CI and relationship types, with each property
// cut down to what writing a filter or reading a CI needs.
func describeTypes(ctx context.Context, c *Client, properties bool) (any, error) {
	var types []struct {
		Name            string          `json:"name"`
		DisplayName     string          `json:"display_name"`
		Description     string          `json:"description"`
		IdentityKeys    []string        `json:"identity_keys"`
		AttributeSchema json.RawMessage `json:"attribute_schema"`
	}
	if err := c.getJSON(ctx, "/api/v1/types", nil, &types); err != nil {
		return nil, err
	}
	var rels []relSummary
	if err := c.getJSON(ctx, "/api/v1/relationship-types", nil, &rels); err != nil {
		return nil, err
	}
	out := struct {
		CITypes           []typeSummary `json:"ci_types"`
		RelationshipTypes []relSummary  `json:"relationship_types"`
	}{CITypes: []typeSummary{}, RelationshipTypes: rels}
	for _, t := range types {
		ts := typeSummary{Name: t.Name, DisplayName: t.DisplayName, Description: t.Description, IdentityKeys: t.IdentityKeys}
		var sch struct {
			Properties           map[string]map[string]any `json:"properties"`
			AdditionalProperties any                       `json:"additionalProperties"`
		}
		if err := json.Unmarshal(t.AttributeSchema, &sch); err != nil {
			return nil, fmt.Errorf("type %s: %w", t.Name, err)
		}
		if b, ok := sch.AdditionalProperties.(bool); sch.AdditionalProperties != nil && (!ok || b) {
			ts.OpenKeys = true
		}
		if properties {
			ts.Properties = map[string]propertySummary{}
			for k, p := range sch.Properties {
				ts.Properties[k] = summarise(p)
			}
		} else {
			ts.Attributes = slices.Sorted(maps.Keys(sch.Properties))
		}
		out.CITypes = append(out.CITypes, ts)
	}
	slices.SortFunc(out.CITypes, func(a, b typeSummary) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func summarise(p map[string]any) propertySummary {
	ps := propertySummary{Type: p["type"]}
	ps.Enum, _ = p["enum"].([]any)
	ps.Format, _ = p["format"].(string)
	ps.Description, _ = p["description"].(string)
	ps.Kinds, _ = p["x-ngcdb-kinds"].([]any)
	if items, ok := p["items"].(map[string]any); ok {
		is := summarise(items)
		is.Description = ""
		if props, ok := items["properties"].(map[string]any); ok {
			keys := make([]string, 0, len(props))
			for k := range props {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			ps.Items = map[string]any{"type": is.Type, "keys": keys}
		} else {
			ps.Items = is
		}
	}
	return ps
}

// compactCI is find_cis' default view of a CI.
type compactCI struct {
	ID            string                     `json:"id"`
	Type          string                     `json:"type"`
	Name          string                     `json:"name"`
	Status        string                     `json:"status"`
	Owner         string                     `json:"owner,omitempty"`
	Tags          []string                   `json:"tags,omitempty"`
	Intended      map[string]json.RawMessage `json:"intended,omitempty"`
	Observed      map[string]json.RawMessage `json:"observed,omitempty"`
	Drift         []string                   `json:"drift,omitempty"`
	Relationships json.RawMessage            `json:"relationships,omitempty"`
}

// compactCIs keeps each CI's effective values and drift keys, dropping
// sources, times and other sources' values.
// ciPage is find_cis's answer: a page of CIs, and whether more match.
type ciPage struct {
	CIs       any    `json:"cis"`
	Count     int    `json:"count"`
	Truncated bool   `json:"truncated"`
	Hint      string `json:"hint,omitempty"`
}

// ciPageOf turns GET /api/cis's answer, asked with limit+1, into a page of
// at most limit CIs that says whether more match.
func ciPageOf(body []byte, limit, offset int, full bool) (ciPage, error) {
	var page ciPage
	if full {
		var cis []json.RawMessage
		if err := json.Unmarshal(body, &cis); err != nil {
			return page, errors.New("unexpected answer from GET /api/cis: " + err.Error())
		}
		page.Truncated = len(cis) > limit
		cis = cis[:min(len(cis), limit)]
		page.CIs, page.Count = cis, len(cis)
	} else {
		cis, err := compactCIs(body)
		if err != nil {
			return page, err
		}
		page.Truncated = len(cis) > limit
		cis = cis[:min(len(cis), limit)]
		page.CIs, page.Count = cis, len(cis)
	}
	if page.Truncated {
		page.Hint = fmt.Sprintf("more CIs match: the next page is offset %d; use count_cis for how many", offset+page.Count)
	}
	return page, nil
}

func compactCIs(body []byte) ([]compactCI, error) {
	type value struct {
		Value json.RawMessage `json:"value"`
	}
	var cis []struct {
		ID         string   `json:"id"`
		Type       string   `json:"type"`
		Name       string   `json:"name"`
		Status     string   `json:"status"`
		Owner      string   `json:"owner"`
		Tags       []string `json:"tags"`
		Attributes map[string]struct {
			Intended *value `json:"intended"`
			Observed *value `json:"observed"`
		} `json:"attributes"`
		Drift []struct {
			Key string `json:"key"`
		} `json:"drift"`
		Relationships json.RawMessage `json:"relationships"`
	}
	if err := json.Unmarshal(body, &cis); err != nil {
		return nil, errors.New("unexpected answer from GET /api/cis: " + err.Error())
	}
	out := make([]compactCI, 0, len(cis))
	for _, ci := range cis {
		cc := compactCI{ID: ci.ID, Type: ci.Type, Name: ci.Name, Status: ci.Status, Owner: ci.Owner, Tags: ci.Tags, Relationships: ci.Relationships}
		for k, a := range ci.Attributes {
			if a.Intended != nil {
				if cc.Intended == nil {
					cc.Intended = map[string]json.RawMessage{}
				}
				cc.Intended[k] = a.Intended.Value
			}
			if a.Observed != nil {
				if cc.Observed == nil {
					cc.Observed = map[string]json.RawMessage{}
				}
				cc.Observed[k] = a.Observed.Value
			}
		}
		for _, d := range ci.Drift {
			cc.Drift = append(cc.Drift, d.Key)
		}
		out = append(out, cc)
	}
	return out, nil
}

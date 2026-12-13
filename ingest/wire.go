// SPDX-License-Identifier: Apache-2.0

// Package ingest defines the wire contract for POST /api/ingest/{source},
// shared by collectors and the server. Collectors import only
// these wire types; they stay dumb and push raw observations, and all
// matching happens on the server in internal/reconcile.
//
// It is the one public package of the module, so collectors in other
// repositories can import it:
//
//	import "github.com/soupyframe/ngcdb/ingest"
//
// It depends on the standard library only (a test enforces this), so
// importing it pulls in none of the server's dependencies' code. The types
// mirror the JSON contract: fields are added, never renamed or removed,
// and unknown request fields are rejected by the server.
package ingest

import "encoding/json"

// Modes.
const (
	// ModeSnapshot means the items are the full truth for the scope: CIs the
	// same source reported for the same scope before but not now go stale.
	ModeSnapshot = "snapshot"
	// ModeDelta upserts the items and marks nothing stale.
	ModeDelta = "delta"
)

// Request is the body of POST /api/ingest/{source}.
type Request struct {
	Mode string `json:"mode"`
	// Scope names what this snapshot covers, for example
	// {"cluster": "pve-a"} or {"ci_type": "vm", "hypervisor": "hv-07"}.
	// Stale detection is per (source, scope). If "ci_type" is set, every item
	// must be of that type.
	Scope map[string]string `json:"scope"`
	Items []Item            `json:"items"`
}

// Item is one observed CI.
type Item struct {
	Type string `json:"type"`
	// Name is used when the item creates a new CI. Defaults to the first
	// string identity value. It is a label, not an identity: to match an
	// existing CI by name, put "name" in Identity. (Only a type with no
	// identity keys at all matches on Name.)
	Name string `json:"name,omitempty"`
	// Identity holds candidate identity values. The type's ordered
	// identity_keys decide which are tried, in which order; the first key
	// that matches an existing CI wins. Identity values are also stored as
	// observed attributes (except the pseudo-key "name").
	Identity map[string]json.RawMessage `json:"identity"`
	// Observed attribute values, validated against the type's schema.
	Observed map[string]json.RawMessage `json:"observed,omitempty"`
	// Relationships from this CI. They replace this source's previous
	// observed edges from this CI, with one exception: in delta mode, an
	// item that omits relationships (absent or null, a nil slice in Go)
	// leaves those edges alone; send an empty list to clear them. In
	// snapshot mode the item is the full truth, so no edges means none.
	Relationships []Edge `json:"relationships"`
	// Packages installed on this CI (a host's package inventory). A list
	// replaces this source's previous list for the CI: new packages are
	// added, missing ones removed. Absent or null (a nil slice in Go)
	// leaves the list alone in both modes, since package lists are costly
	// to gather and often sent separately; send an empty list to clear it.
	Packages []Package `json:"packages,omitzero"`
	// Keep lists observed keys the sender could not read this time (a
	// node whose status call failed, a guest agent the token may not
	// query). In a snapshot, this source's values for keys left out of
	// Observed are removed, except for these, which keep their previous
	// values. A delta removes nothing, so Keep changes nothing there.
	Keep []string `json:"keep,omitempty"`
	// WhenLinked makes the item conditional: it is written only if one of
	// its edges of these relationship types resolves to an existing CI
	// (by identity, address or name). Otherwise it is skipped (result
	// "skipped", not an error) and nothing about it is written, so in a
	// snapshot a CI it made before goes stale like any CI the source
	// stopped reporting. The agent sends its endpoints this way, with
	// ["exposed_by", "consumed_by"]: a listening port becomes a CI only if
	// an application exposes it or a known host connects to it. Edges are
	// checked against CIs that exist when the item is processed, so a
	// target among the request's items must come before it.
	WhenLinked []string `json:"when_linked,omitempty"`
	// Incoming lists the relationship types whose edges into this CI the
	// item reports, as edges with From instead of To (a host saying which
	// applications are deployed_on it). Like the item's other edges they
	// replace this source's previous observed edges of those types into
	// the CI, under the same rule: in delta mode only when Relationships
	// is present. Types not listed are left alone, so edges other items of
	// the same source point at this CI stay. An edge with From must be of
	// a type listed here.
	Incoming []string `json:"incoming,omitempty"`
}

// Package is one installed package. Version is the full version string the
// package manager reports, epoch and release included ("1:3.0.7-27.el9").
type Package struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Arch    string `json:"arch,omitempty"`
	Repo    string `json:"repo,omitempty"`
}

// Edge is an observed relationship from the enclosing item to a CI found by
// identity (which may be another item in the same request), by address or
// by name; or, with From instead of To, from such a CI to the item.
type Edge struct {
	Type string `json:"type"`
	To   Ref    `json:"to,omitzero"`
	// From makes the edge point into the item: from the CI it finds (by
	// identity or name, not address) to the item's CI. The type must be in
	// the item's Incoming. By name it observes a link a person declared:
	// it finds only a CI with an intended edge of this type to the item's
	// CI (an application someone placed on this host), so a sender never
	// adds a CI to a redundant group by itself. A name no such CI has is
	// skipped without a word; several are listed as ambiguous.
	From       Ref             `json:"from,omitzero"`
	Attributes json.RawMessage `json:"attributes,omitempty"`
	Confidence *float32        `json:"confidence,omitempty"`
}

// Ref finds a CI by type and one of identity (the type's identity rules),
// address or name. Type may be left out of a target by address: it is then
// the one CI using the address whose type the relationship type allows.
type Ref struct {
	Type     string                     `json:"type,omitempty"`
	Identity map[string]json.RawMessage `json:"identity,omitempty"`
	// Address finds the CI by an IP address it uses, or, for a type whose
	// schema sets x-ngcdb-address-via, through the CI that uses it: the CI
	// of Type linked by that relationship type to a CI using the address,
	// for example the endpoint that listens_on the host with 192.0.2.21.
	// For any other type (a vm, server or vip) the target is the CI of
	// Type that uses the address itself; with no Type, of a type the
	// relationship type allows. Use it instead of Identity when the sender
	// sees only the far end's address.
	Address string `json:"address,omitempty"`
	// Name finds the CI by name, compared case-insensitively, for a sender
	// that knows only what the target is called, for example the
	// application named like a listening process, or listing it in
	// processes (the type's x-ngcdb-name-keys says which keys count
	// besides the CI's name). Among the non-retired CIs of Type known by
	// that name, the one placed (the type's
	// x-ngcdb-placed-via relationship, deployed_on for application) on a
	// CI this item's edges by identity point to wins; failing that, the only one
	// with the name, if it is placed nowhere. A name no CI has is skipped
	// without a word (most processes are not applications); several or
	// none that fit are listed in Response.Unresolved.
	Name string `json:"name,omitempty"`
	// Match narrows the CIs found by Address to those whose attributes
	// have these values, for example {"protocol": "tcp", "port": 5432}.
	// With Name it only rules out a CI whose value for the key neither
	// equals nor (a list) contains the match value; a CI without the key
	// stays, for example {"listen_ports": 5432}.
	Match map[string]json.RawMessage `json:"match,omitempty"`
}

// Item results.
const (
	ResultCreated   = "created"
	ResultUpdated   = "updated"
	ResultUnchanged = "unchanged"
	ResultFailed    = "failed"
	// ResultSkipped: a conditional item (WhenLinked) none of whose edges
	// resolved; nothing was written.
	ResultSkipped = "skipped"
)

// Response is the body returned by POST /api/ingest/{source}.
type Response struct {
	RunID  string       `json:"run_id"`
	Source string       `json:"source"`
	Mode   string       `json:"mode"`
	Counts Counts       `json:"counts"`
	Items  []ItemResult `json:"items"`
	// StaleSkipped is set when a snapshot had failed items, so stale
	// marking was skipped to avoid staling CIs that merely failed to parse.
	StaleSkipped bool        `json:"stale_skipped,omitempty"`
	Errors       []ItemError `json:"errors"`
	// Unresolved lists edges given by address or name that found no single
	// target: unknown dependencies, for review. They are not errors (the run
	// is not partial for them), and the edge is not written.
	Unresolved []Unresolved `json:"unresolved,omitempty"`
}

// Why an edge given by address or name was not resolved. By name, only
// no_target (CIs have the name, but match rules them out or they are
// placed elsewhere) and ambiguous occur.
const (
	// UnresolvedNoCI: no CI uses the address.
	UnresolvedNoCI = "no_ci"
	// UnresolvedNoTarget: CIs use the address, but none has a target of
	// the type that matches (nothing listens there).
	UnresolvedNoTarget = "no_target"
	// UnresolvedAmbiguous: more than one target matches.
	UnresolvedAmbiguous = "ambiguous"
)

// Unresolved is an edge of Items[Index] given by address or name that found
// no single target.
type Unresolved struct {
	Index        int                        `json:"index"`
	Edge         int                        `json:"edge"`
	Relationship string                     `json:"relationship"`
	Type         string                     `json:"type,omitempty"`
	Address      string                     `json:"address,omitempty"`
	Name         string                     `json:"name,omitempty"`
	Match        map[string]json.RawMessage `json:"match,omitempty"`
	Reason       string                     `json:"reason"`
	// CIs that use the address (no_target, ambiguous) or the targets that
	// matched (ambiguous), as "type/name".
	Candidates []string `json:"candidates,omitempty"`
}

// Counts summarises a run.
type Counts struct {
	Received  int `json:"received"`
	Created   int `json:"created"`
	Updated   int `json:"updated"`
	Unchanged int `json:"unchanged"`
	Failed    int `json:"failed"`
	// Skipped counts conditional items (WhenLinked) that were not written.
	Skipped              int `json:"skipped"`
	Revived              int `json:"revived"`
	Stale                int `json:"stale"`
	RelationshipsCreated int `json:"relationships_created"`
	RelationshipsUpdated int `json:"relationships_updated"`
	RelationshipsDeleted int `json:"relationships_deleted"`
	// Edges given by address that found no single target (see Unresolved).
	RelationshipsUnresolved int `json:"relationships_unresolved"`
	// Package installs added and removed across all items.
	PackagesAdded   int `json:"packages_added"`
	PackagesRemoved int `json:"packages_removed"`
}

// ItemResult is the outcome for Items[Index].
type ItemResult struct {
	Index  int    `json:"index"`
	CIID   string `json:"ci_id,omitempty"`
	Result string `json:"result"`
}

// ItemError explains a failed item, or (when Edge is set) a relationship of
// Items[Index] that couldn't be written. Relationship errors don't fail the
// item.
type ItemError struct {
	Index   int      `json:"index"`
	Edge    *int     `json:"edge,omitempty"`
	Error   string   `json:"error"`
	Details []string `json:"details,omitempty"`
}

// SPDX-License-Identifier: AGPL-3.0-only

// Package config renders a CI's configuration from layered config
// contexts, the data behind Ansible hostvars.
//
// A config context is a named JSON object of variables plus a scope saying
// which CIs it applies to. Rendering a CI merges every matching context from
// the broadest scope to the most specific, then applies the CI's own intended
// attributes last. See merge.go for the merge rules.
//
// Nothing here knows about any CI type: scopes match on CI tags, the CI's ID,
// the value of an attribute named after the scope kind (environment, site,
// role), or the value of any attribute named by scope_key (attribute).
package config

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// Scope kinds, from broadest to most specific. The order is the merge order.
const (
	ScopeGlobal      = "global"
	ScopeEnvironment = "environment"
	ScopeSite        = "site"
	ScopeRole        = "role"
	ScopeAttribute   = "attribute" // any attribute, named by scope_key
	ScopeTag         = "tag"
	ScopeInstance    = "instance" // one CI, by id

	// ScopeInstanceAlias is the old name of ScopeInstance. Input using it is
	// accepted and stored as ScopeInstance.
	ScopeInstanceAlias = "ci"
)

// CanonicalScopeKind maps the old scope kind name "ci" to "instance" and
// returns any other kind unchanged.
func CanonicalScopeKind(kind string) string {
	if kind == ScopeInstanceAlias {
		return ScopeInstance
	}
	return kind
}

// ScopeKinds lists every scope kind in merge order (broad → specific).
var ScopeKinds = []string{ScopeGlobal, ScopeEnvironment, ScopeSite, ScopeRole, ScopeAttribute, ScopeTag, ScopeInstance}

// scopeRank is a scope kind's position in ScopeKinds.
func scopeRank(kind string) int { return slices.Index(ScopeKinds, kind) }

// AttributeScope reports whether contexts of this kind match on a CI
// attribute of the same name (environment, site, role).
func AttributeScope(kind string) bool {
	return kind == ScopeEnvironment || kind == ScopeSite || kind == ScopeRole
}

// MatchKey is the attribute a context's scope compares with: the scope kind
// for environment, site and role, scope_key for an attribute scope, and ""
// for scopes that don't match on an attribute.
func (c Context) MatchKey() string {
	switch {
	case AttributeScope(c.ScopeKind):
		return c.ScopeKind
	case c.ScopeKind == ScopeAttribute:
		return c.ScopeKey
	}
	return ""
}

// ReservedVar is the top-level variable the inventory fills with CI metadata
// (id, type, status, tags, observed values). Contexts may not set it.
const ReservedVar = "ngcdb"

var (
	// NamePattern is the shape of context names (used in URLs and YAML).
	NamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,127}$`)
	// VarPattern is the shape of top-level variable names: valid Ansible
	// variable names.
	VarPattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// Context is a config context: variables for every CI its scope matches.
type Context struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	ScopeKind   string `json:"scope_kind"`
	ScopeKey    string `json:"scope_key,omitempty"` // the attribute, for scope_kind "attribute"
	ScopeValue  string `json:"scope_value,omitempty"`
	// ScopeCI names an instance context's CI by type and name, in place of
	// its UUID in scope_value. Only context files use it: ngcdbctl resolves
	// it to scope_value before sending, and the server refuses it.
	ScopeCI *CIRef          `json:"scope_ci,omitempty"`
	Weight  int             `json:"weight"`
	Data    json.RawMessage `json:"data"`

	// Server-managed; ignored on input.
	CreatedAt time.Time `json:"created_at,omitzero"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// CIRef names a CI by type and name. A UUID only means something in one
// database, so a context file kept in Git names an instance context's CI
// this way. It resolves to the one CI of that type and name that is not
// retired; anything else (none, or several) is an error.
type CIRef struct {
	Type string `json:"type" yaml:"type"`
	Name string `json:"name" yaml:"name"`
}

func (r CIRef) String() string { return r.Type + "/" + r.Name }

// Normalize fills defaults and canonicalises the data so that a definition
// read from YAML compares equal to the same one read back from the server.
func (c *Context) Normalize() {
	c.ScopeKind = CanonicalScopeKind(c.ScopeKind)
	if c.ScopeKind == ScopeInstance {
		c.ScopeValue = strings.ToLower(c.ScopeValue)
	}
	if len(c.Data) == 0 {
		c.Data = json.RawMessage(`{}`)
	}
	c.Data = schema.CanonicalJSON(c.Data)
}

// Check validates a context definition and normalizes it. It returns every
// problem found as schema.Problems.
func (c *Context) Check() error {
	c.Normalize()
	var p schema.Problems
	if !NamePattern.MatchString(c.Name) {
		p = append(p, fmt.Sprintf("name %q must match %s", c.Name, NamePattern))
	}
	switch {
	case scopeRank(c.ScopeKind) < 0:
		p = append(p, fmt.Sprintf("scope_kind %q must be one of %v", c.ScopeKind, ScopeKinds))
	case c.ScopeKind == ScopeGlobal && c.ScopeValue != "":
		p = append(p, "scope_value must be empty for a global context")
	case c.ScopeCI != nil && c.ScopeKind != ScopeInstance:
		p = append(p, "scope_ci is only used with scope_kind \"instance\"")
	case c.ScopeCI != nil && c.ScopeValue != "":
		p = append(p, "scope_ci and scope_value are alternatives: set one")
	case c.ScopeCI != nil:
		if !schema.NamePattern.MatchString(c.ScopeCI.Type) {
			p = append(p, fmt.Sprintf("scope_ci.type %q must be a CI type name (matching %s)", c.ScopeCI.Type, schema.NamePattern))
		}
		if strings.TrimSpace(c.ScopeCI.Name) == "" {
			p = append(p, "scope_ci.name is required")
		}
	case c.ScopeKind != ScopeGlobal && c.ScopeValue == "":
		p = append(p, fmt.Sprintf("scope_value is required for scope_kind %q", c.ScopeKind))
	case c.ScopeKind == ScopeInstance && !uuidPattern.MatchString(c.ScopeValue):
		p = append(p, "scope_value must be a CI id (UUID) for scope_kind \"instance\" (or name the CI with scope_ci: {type, name})")
	}
	switch {
	case c.ScopeKind == ScopeAttribute && !schema.NamePattern.MatchString(c.ScopeKey):
		p = append(p, fmt.Sprintf("scope_key: an attribute scope needs the attribute name (matching %s)", schema.NamePattern))
	case c.ScopeKind != ScopeAttribute && c.ScopeKey != "":
		p = append(p, "scope_key is only used with scope_kind \"attribute\"")
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(c.Data, &data); err != nil || data == nil {
		p = append(p, "data must be a JSON object")
	}
	for _, k := range sortedKeys(data) {
		switch {
		case k == ReservedVar:
			p = append(p, fmt.Sprintf("data: %q is reserved for ngcdb metadata", k))
		case !VarPattern.MatchString(k):
			p = append(p, fmt.Sprintf("data: key %q is not a valid Ansible variable name (%s)", k, VarPattern))
		}
	}
	if len(p) > 0 {
		return p
	}
	return nil
}

// Same reports whether two definitions are equal, ignoring server-managed
// fields (ID and timestamps).
func Same(a, b Context) bool {
	a.Normalize()
	b.Normalize()
	return a.Name == b.Name && a.Description == b.Description && a.ScopeKind == b.ScopeKind &&
		a.ScopeKey == b.ScopeKey && a.ScopeValue == b.ScopeValue && ptrEqual(a.ScopeCI, b.ScopeCI) && a.Weight == b.Weight && schema.JSONEqual(a.Data, b.Data)
}

func ptrEqual[T comparable](a, b *T) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

// Label is how a context is named in provenance: "context:<name>".
func (c Context) Label() string { return "context:" + c.Name }

// less orders contexts for merging: by scope (broad first), then weight
// (lower first, so the highest weight wins), then name.
func less(a, b *Context) int {
	if d := scopeRank(a.ScopeKind) - scopeRank(b.ScopeKind); d != 0 {
		return d
	}
	if a.Weight != b.Weight {
		if a.Weight < b.Weight {
			return -1
		}
		return 1
	}
	return strings.Compare(a.Name, b.Name)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

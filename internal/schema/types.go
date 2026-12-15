// SPDX-License-Identifier: AGPL-3.0-only

// Package schema holds ngcdb's runtime type system: CI type and relationship
// type definitions (loaded from YAML schema packs or the API), compiled JSON
// Schema validators for attribute values, and drift comparison. Nothing here
// knows about any particular CI type: types are data.
package schema

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Kind says whether a value was declared (intended) or discovered (observed).
type Kind string

const (
	Intended Kind = "intended"
	Observed Kind = "observed"
)

// Valid reports whether k is one of the two known kinds.
func (k Kind) Valid() bool { return k == Intended || k == Observed }

// ParseKind converts s to a Kind, or returns an error naming the valid values.
func ParseKind(s string) (Kind, error) {
	k := Kind(s)
	if !k.Valid() {
		return "", fmt.Errorf("kind must be %q or %q, got %q", Intended, Observed, s)
	}
	return k, nil
}

// NamePattern is the shape of type names, relationship type names and
// attribute keys. Attribute keys follow it too so they are always valid
// Ansible variable names.
var NamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// IdentityName is the pseudo identity key that matches a CI's name.
const IdentityName = "name"

// CIType is a CI type definition. AttributeSchema is a JSON Schema object
// whose properties are the type's attributes.
type CIType struct {
	Name            string          `json:"name"`
	DisplayName     string          `json:"display_name,omitempty"`
	Description     string          `json:"description,omitempty"`
	IdentityKeys    []string        `json:"identity_keys"`
	AttributeSchema json.RawMessage `json:"attribute_schema"`

	// Server-managed; ignored on input.
	Version   int       `json:"version,omitzero"`
	CreatedAt time.Time `json:"created_at,omitzero"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// Cardinality values for RelationshipType.Cardinality.
const (
	OneToOne   = "one_to_one"
	OneToMany  = "one_to_many"
	ManyToOne  = "many_to_one"
	ManyToMany = "many_to_many"
)

var (
	cardinalities     = []string{OneToOne, OneToMany, ManyToOne, ManyToMany}
	layers            = []string{"physical", "virtual", "network", "application", "service", "business"}
	impactDirections  = []string{"none", "to_from", "from_to", "both"}
	impactModes       = []string{"full", "degraded", "redundant", "none"}
	defaultObjectJSON = json.RawMessage(`{"type":"object"}`)
)

// Impact is a relationship type's failure propagation rule.
// Direction "to_from" means a failure of the "to" CI affects the "from" CI
// (a node failing takes down the VMs that run_on it).
type Impact struct {
	Direction string `json:"direction"`
	Mode      string `json:"mode"`
}

// RelationshipType is a relationship type definition.
type RelationshipType struct {
	Name            string          `json:"name"`
	InverseName     string          `json:"inverse_name"`
	Description     string          `json:"description,omitempty"`
	FromTypes       []string        `json:"from_types"`
	ToTypes         []string        `json:"to_types"`
	Cardinality     string          `json:"cardinality"`
	Layer           string          `json:"layer"`
	Impact          Impact          `json:"impact"`
	AttributeSchema json.RawMessage `json:"attribute_schema"`
	Rollups         []Rollup        `json:"rollups,omitempty"`
	// DeclaredBy names the ingest sources whose observed edges of this
	// type count as declared: they read the relationship from the
	// resources' own configuration (Azure names a function app's storage
	// account), so edge drift doesn't ask a person to declare it again.
	// Edges other sources observe, such as the agent's from traffic, are
	// still drift until declared.
	DeclaredBy []string `json:"declared_by,omitempty"`

	Version   int       `json:"version,omitzero"`
	CreatedAt time.Time `json:"created_at,omitzero"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// Rollup is a roll-up rule on a relationship type: a
// chain of edges that implies this relationship between its two ends, so
// observed traffic (host connects_to endpoint, endpoint listens_on host)
// can be compared with declared dependencies (edge drift). Each step of
// Path names a relationship type, read from → to, or an inverse name, read
// to → from; "a|b" accepts either. FromTypes and ToTypes, when set, limit
// the CI types at the two ends of the chain.
type Rollup struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	FromTypes   []string `json:"from_types,omitempty"`
	ToTypes     []string `json:"to_types,omitempty"`
	Path        []string `json:"path"`
	// Match narrows the chain by what an edge on it names.
	Match *RollupMatch `json:"match,omitempty"`
}

// RollupMatch says that the edge of one step names the CI another step
// leaves from, so a chain through a shared CI counts only for the one that
// is meant: of the applications on a host, the one whose process made the
// connection. Step and Names are steps as Path writes them, Names the same
// or an earlier one. Attribute is a property of Step's edges, a string or
// a list of them; one of its values must be a name the CI is known by (its
// type's x-ngcdb-name-keys), ignoring case. Where no edge of the step
// between the two CIs has a value the chain still counts, as a guess.
type RollupMatch struct {
	Step      string `json:"step"`
	Attribute string `json:"attribute"`
	Names     string `json:"names"`
}

// Steps splits each step of the path into its alternatives.
func (r Rollup) Steps() [][]string {
	out := make([][]string, len(r.Path))
	for i, s := range r.Path {
		out[i] = strings.Split(s, "|")
	}
	return out
}

// Normalize fills defaults so that a definition read from YAML compares equal
// to the same definition read back from the server.
func (t *CIType) Normalize() {
	if t.IdentityKeys == nil {
		t.IdentityKeys = []string{}
	}
	if len(t.AttributeSchema) == 0 {
		t.AttributeSchema = defaultObjectJSON
	}
	t.AttributeSchema = canonicalJSON(t.AttributeSchema)
}

// Normalize fills defaults; see CIType.Normalize.
func (t *RelationshipType) Normalize() {
	if t.FromTypes == nil {
		t.FromTypes = []string{}
	}
	if t.ToTypes == nil {
		t.ToTypes = []string{}
	}
	if t.Cardinality == "" {
		t.Cardinality = ManyToMany
	}
	if t.Layer == "" {
		t.Layer = "application"
	}
	if t.Impact.Direction == "" {
		t.Impact.Direction = "none"
	}
	if t.Impact.Mode == "" {
		t.Impact.Mode = "full"
	}
	if len(t.AttributeSchema) == 0 {
		t.AttributeSchema = defaultObjectJSON
	}
	t.AttributeSchema = canonicalJSON(t.AttributeSchema)
	if t.Rollups == nil {
		t.Rollups = []Rollup{}
	}
	if t.DeclaredBy == nil {
		t.DeclaredBy = []string{}
	}
	for i := range t.Rollups {
		r := &t.Rollups[i]
		if r.FromTypes == nil {
			r.FromTypes = []string{}
		}
		if r.ToTypes == nil {
			r.ToTypes = []string{}
		}
		if r.Path == nil {
			r.Path = []string{}
		}
	}
}

// Check validates a CI type definition, including compiling its schema. It
// returns every problem found, not just the first.
func (t *CIType) Check() error {
	t.Normalize()
	var errs []string
	if !NamePattern.MatchString(t.Name) {
		errs = append(errs, fmt.Sprintf("name %q must match %s", t.Name, NamePattern))
	}
	compiled, err := Compile("ci_type/"+t.Name, t.AttributeSchema)
	if err != nil {
		errs = append(errs, err.Error())
	}
	seen := map[string]bool{}
	for _, k := range t.IdentityKeys {
		switch {
		case seen[k]:
			errs = append(errs, fmt.Sprintf("identity key %q listed twice", k))
		case k == IdentityName:
		case compiled != nil && !compiled.Has(k):
			errs = append(errs, fmt.Sprintf("identity key %q is not a property of attribute_schema", k))
		}
		seen[k] = true
	}
	return joinProblems(errs)
}

// Check validates a relationship type definition.
func (t *RelationshipType) Check() error {
	t.Normalize()
	var errs []string
	if !NamePattern.MatchString(t.Name) {
		errs = append(errs, fmt.Sprintf("name %q must match %s", t.Name, NamePattern))
	}
	if !NamePattern.MatchString(t.InverseName) {
		errs = append(errs, fmt.Sprintf("inverse_name %q must match %s", t.InverseName, NamePattern))
	}
	for _, n := range append(slices.Clone(t.FromTypes), t.ToTypes...) {
		if !NamePattern.MatchString(n) {
			errs = append(errs, fmt.Sprintf("type %q in from_types/to_types must match %s", n, NamePattern))
		}
	}
	if !slices.Contains(cardinalities, t.Cardinality) {
		errs = append(errs, fmt.Sprintf("cardinality must be one of %v", cardinalities))
	}
	if !slices.Contains(layers, t.Layer) {
		errs = append(errs, fmt.Sprintf("layer must be one of %v", layers))
	}
	if !slices.Contains(impactDirections, t.Impact.Direction) {
		errs = append(errs, fmt.Sprintf("impact.direction must be one of %v", impactDirections))
	}
	if !slices.Contains(impactModes, t.Impact.Mode) {
		errs = append(errs, fmt.Sprintf("impact.mode must be one of %v", impactModes))
	}
	if _, err := Compile("relationship_type/"+t.Name, t.AttributeSchema); err != nil {
		errs = append(errs, err.Error())
	}
	_, modeErrs := impactModeKeys(t.AttributeSchema)
	errs = append(errs, modeErrs...)
	for i, s := range t.DeclaredBy {
		if !SourcePattern.MatchString(s) {
			errs = append(errs, fmt.Sprintf("declared_by[%d]: %q is not a source name (%s)", i, s, SourcePattern))
		} else if slices.Index(t.DeclaredBy, s) != i {
			errs = append(errs, fmt.Sprintf("declared_by[%d]: %q listed twice", i, s))
		}
	}
	names := map[string]bool{}
	for i, r := range t.Rollups {
		where := fmt.Sprintf("rollups[%d]", i)
		if !NamePattern.MatchString(r.Name) {
			errs = append(errs, fmt.Sprintf("%s: name %q must match %s", where, r.Name, NamePattern))
		} else if names[r.Name] {
			errs = append(errs, fmt.Sprintf("%s: name %q used twice", where, r.Name))
		}
		names[r.Name] = true
		for _, n := range append(slices.Clone(r.FromTypes), r.ToTypes...) {
			if !NamePattern.MatchString(n) {
				errs = append(errs, fmt.Sprintf("%s: type %q in from_types/to_types must match %s", where, n, NamePattern))
			}
		}
		if len(r.Path) == 0 {
			errs = append(errs, where+": path must have at least one step")
		}
		for j, step := range r.Steps() {
			for _, n := range step {
				if !NamePattern.MatchString(n) {
					errs = append(errs, fmt.Sprintf("%s: path[%d]: %q must be relationship type names or inverse names, separated by |", where, j, r.Path[j]))
					break
				}
			}
		}
		if r.Match != nil {
			errs = append(errs, r.checkMatch(where+".match")...)
		}
	}
	return joinProblems(errs)
}

// checkMatch checks a roll-up's match against its path.
func (r Rollup) checkMatch(where string) []string {
	var errs []string
	index := func(field, step string) int {
		i := slices.Index(r.Path, step)
		if i < 0 {
			errs = append(errs, fmt.Sprintf("%s.%s: %q is not a step of path", where, field, step))
		} else if slices.Contains(r.Path[i+1:], step) {
			errs = append(errs, fmt.Sprintf("%s.%s: %q is in path more than once", where, field, step))
		}
		return i
	}
	step, names := index("step", r.Match.Step), index("names", r.Match.Names)
	if step >= 0 && names > step {
		errs = append(errs, fmt.Sprintf("%s.names: %q comes after %q in path", where, r.Match.Names, r.Match.Step))
	}
	if !NamePattern.MatchString(r.Match.Attribute) {
		errs = append(errs, fmt.Sprintf("%s.attribute: %q must match %s", where, r.Match.Attribute, NamePattern))
	}
	return errs
}

// canonicalJSON re-encodes raw with sorted keys and no insignificant
// whitespace, so stored and file-loaded schemas compare byte for byte. Invalid
// JSON is returned unchanged for Compile to report.
func canonicalJSON(raw json.RawMessage) json.RawMessage {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw
	}
	out, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return out
}

// CanonicalJSON is canonicalJSON for other packages.
func CanonicalJSON(raw json.RawMessage) json.RawMessage { return canonicalJSON(raw) }

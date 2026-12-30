// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

var printer = message.NewPrinter(language.English)

// Extension keywords. JSON Schema ignores unknown keywords, so these ride
// along in the stored schema without affecting validation.
const (
	// KeywordKinds restricts which kinds may be written: ["intended"],
	// ["observed"] or both (the default when absent).
	KeywordKinds = "x-ngcdb-kinds"
	// KeywordObservedAs names the observed key an intended property is
	// compared with for drift (default: the same key).
	KeywordObservedAs = "x-ngcdb-observed-as"
	// KeywordCompare selects the drift comparison: "exact" (default), "set"
	// (arrays compared as sets), "covers" (the intended array must hold
	// every observed element; it may hold more, such as roles a collector
	// can't see) or "version" (a string property holding a version:
	// compared as package versions, internal/pkgver, both for drift and by
	// attribute filters, so "7.10" sorts after "7.9").
	KeywordCompare = "x-ngcdb-compare"
	// KeywordLabels maps enum values to display names for the UI, for
	// example {"vpn_concentrator": "VPN concentrator"}. Allowed on a property
	// with an enum, or on an array's items with an enum. The stored value
	// stays the enum value.
	KeywordLabels = "x-ngcdb-labels"
	// KeywordColumns lists the properties the UI shows as table columns,
	// in order (stored schemas don't keep key order). On the items of an
	// array of objects it is that table's columns, others left out; at
	// the top level of a type's schema it is what the type's CI list
	// shows by default, in place of the identity keys.
	KeywordColumns = "x-ngcdb-columns"
)

// Problems is a list of human-readable validation problems. The API maps it
// to HTTP 422 with the list as "details".
type Problems []string

func (p Problems) Error() string { return strings.Join(p, "; ") }

func joinProblems(errs []string) error {
	if len(errs) == 0 {
		return nil
	}
	return Problems(errs)
}

// AsProblems unwraps err into Problems if it is (or wraps) one.
func AsProblems(err error) (Problems, bool) {
	var p Problems
	if errors.As(err, &p) {
		return p, true
	}
	return nil, false
}

// Property is one compiled attribute of a type.
type Property struct {
	Key        string
	schema     *jsonschema.Schema
	Kinds      []Kind // nil means both
	ObservedAs string // drift partner key; "" means Key
	CompareSet bool
	// CompareCovers: drift only when an observed element is missing from
	// the intended array.
	CompareCovers bool
	// CompareVersion: the values are versions, compared with
	// internal/pkgver for drift, filters and sorting.
	CompareVersion bool
	// Sources is the property's x-ngcdb-sources (nil: the type's).
	Sources []string
	// IP: the values are IP addresses (format ipv4/ipv6), read by IPAM.
	IP bool
}

// AllowsKind reports whether values of kind k may be written to p.
func (p *Property) AllowsKind(k Kind) bool {
	return p.Kinds == nil || slices.Contains(p.Kinds, k)
}

// Compiled is a type's attribute schema compiled for per-key validation.
type Compiled struct {
	props map[string]*Property
	// additional validates keys not in properties; nil with allowAny false
	// means unknown keys are rejected.
	additional *jsonschema.Schema
	allowAny   bool
	// sources is the type-wide x-ngcdb-sources.
	sources []string
}

// Has reports whether key is a declared property.
func (c *Compiled) Has(key string) bool { _, ok := c.props[key]; return ok }

// Property returns the declared property for key, or nil.
func (c *Compiled) Property(key string) *Property { return c.props[key] }

// IsVersion reports whether key's values are versions
// (x-ngcdb-compare: version).
func (c *Compiled) IsVersion(key string) bool {
	p := c.props[key]
	return p != nil && p.CompareVersion
}

// Keys returns the declared property keys, sorted.
func (c *Compiled) Keys() []string {
	keys := make([]string, 0, len(c.props))
	for k := range c.props {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// Compile compiles an attribute schema. id only names the in-memory resource
// in error messages (for example "ci_type/vm").
func Compile(id string, raw json.RawMessage) (*Compiled, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, Problems{fmt.Sprintf("%s: attribute_schema is not valid JSON: %v", id, err)}
	}
	obj, ok := doc.(map[string]any)
	if !ok {
		return nil, Problems{fmt.Sprintf("%s: attribute_schema must be a JSON object", id)}
	}
	if t, ok := obj["type"]; ok && t != "object" {
		return nil, Problems{fmt.Sprintf(`%s: attribute_schema "type" must be "object"`, id)}
	}
	if findUse(obj) {
		return nil, Problems{fmt.Sprintf("%s: %s refers to a schema pack definition; ngcdbctl schema apply inlines it, so send the resolved schema", id, KeywordUse)}
	}

	url := "mem://ngcdb/" + id + ".json"
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.AssertFormat()
	if err := c.AddResource(url, doc); err != nil {
		return nil, Problems{fmt.Sprintf("%s: %v", id, err)}
	}
	// Compiling the root validates the whole document against the metaschema.
	if _, err := c.Compile(url); err != nil {
		return nil, Problems{fmt.Sprintf("%s: invalid JSON Schema: %v", id, err)}
	}

	out := &Compiled{props: map[string]*Property{}}
	var errs []string
	for _, kw := range []string{KeywordInventory, KeywordImpactSummary, KeywordDetail} {
		if v, ok := obj[kw]; ok {
			if _, isBool := v.(bool); !isBool {
				errs = append(errs, fmt.Sprintf("%s: %s must be true or false", id, kw))
			}
		}
	}
	for _, kw := range []string{KeywordAddressVia, KeywordPlacedVia} {
		if v, ok := obj[kw]; ok {
			errs = append(errs, checkRelationshipKeyword(id, kw, v)...)
		}
	}
	if v, ok := obj[KeywordFailure]; ok {
		errs = append(errs, checkFailure(id, v)...)
	}
	if v, ok := obj[KeywordMenuGroup]; ok {
		errs = append(errs, checkMenuGroup(id, v)...)
	}
	if v, ok := obj[KeywordSources]; ok {
		var e []string
		out.sources, e = readSources(id, "", v)
		errs = append(errs, e...)
	}
	props, _ := obj["properties"].(map[string]any)
	for key, rawProp := range props {
		if !NamePattern.MatchString(key) {
			errs = append(errs, fmt.Sprintf("%s: property %q must match %s", id, key, NamePattern))
			continue
		}
		sch, err := c.Compile(url + "#/properties/" + key)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: property %q: %v", id, key, err))
			continue
		}
		p := &Property{Key: key, schema: sch}
		if pm, ok := rawProp.(map[string]any); ok {
			errs = append(errs, p.readExtensions(id, pm)...)
			p.IP = isIPSchema(pm)
		}
		out.props[key] = p
	}
	for _, p := range out.props {
		if p.ObservedAs != "" && !out.Has(p.ObservedAs) {
			errs = append(errs, fmt.Sprintf("%s: property %q: %s %q is not a property", id, p.Key, KeywordObservedAs, p.ObservedAs))
		}
	}

	if v, ok := obj[KeywordNameKeys]; ok {
		errs = append(errs, checkNameKeys(id, v, out)...)
	}
	errs = append(errs, checkColumns(id, "the type's", obj, maxListColumns)...)
	if v, ok := obj[KeywordFacts]; ok {
		errs = append(errs, checkFacts(id, v, out)...)
	}

	switch ap := obj["additionalProperties"].(type) {
	case nil:
	case bool:
		out.allowAny = ap
	case map[string]any:
		sch, err := c.Compile(url + "#/additionalProperties")
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: additionalProperties: %v", id, err))
		}
		out.additional = sch
	}
	if err := joinProblems(errs); err != nil {
		return nil, err
	}
	return out, nil
}

func (p *Property) readExtensions(id string, pm map[string]any) []string {
	var errs []string
	if v, ok := pm[KeywordKinds]; ok {
		arr, ok := v.([]any)
		if !ok || len(arr) == 0 {
			errs = append(errs, fmt.Sprintf("%s: property %q: %s must be a non-empty array", id, p.Key, KeywordKinds))
		}
		for _, e := range arr {
			s, _ := e.(string)
			k, err := ParseKind(s)
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s: property %q: %s: %v", id, p.Key, KeywordKinds, err))
				continue
			}
			p.Kinds = append(p.Kinds, k)
		}
	}
	if v, ok := pm[KeywordObservedAs]; ok {
		s, ok := v.(string)
		if !ok || s == "" {
			errs = append(errs, fmt.Sprintf("%s: property %q: %s must be a property name", id, p.Key, KeywordObservedAs))
		}
		p.ObservedAs = s
	}
	errs = append(errs, checkLabels(id, p.Key, pm)...)
	if items, ok := pm["items"].(map[string]any); ok {
		errs = append(errs, checkLabels(id, p.Key+" items", items)...)
		errs = append(errs, checkColumns(fmt.Sprintf("%s: property %q", id, p.Key+" items"), "the items'", items, 0)...)
	}
	if v, ok := pm[KeywordSources]; ok {
		var e []string
		p.Sources, e = readSources(id, fmt.Sprintf("property %q: ", p.Key), v)
		errs = append(errs, e...)
	}
	if v, ok := pm[KeywordCompare]; ok {
		switch v {
		case "set":
			p.CompareSet = true
		case "covers":
			p.CompareCovers = true
		case "version":
			if t, ok := pm["type"]; ok && t != "string" {
				errs = append(errs, fmt.Sprintf(`%s: property %q: %s "version" needs a string property`, id, p.Key, KeywordCompare))
			}
			p.CompareVersion = true
		case "exact":
		default:
			errs = append(errs, fmt.Sprintf(`%s: property %q: %s must be "exact", "set", "covers" or "version"`, id, p.Key, KeywordCompare))
		}
	}
	errs = append(errs, checkClientVersion(id, p, pm)...)
	return errs
}

// checkLabels checks x-ngcdb-labels on one schema object: a map from enum
// values to non-empty display names.
func checkLabels(id, where string, m map[string]any) []string {
	v, ok := m[KeywordLabels]
	if !ok {
		return nil
	}
	labels, ok := v.(map[string]any)
	if !ok {
		return []string{fmt.Sprintf("%s: property %q: %s must map enum values to display names", id, where, KeywordLabels)}
	}
	enum, _ := m["enum"].([]any)
	if len(enum) == 0 {
		return []string{fmt.Sprintf("%s: property %q: %s needs an enum next to it", id, where, KeywordLabels)}
	}
	var errs []string
	for _, k := range sortedKeys(labels) {
		if s, ok := labels[k].(string); !ok || s == "" {
			errs = append(errs, fmt.Sprintf("%s: property %q: %s: the label for %q must be a non-empty string", id, where, KeywordLabels, k))
		}
		if !slices.Contains(enum, any(k)) {
			errs = append(errs, fmt.Sprintf("%s: property %q: %s: %q is not one of the enum values", id, where, KeywordLabels, k))
		}
	}
	return errs
}

// maxListColumns is how many of its own columns a type's list may have:
// with the name, environment and status they are six, what fits beside the
// preview at 1366 px.
const maxListColumns = 3

// checkColumns checks x-ngcdb-columns: a non-empty list of distinct
// property names of the object schema m, at most max (0 for any number).
// at is where m is, of whose properties they are ("the items'").
func checkColumns(at, of string, m map[string]any, max int) []string {
	v, ok := m[KeywordColumns]
	if !ok {
		return nil
	}
	list, ok := v.([]any)
	props, _ := m["properties"].(map[string]any)
	if !ok || len(list) == 0 || props == nil {
		return []string{fmt.Sprintf("%s: %s must list property names, out of %s properties", at, KeywordColumns, of)}
	}
	var errs []string
	if max > 0 && len(list) > max {
		errs = append(errs, fmt.Sprintf("%s: %s may list at most %d properties", at, KeywordColumns, max))
	}
	seen := map[string]bool{}
	for _, c := range list {
		s, ok := c.(string)
		switch {
		case !ok:
			errs = append(errs, fmt.Sprintf("%s: %s: %v is not a property name", at, KeywordColumns, c))
		case props[s] == nil:
			errs = append(errs, fmt.Sprintf("%s: %s: %q is not one of %s properties", at, KeywordColumns, s, of))
		case seen[s]:
			errs = append(errs, fmt.Sprintf("%s: %s: %q is listed twice", at, KeywordColumns, s))
		}
		seen[s] = true
	}
	return errs
}

// ValidateValue checks one attribute value (raw JSON) for key and kind.
func (c *Compiled) ValidateValue(key string, kind Kind, raw json.RawMessage) error {
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return Problems{fmt.Sprintf("%s: value is not valid JSON: %v", key, err)}
	}
	p, ok := c.props[key]
	switch {
	case ok:
		if !p.AllowsKind(kind) {
			return Problems{fmt.Sprintf("%s: %s values are not allowed (schema allows %v)", key, kind, p.Kinds)}
		}
		return wrapValidation(key, p.schema.Validate(v))
	case c.additional != nil:
		return wrapValidation(key, c.additional.Validate(v))
	case c.allowAny:
		return nil
	default:
		return Problems{fmt.Sprintf("%s: unknown attribute (not in the type's schema)", key)}
	}
}

// ValidateObject validates a whole object (relationship edge attributes)
// against every rule of the schema.
func (c *Compiled) ValidateObject(raw json.RawMessage) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return Problems{"attributes must be a JSON object"}
	}
	var errs []string
	for _, k := range sortedKeys(m) {
		if err := c.ValidateValue(k, Intended, m[k]); err != nil {
			errs = append(errs, err.Error())
		}
	}
	return joinProblems(errs)
}

func wrapValidation(key string, err error) error {
	if err == nil {
		return nil
	}
	var ve *jsonschema.ValidationError
	if errors.As(err, &ve) {
		var lines []string
		for _, u := range leafErrors(ve) {
			lines = append(lines, fmt.Sprintf("%s: %s", key, u))
		}
		if len(lines) > 0 {
			return Problems(lines)
		}
	}
	return Problems{fmt.Sprintf("%s: %v", key, err)}
}

// leafErrors flattens a validation error tree into one line per leaf cause.
func leafErrors(ve *jsonschema.ValidationError) []string {
	if len(ve.Causes) == 0 {
		loc := "/" + strings.Join(ve.InstanceLocation, "/")
		msg := ve.ErrorKind.LocalizedString(printer)
		if loc == "/" {
			return []string{msg}
		}
		return []string{loc + ": " + msg}
	}
	var out []string
	for _, c := range ve.Causes {
		out = append(out, leafErrors(c)...)
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// Cache memoises compiled schemas by id. Types change at runtime, so callers
// always pass the version and schema they just read from the database; an
// entry is reused only if both match. The version alone is not enough: a type
// that is deleted and created again starts at version 1 with a different
// schema. Safe for concurrent use.
type Cache struct {
	mu sync.Mutex
	m  map[string]cacheEntry
}

type cacheEntry struct {
	version  int
	raw      string
	compiled *Compiled
}

// NewCache returns an empty cache.
func NewCache() *Cache { return &Cache{m: map[string]cacheEntry{}} }

// Get returns the compiled schema for id at version, compiling raw on a miss.
func (c *Cache) Get(id string, version int, raw json.RawMessage) (*Compiled, error) {
	c.mu.Lock()
	e, ok := c.m[id]
	c.mu.Unlock()
	if ok && e.version == version && e.raw == string(raw) {
		return e.compiled, nil
	}
	compiled, err := Compile(id, raw)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.m[id] = cacheEntry{version: version, raw: string(raw), compiled: compiled}
	c.mu.Unlock()
	return compiled, nil
}

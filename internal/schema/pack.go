// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Document kinds in a schema pack.
const (
	DocCIType           = "ci_type"
	DocRelationshipType = "relationship_type"
	DocDefinitions      = "definitions" // shared schema fragments (definitions.go)
)

// Pack is the set of definitions loaded from one or more YAML files.
type Pack struct {
	CITypes           []CIType
	RelationshipTypes []RelationshipType
	// Definitions are the shared schema fragments, already inlined into the
	// types above wherever x-ngcdb-use names them.
	Definitions map[string]any

	pending []pendingDoc // type documents, checked once every file is read
}

type pendingDoc struct {
	where string
	kind  string
	doc   map[string]any
}

// LoadPaths loads every *.yaml / *.yml file under each path (a file or a
// directory, walked recursively) into one Pack. Each YAML document must carry
// a top-level "kind" of "ci_type" or "relationship_type"; the rest of the
// document is the definition in the same shape the API uses.
func LoadPaths(paths ...string) (*Pack, error) {
	var files []string
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			files = append(files, p)
			continue
		}
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			ext := strings.ToLower(filepath.Ext(path))
			if !d.IsDir() && (ext == ".yaml" || ext == ".yml") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	slices.Sort(files)

	pack := &Pack{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		if err := pack.add(f, data); err != nil {
			return nil, err
		}
	}
	if err := pack.finish(); err != nil {
		return nil, err
	}
	return pack, pack.check()
}

// Parse loads a pack from YAML bytes (several documents separated by ---).
func Parse(name string, data []byte) (*Pack, error) {
	pack := &Pack{}
	if err := pack.add(name, data); err != nil {
		return nil, err
	}
	if err := pack.finish(); err != nil {
		return nil, err
	}
	return pack, pack.check()
}

func (p *Pack) add(file string, data []byte) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for i := 1; ; i++ {
		var doc map[string]any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: document %d: %w", file, i, err)
		}
		if doc == nil {
			continue
		}
		kind, _ := doc["kind"].(string)
		delete(doc, "kind")
		where := fmt.Sprintf("%s: document %d", file, i)
		switch kind {
		case DocCIType, DocRelationshipType:
			// Checked in finish, once every definition is known.
			p.pending = append(p.pending, pendingDoc{where: where, kind: kind, doc: doc})
		case DocDefinitions:
			if err := p.addDefinitions(where, doc); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s: kind must be %q, %q or %q, got %q", where, DocCIType, DocRelationshipType, DocDefinitions, kind)
		}
	}
}

func (p *Pack) addDefinitions(where string, doc map[string]any) error {
	defs, ok := doc["definitions"].(map[string]any)
	if !ok || len(doc) != 1 {
		return fmt.Errorf("%s: a definitions document has one key, definitions, holding named schemas", where)
	}
	if p.Definitions == nil {
		p.Definitions = map[string]any{}
	}
	for name, def := range defs {
		if !NamePattern.MatchString(name) {
			return fmt.Errorf("%s: definition name %q must match %s", where, name, NamePattern)
		}
		if _, dup := p.Definitions[name]; dup {
			return fmt.Errorf("%s: definition %q defined twice", where, name)
		}
		if _, ok := def.(map[string]any); !ok {
			return fmt.Errorf("%s: definition %q must be a schema object", where, name)
		}
		p.Definitions[name] = def
	}
	return nil
}

// finish inlines shared definitions into each type document, then decodes
// and checks it.
func (p *Pack) finish() error {
	for _, d := range p.pending {
		if s, ok := d.doc["attribute_schema"]; ok {
			r, err := resolveUses(s, p.Definitions, nil)
			if err != nil {
				return fmt.Errorf("%s (%v): attribute_schema: %w", d.where, d.doc["name"], err)
			}
			d.doc["attribute_schema"] = r
		}
		raw, err := json.Marshal(d.doc)
		if err != nil {
			return fmt.Errorf("%s: %w", d.where, err)
		}
		switch d.kind {
		case DocCIType:
			var t CIType
			if err := strictUnmarshal(raw, &t); err != nil {
				return fmt.Errorf("%s: %w", d.where, err)
			}
			if err := t.Check(); err != nil {
				return fmt.Errorf("%s (%s): %w", d.where, t.Name, err)
			}
			p.CITypes = append(p.CITypes, t)
		case DocRelationshipType:
			var t RelationshipType
			if err := strictUnmarshal(raw, &t); err != nil {
				return fmt.Errorf("%s: %w", d.where, err)
			}
			if err := t.Check(); err != nil {
				return fmt.Errorf("%s (%s): %w", d.where, t.Name, err)
			}
			p.RelationshipTypes = append(p.RelationshipTypes, t)
		}
	}
	p.pending = nil
	return nil
}

// check rejects names defined twice. References from relationship types to
// CI types are checked by the server on apply, since the CI type may already
// exist there without being in this pack.
func (p *Pack) check() error {
	seen := map[string]bool{}
	for _, t := range p.CITypes {
		if seen["ci:"+t.Name] {
			return fmt.Errorf("ci_type %q defined twice", t.Name)
		}
		seen["ci:"+t.Name] = true
	}
	for _, t := range p.RelationshipTypes {
		if seen["rel:"+t.Name] {
			return fmt.Errorf("relationship_type %q defined twice", t.Name)
		}
		seen["rel:"+t.Name] = true
	}
	return nil
}

func strictUnmarshal(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// SameCIType reports whether two CI type definitions are equal, ignoring
// server-managed fields.
func SameCIType(a, b CIType) bool {
	a.Normalize()
	b.Normalize()
	return a.Name == b.Name && a.DisplayName == b.DisplayName && a.Description == b.Description &&
		slices.Equal(a.IdentityKeys, b.IdentityKeys) && JSONEqual(a.AttributeSchema, b.AttributeSchema)
}

// SameRelationshipType reports whether two relationship type definitions are
// equal, ignoring server-managed fields.
func SameRelationshipType(a, b RelationshipType) bool {
	a.Normalize()
	b.Normalize()
	return a.Name == b.Name && a.InverseName == b.InverseName && a.Description == b.Description &&
		slices.Equal(a.FromTypes, b.FromTypes) && slices.Equal(a.ToTypes, b.ToTypes) &&
		a.Cardinality == b.Cardinality && a.Layer == b.Layer && a.Impact == b.Impact &&
		JSONEqual(a.AttributeSchema, b.AttributeSchema) && reflect.DeepEqual(a.Rollups, b.Rollups) &&
		slices.Equal(a.DeclaredBy, b.DeclaredBy)
}

// Definition returns the comparable, server-field-free form of a CI type as
// indented JSON, for diffs.
func (t CIType) Definition() string {
	t.Normalize()
	return indent(struct {
		Name            string          `json:"name"`
		DisplayName     string          `json:"display_name"`
		Description     string          `json:"description"`
		IdentityKeys    []string        `json:"identity_keys"`
		AttributeSchema json.RawMessage `json:"attribute_schema"`
	}{t.Name, t.DisplayName, t.Description, t.IdentityKeys, t.AttributeSchema})
}

// Definition returns the comparable form of a relationship type, for diffs.
func (t RelationshipType) Definition() string {
	t.Normalize()
	type def struct {
		Name            string          `json:"name"`
		InverseName     string          `json:"inverse_name"`
		Description     string          `json:"description"`
		FromTypes       []string        `json:"from_types"`
		ToTypes         []string        `json:"to_types"`
		Cardinality     string          `json:"cardinality"`
		Layer           string          `json:"layer"`
		Impact          Impact          `json:"impact"`
		AttributeSchema json.RawMessage `json:"attribute_schema"`
		Rollups         []Rollup        `json:"rollups,omitempty"`
		DeclaredBy      []string        `json:"declared_by,omitempty"`
	}
	return indent(def{t.Name, t.InverseName, t.Description, t.FromTypes, t.ToTypes, t.Cardinality, t.Layer, t.Impact, t.AttributeSchema, t.Rollups, t.DeclaredBy})
}

func indent(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b) + "\n"
}

// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// DocConfigContext is the "kind" of a config context YAML document.
const DocConfigContext = "config_context"

// LoadPaths loads every *.yaml / *.yml file under each path (a file or a
// directory, walked recursively). Each YAML document must have
// "kind: config_context"; the rest is the definition in the API's shape:
//
//	kind: config_context
//	name: env-prod
//	scope_kind: environment
//	scope_value: prod
//	weight: 0
//
// An attribute scope also names the attribute:
//
//	scope_kind: attribute
//	scope_key: db_engine
//	scope_value: postgres
//	data:
//	  ntp_servers: [ntp1.example.local]
//
// An instance scope names its CI by type and name rather than by UUID, which
// only means something in one database (ngcdbctl resolves it):
//
//	scope_kind: instance
//	scope_ci: {type: vm, name: app01}
func LoadPaths(paths ...string) ([]Context, error) {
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

	var out []Context
	seen := map[string]string{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		cs, err := Parse(f, data)
		if err != nil {
			return nil, err
		}
		for _, c := range cs {
			if prev, dup := seen[c.Name]; dup {
				return nil, fmt.Errorf("%s: config context %q is also defined in %s", f, c.Name, prev)
			}
			seen[c.Name] = f
		}
		out = append(out, cs...)
	}
	return out, nil
}

// Parse loads config contexts from YAML bytes (documents separated by ---).
// Each one is checked with Context.Check.
func Parse(name string, data []byte) ([]Context, error) {
	var out []Context
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for i := 1; ; i++ {
		var doc map[string]any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		where := fmt.Sprintf("%s: document %d", name, i)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		if doc == nil {
			continue
		}
		if kind, _ := doc["kind"].(string); kind != DocConfigContext {
			return nil, fmt.Errorf("%s: kind must be %q, got %q", where, DocConfigContext, doc["kind"])
		}
		delete(doc, "kind")
		raw, err := json.Marshal(doc)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		var c Context
		jd := json.NewDecoder(bytes.NewReader(raw))
		jd.DisallowUnknownFields()
		if err := jd.Decode(&c); err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		if err := c.Check(); err != nil {
			return nil, fmt.Errorf("%s (%s): %w", where, c.Name, err)
		}
		out = append(out, c)
	}
}

// yamlDoc is a context as a YAML document, fields in a fixed order.
type yamlDoc struct {
	Kind        string `yaml:"kind"`
	Name        string `yaml:"name"`
	Description string `yaml:"description,omitempty"`
	ScopeKind   string `yaml:"scope_kind"`
	ScopeKey    string `yaml:"scope_key,omitempty"`
	ScopeValue  string `yaml:"scope_value,omitempty"`
	ScopeCI     *CIRef `yaml:"scope_ci,omitempty,flow"`
	Weight      int    `yaml:"weight,omitempty"`
	Data        any    `yaml:"data,omitempty"`
}

// MarshalYAML renders contexts as YAML documents separated by "---", in the
// shape Parse reads, so the output can be committed and applied again.
// Object keys in data come out sorted; server-managed fields are left out.
func MarshalYAML(cs []Context) ([]byte, error) {
	var buf bytes.Buffer
	for i, c := range cs {
		c.Normalize()
		var data any
		if err := json.Unmarshal(c.Data, &data); err != nil {
			return nil, fmt.Errorf("config context %s: %w", c.Name, err)
		}
		if m, ok := data.(map[string]any); ok && len(m) == 0 {
			data = nil
		}
		doc := yamlDoc{DocConfigContext, c.Name, c.Description, c.ScopeKind, c.ScopeKey, c.ScopeValue, c.ScopeCI, c.Weight, data}
		if i > 0 {
			buf.WriteString("---\n")
		}
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(doc); err != nil {
			return nil, fmt.Errorf("config context %s: %w", c.Name, err)
		}
		if err := enc.Close(); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

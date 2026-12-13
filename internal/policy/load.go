// SPDX-License-Identifier: AGPL-3.0-only

package policy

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

// DocPolicy is the "kind" of a policy YAML document.
const DocPolicy = "policy"

// LoadPaths loads every *.yaml / *.yml file under each path (a file or a
// directory, walked recursively). Each YAML document must have
// "kind: policy"; the rest is the definition in the API's shape:
//
//	kind: policy
//	name: backup-daily
//	description: VMs on a daily backup policy have a backup from the last 26 hours.
//	type: vm
//	selector: ["intended.backup_policy:eq:daily-30d"]
//	require: ["observed.last_backup_at:ge:now-26h"]
//
// "types: [vm, server]" covers several types, and "require_any" lists
// groups of alternatives, one of which must hold:
//
//	require_any:
//	  - ["pkg.falcon-sensor:exists", "pkg.CrowdStrike Windows Sensor:exists"]
func LoadPaths(paths ...string) ([]Policy, error) {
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

	var out []Policy
	seen := map[string]string{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		ps, err := Parse(f, data)
		if err != nil {
			return nil, err
		}
		for _, p := range ps {
			if prev, dup := seen[p.Name]; dup {
				return nil, fmt.Errorf("%s: policy %q is also defined in %s", f, p.Name, prev)
			}
			seen[p.Name] = f
		}
		out = append(out, ps...)
	}
	return out, nil
}

// Parse loads policies from YAML bytes (documents separated by ---). Each
// one is checked with Policy.Check.
func Parse(name string, data []byte) ([]Policy, error) {
	var out []Policy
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
		if kind, _ := doc["kind"].(string); kind != DocPolicy {
			return nil, fmt.Errorf("%s: kind must be %q, got %q", where, DocPolicy, doc["kind"])
		}
		delete(doc, "kind")
		raw, err := json.Marshal(doc)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		var p Policy
		jd := json.NewDecoder(bytes.NewReader(raw))
		jd.DisallowUnknownFields()
		if err := jd.Decode(&p); err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		if err := p.Check(); err != nil {
			return nil, fmt.Errorf("%s (%s): %w", where, p.Name, err)
		}
		out = append(out, p)
	}
}

// yamlDoc is a policy as a YAML document, fields in a fixed order.
type yamlDoc struct {
	Kind        string     `yaml:"kind"`
	Name        string     `yaml:"name"`
	Description string     `yaml:"description,omitempty"`
	Severity    string     `yaml:"severity,omitempty"`
	Type        string     `yaml:"type,omitempty"`
	Types       []string   `yaml:"types,omitempty,flow"`
	Statuses    []string   `yaml:"statuses,omitempty,flow"`
	Selector    []string   `yaml:"selector,omitempty"`
	Require     []string   `yaml:"require,omitempty"`
	RequireAny  []flowList `yaml:"require_any,omitempty"`
}

// flowList is a list written on one line ("- [a, b]"), so each require_any
// group reads as one requirement.
type flowList []string

func (l flowList) MarshalYAML() (any, error) {
	var n yaml.Node
	if err := n.Encode([]string(l)); err != nil {
		return nil, err
	}
	n.Style = yaml.FlowStyle
	return &n, nil
}

// MarshalYAML renders policies as YAML documents separated by "---", in the
// shape Parse reads, so the output can be committed and applied again.
func MarshalYAML(ps []Policy) ([]byte, error) {
	var buf bytes.Buffer
	for i, p := range ps {
		p.Normalize()
		if i > 0 {
			buf.WriteString("---\n")
		}
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		groups := make([]flowList, len(p.RequireAny))
		for i, g := range p.RequireAny {
			groups[i] = g
		}
		sev := p.Severity
		if sev == DefaultSeverity {
			sev = "" // the default goes unsaid, as in files written by hand
		}
		if err := enc.Encode(yamlDoc{DocPolicy, p.Name, p.Description, sev, p.Type, p.Types, p.Statuses, p.Selector, p.Require, groups}); err != nil {
			return nil, fmt.Errorf("policy %s: %w", p.Name, err)
		}
		if err := enc.Close(); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

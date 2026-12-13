// SPDX-License-Identifier: AGPL-3.0-only

// Package policy holds compliance policies: rules that are data,
// not code. A policy picks the CIs it covers (a CI type, statuses and
// selector filters) and lists what each of them must satisfy (require
// filters, and require_any groups of which one filter must hold). Filters
// use the attribute filter language of GET /api/cis, "[kind.]key:op[:value]",
// so a policy works for any CI type and attribute and a new one never needs
// a code change. The server evaluates policies when asked (internal/store);
// this package only defines, checks and loads them.
package policy

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// NamePattern is the shape of policy names (used in URLs and YAML).
var NamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,127}$`)

// Statuses a policy may cover. Retired CIs are never checked.
var Statuses = []string{"planned", "active", "stale"}

// DefaultStatuses is what a policy covers when it names no statuses.
var DefaultStatuses = []string{"active"}

// Severities rank how much a failure of a policy matters, most first: a
// server without antivirus is critical, a wrong vCPU count low.
var Severities = []string{"critical", "high", "medium", "low"}

// DefaultSeverity is a policy's severity when it names none.
const DefaultSeverity = "medium"

// SeverityRank orders severities, most severe first (0); an unknown one
// sorts last.
func SeverityRank(s string) int {
	if i := slices.Index(Severities, s); i >= 0 {
		return i
	}
	return len(Severities)
}

// Policy is one compliance rule.
type Policy struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Severity is one of Severities; empty means DefaultSeverity.
	Severity string `json:"severity"`
	// Type limits the policy to CIs of one type; empty means every type
	// (unless Types names several).
	Type string `json:"type,omitempty"`
	// Types limits the policy to CIs of several types ("every vm and
	// server"). Normalize keeps one form: a single type is in Type, two or
	// more are here, sorted, and Type is empty.
	Types []string `json:"types,omitempty"`
	// Statuses are the CI statuses checked; empty means DefaultStatuses.
	Statuses []string `json:"statuses,omitempty"`
	// Selector filters pick the CIs the policy covers (all must match).
	// Empty covers every CI of the type and statuses.
	Selector []string `json:"selector,omitempty"`
	// Require filters are what a covered CI must satisfy (all of them).
	// A comparison against a value the CI lacks fails, so a missing
	// attribute is non-compliant.
	Require []string `json:"require"`
	// RequireAny are groups of alternatives: a covered CI must satisfy at
	// least one filter of every group ("falcon-sensor or CrowdStrike Windows
	// Sensor installed"), as well as every Require filter. Normalize moves a
	// group of one filter into Require.
	RequireAny [][]string `json:"require_any,omitempty"`

	// Server-managed; ignored on input.
	CreatedAt time.Time `json:"created_at,omitzero"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// Normalize makes a definition read from YAML compare equal to the same one
// read back from the server: nil lists become empty, statuses and types are
// sorted, one type is in Type, and a require_any group of one filter is a
// require filter.
func (p *Policy) Normalize() {
	if p.Severity = strings.TrimSpace(p.Severity); p.Severity == "" {
		p.Severity = DefaultSeverity
	}
	p.Statuses = normList(p.Statuses)
	slices.Sort(p.Statuses)
	p.Statuses = slices.Compact(p.Statuses)
	types := normList(append(slices.Clone(p.Types), p.Type))
	slices.Sort(types)
	types = slices.Compact(types)
	p.Type, p.Types = "", []string{}
	if len(types) == 1 {
		p.Type = types[0]
	} else if len(types) > 1 {
		p.Types = types
	}
	p.Selector = normList(p.Selector)
	p.Require = normList(p.Require)
	groups := [][]string{}
	for _, g := range p.RequireAny {
		var uniq []string
		for _, f := range normList(g) {
			if !slices.Contains(uniq, f) {
				uniq = append(uniq, f)
			}
		}
		switch len(uniq) {
		case 0:
		case 1:
			if !slices.Contains(p.Require, uniq[0]) {
				p.Require = append(p.Require, uniq[0])
			}
		default:
			groups = append(groups, uniq)
		}
	}
	p.RequireAny = groups
}

// CoveredTypes returns the CI types the policy covers; empty means every
// type.
func (p Policy) CoveredTypes() []string {
	if p.Type != "" {
		return []string{p.Type}
	}
	return p.Types
}

// CoversType reports whether the policy covers CIs of type t.
func (p Policy) CoversType(t string) bool {
	ts := p.CoveredTypes()
	return len(ts) == 0 || slices.Contains(ts, t)
}

func normList(l []string) []string {
	out := []string{}
	for _, s := range l {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// CoveredStatuses returns the statuses the policy checks.
func (p Policy) CoveredStatuses() []string {
	if len(p.Statuses) == 0 {
		return DefaultStatuses
	}
	return p.Statuses
}

// Check validates the parts of a definition that need no database (the
// server also checks the filters against the CI types) and normalizes it.
// It returns every problem found as schema.Problems.
func (p *Policy) Check() error {
	p.Normalize()
	var probs schema.Problems
	if !NamePattern.MatchString(p.Name) {
		probs = append(probs, fmt.Sprintf("name %q must match %s", p.Name, NamePattern))
	}
	for _, t := range p.CoveredTypes() {
		if !schema.NamePattern.MatchString(t) {
			probs = append(probs, fmt.Sprintf("type %q must be a CI type name (matching %s)", t, schema.NamePattern))
		}
	}
	if !slices.Contains(Severities, p.Severity) {
		probs = append(probs, fmt.Sprintf("severity %q must be one of %v", p.Severity, Severities))
	}
	for _, st := range p.Statuses {
		if !slices.Contains(Statuses, st) {
			probs = append(probs, fmt.Sprintf("statuses: %q must be one of %v", st, Statuses))
		}
	}
	if len(p.Require) == 0 && len(p.RequireAny) == 0 {
		probs = append(probs, "require needs at least one filter: what a covered CI must satisfy")
	}
	if len(probs) > 0 {
		return probs
	}
	return nil
}

// Same reports whether two definitions are equal, ignoring server-managed
// fields (ID and timestamps).
func Same(a, b Policy) bool {
	a.Normalize()
	b.Normalize()
	return a.Name == b.Name && a.Description == b.Description && a.Severity == b.Severity && a.Type == b.Type &&
		slices.Equal(a.Types, b.Types) && slices.Equal(a.Statuses, b.Statuses) && slices.Equal(a.Selector, b.Selector) &&
		slices.Equal(a.Require, b.Require) && slices.EqualFunc(a.RequireAny, b.RequireAny, slices.Equal)
}

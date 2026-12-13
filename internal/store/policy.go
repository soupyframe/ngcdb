// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/soupyframe/ngcdb/internal/policy"
	"github.com/soupyframe/ngcdb/internal/schema"
)

const policyCols = `id, name, description, severity, ci_type, ci_types, statuses, selector, require, require_any, created_at, updated_at`

func scanPolicy(row pgx.Row) (policy.Policy, error) {
	var p policy.Policy
	err := row.Scan(&p.ID, &p.Name, &p.Description, &p.Severity, &p.Type, &p.Types, &p.Statuses, &p.Selector, &p.Require, &p.RequireAny,
		&p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	p.Normalize()
	return p, err
}

// ListPolicies returns every policy, by name.
func (s *Store) ListPolicies(ctx context.Context) ([]policy.Policy, error) {
	rows, err := s.db.Query(ctx, `SELECT `+policyCols+` FROM policy ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []policy.Policy{}
	for rows.Next() {
		p, err := scanPolicy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetPolicy returns one policy by name.
func (s *Store) GetPolicy(ctx context.Context, name string) (policy.Policy, error) {
	return scanPolicy(s.db.QueryRow(ctx, `SELECT `+policyCols+` FROM policy WHERE name = $1`, name))
}

func policyFields(p policy.Policy) []field {
	return []field{
		{"name", p.Name}, {"description", p.Description}, {"severity", p.Severity}, {"type", p.Type}, {"types", p.Types},
		{"statuses", p.Statuses}, {"selector", p.Selector}, {"require", p.Require}, {"require_any", p.RequireAny},
	}
}

// policyDiff is the change_log diff of a policy (nil: none). It leaves out
// the fields added later (types, require_any) while they are empty on both
// sides, so editing an older policy logs only what changed.
func policyDiff(old, new *policy.Policy) []FieldDiff {
	var of, nf []field
	if old != nil {
		of = policyFields(*old)
	}
	if new != nil {
		nf = policyFields(*new)
	}
	out := recordDiff(of, nf)
	return slices.DeleteFunc(out, func(d FieldDiff) bool {
		if d.Field != "types" && d.Field != "require_any" {
			return false
		}
		return emptyJSONList(d.Old) && emptyJSONList(d.New)
	})
}

// emptyJSONList reports whether raw is absent, null or [].
func emptyJSONList(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s == "" || s == "null" || s == "[]"
}

// policyIDsByName selects the ids every policy named $1 has had: a policy
// deleted and created again gets a new id, and the name is recorded on its
// create and delete rows (it never changes on update).
const policyIDsByName = `SELECT DISTINCT entity_id FROM change_log c
  WHERE c.entity = 'policy' AND c.op IN ('create', 'delete')
    AND EXISTS (SELECT 1 FROM jsonb_array_elements(c.diff) d
                 WHERE d->>'field' = 'name' AND coalesce(d->>'new', d->>'old') = $1)`

// PolicyHistory returns the change_log rows of the policy called name,
// newest first, across deletes and re-creations, so a policy's history
// stays whole after a restore. ErrNotFound if no policy ever had the name.
func (s *Store) PolicyHistory(ctx context.Context, name string, limit int) ([]Change, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	rows, err := s.db.Query(ctx,
		`SELECT id, at, actor, source, entity, entity_id, op, ci_ids, diff
		   FROM change_log WHERE entity = 'policy' AND entity_id IN (`+policyIDsByName+`)
		  ORDER BY id DESC LIMIT $2`, name, limit)
	if err != nil {
		return nil, err
	}
	out, err := scanChanges(rows)
	if err == nil && len(out) == 0 {
		return nil, fmt.Errorf("policy %q: %w", name, ErrNotFound)
	}
	return out, err
}

// DeletedPolicy is a policy that no longer exists, rebuilt from its last
// delete in change_log, so it can be restored.
type DeletedPolicy struct {
	Definition policy.Policy `json:"definition"`
	DeletedAt  time.Time     `json:"deleted_at"`
	Actor      string        `json:"actor"`
	Source     string        `json:"source"`
}

// DeletedPolicies lists every deleted policy whose name is free again, with
// its definition as it was when last deleted, by name.
func (s *Store) DeletedPolicies(ctx context.Context) ([]DeletedPolicy, error) {
	rows, err := s.db.Query(ctx,
		`SELECT DISTINCT ON (n.name) c.at, c.actor, c.source, c.diff
		   FROM change_log c,
		        LATERAL (SELECT d->>'old' AS name FROM jsonb_array_elements(c.diff) d WHERE d->>'field' = 'name') n
		  WHERE c.entity = 'policy' AND c.op = 'delete'
		    AND NOT EXISTS (SELECT 1 FROM policy p WHERE p.name = n.name)
		  ORDER BY n.name, c.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DeletedPolicy{}
	for rows.Next() {
		var d DeletedPolicy
		var raw []byte
		if err := rows.Scan(&d.DeletedAt, &d.Actor, &d.Source, &raw); err != nil {
			return nil, err
		}
		var diff []FieldDiff
		if err := json.Unmarshal(raw, &diff); err != nil {
			return nil, err
		}
		// The delete row holds every field's old value: rebuild the
		// definition from them, in the API's shape.
		def := map[string]json.RawMessage{}
		for _, f := range diff {
			def[f.Field] = f.Old
		}
		b, err := json.Marshal(def)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &d.Definition); err != nil {
			return nil, fmt.Errorf("deleted policy: %w", err)
		}
		d.Definition.Normalize()
		out = append(out, d)
	}
	return out, rows.Err()
}

// PutPolicy creates def, or updates the policy of the same name in place. An
// identical definition is a no-op. The filters are checked against the CI
// types, so a typo in a key or an enum value fails at once instead of
// silently covering (or passing) nothing.
func (s *Store) PutPolicy(ctx context.Context, a Actor, def policy.Policy) (policy.Policy, string, error) {
	if err := def.Check(); err != nil {
		return def, "", err
	}
	var out policy.Policy
	result := Unchanged
	err := s.InTx(ctx, func(tx *Store) error {
		if err := tx.checkPolicyFilters(ctx, def); err != nil {
			return err
		}
		cur, err := scanPolicy(tx.db.QueryRow(ctx, `SELECT `+policyCols+` FROM policy WHERE name = $1 FOR UPDATE`, def.Name))
		switch {
		case errors.Is(err, ErrNotFound):
			out, err = scanPolicy(tx.db.QueryRow(ctx,
				`INSERT INTO policy (name, description, ci_type, statuses, selector, require, severity, ci_types, require_any)
				 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING `+policyCols,
				def.Name, def.Description, def.Type, def.Statuses, def.Selector, def.Require, def.Severity, def.Types, def.RequireAny))
			if err != nil {
				return mapPgError(err)
			}
			result = Created
			return tx.logChange(ctx, a, EntityPolicy, out.ID, OpCreate, nil, policyDiff(nil, &out))
		case err != nil:
			return err
		case policy.Same(cur, def):
			out = cur
			return nil
		}
		out, err = scanPolicy(tx.db.QueryRow(ctx,
			`UPDATE policy SET description = $2, ci_type = $3, statuses = $4, selector = $5, require = $6, severity = $7,
			        ci_types = $8, require_any = $9, updated_at = now()
			  WHERE name = $1 RETURNING `+policyCols,
			def.Name, def.Description, def.Type, def.Statuses, def.Selector, def.Require, def.Severity, def.Types, def.RequireAny))
		if err != nil {
			return mapPgError(err)
		}
		result = Updated
		return tx.logChange(ctx, a, EntityPolicy, out.ID, OpUpdate, nil, policyDiff(&cur, &out))
	})
	return out, result, err
}

// DeletePolicy removes a policy. Policies are configuration, not CIs: the
// row goes, and its full last definition stays in change_log.
func (s *Store) DeletePolicy(ctx context.Context, a Actor, name string) error {
	return s.InTx(ctx, func(tx *Store) error {
		cur, err := scanPolicy(tx.db.QueryRow(ctx, `DELETE FROM policy WHERE name = $1 RETURNING `+policyCols, name))
		if err != nil {
			return err
		}
		return tx.logChange(ctx, a, EntityPolicy, cur.ID, OpDelete, nil, policyDiff(&cur, nil))
	})
}

// checkPolicyFilters parses every filter and checks it against the schemas
// of the CI types the policy can cover (its types, or all of them): some
// such type must have the attribute, an eq, ne or contains value must be
// allowed by that attribute's enum if it has one, and a relative time
// ("now-26h") must parse.
func (s *Store) checkPolicyFilters(ctx context.Context, p policy.Policy) error {
	var types []schema.CIType
	covered := p.CoveredTypes()
	if len(covered) > 0 {
		var missing schema.Problems
		for _, name := range covered {
			t, err := s.GetCIType(ctx, name)
			if errors.Is(err, ErrNotFound) {
				missing = append(missing, fmt.Sprintf("type: no CI type %q", name))
				continue
			}
			if err != nil {
				return err
			}
			types = append(types, t)
		}
		if len(missing) > 0 {
			return missing
		}
	} else {
		var err error
		if types, err = s.ListCITypes(ctx); err != nil {
			return err
		}
	}
	where := "on any CI type"
	switch len(covered) {
	case 0:
	case 1:
		where = "on type " + covered[0]
	default:
		where = "on types " + strings.Join(covered, ", ")
	}
	anyOf := slices.Concat(p.RequireAny...)
	var rels []schema.RelationshipType
	if slices.ContainsFunc(slices.Concat(p.Selector, p.Require, anyOf), func(raw string) bool {
		f, err := ParseAttrFilter(raw)
		return err == nil && f.Rel
	}) {
		var err error
		if rels, err = s.ListRelationshipTypes(ctx); err != nil {
			return err
		}
	}
	var probs schema.Problems
	check := func(field string, list []string) {
		for _, raw := range list {
			f, err := ParseAttrFilter(raw)
			if err != nil {
				probs = append(probs, fmt.Sprintf("%s: %v", field, err))
				continue
			}
			if f.Pkg || f.Seen {
				continue // any CI type may have packages, and any source report it
			}
			if f.Rel {
				if !relNameFits(rels, types, f.Key) {
					probs = append(probs, fmt.Sprintf("%s: %q: no relationship type or inverse name %q %s", field, raw, f.Key, where))
				}
				continue
			}
			declared := false
			var allowed []string
			anyValue := false
			for _, t := range types {
				a := schema.AllowedValues(t.AttributeSchema, f.Key)
				if !a.Declared {
					continue
				}
				declared = true
				if a.Values == nil {
					anyValue = true
				}
				allowed = append(allowed, a.Values...)
			}
			switch {
			case !declared:
				probs = append(probs, fmt.Sprintf("%s: %q: no attribute %q %s", field, raw, f.Key, where))
			case (f.Op == OpEq || f.Op == OpNe || f.Op == OpContains) && !anyValue && !slices.Contains(allowed, f.Value):
				slices.Sort(allowed)
				probs = append(probs, fmt.Sprintf("%s: %q: %q is not an allowed value of %s (allowed: %s)",
					field, raw, f.Value, f.Key, strings.Join(slices.Compact(allowed), ", ")))
			case strings.HasPrefix(f.Value, "now") && (f.Op == OpLt || f.Op == OpLe || f.Op == OpGt || f.Op == OpGe):
				if _, ok := parseTimeArg(f.Value, time.Now()); !ok {
					probs = append(probs, fmt.Sprintf("%s: %q: %q is not a time (now, now+30d, now-12h)", field, raw, f.Value))
				}
			}
		}
	}
	check("selector", p.Selector)
	check("require", p.Require)
	check("require_any", anyOf)
	if len(probs) > 0 {
		return probs
	}
	return nil
}

// relNameFits reports whether name is a relationship type some of types
// may have outgoing edges of, or the inverse name of one they may have
// incoming edges of (no end types means any type).
func relNameFits(rels []schema.RelationshipType, types []schema.CIType, name string) bool {
	fits := func(ends []string) bool {
		return len(ends) == 0 || slices.ContainsFunc(types, func(t schema.CIType) bool { return slices.Contains(ends, t.Name) })
	}
	return slices.ContainsFunc(rels, func(rt schema.RelationshipType) bool {
		return (rt.Name == name && fits(rt.FromTypes)) || (rt.InverseName == name && fits(rt.ToTypes))
	})
}

// FailedRequirement is one require filter a CI does not satisfy, with the
// value it was compared with (null when the CI has none). For a require_any
// group none of whose filters holds, Require is the group's filters joined
// by " or ", Value is null and AnyOf lists each filter with its value.
type FailedRequirement struct {
	Require string              `json:"require"`
	Value   json.RawMessage     `json:"value"`
	AnyOf   []FailedRequirement `json:"any_of,omitempty"`
}

// PolicyFailure is a CI that a policy covers and that fails it.
type PolicyFailure struct {
	CI     Link                `json:"ci"`
	Failed []FailedRequirement `json:"failed"`
}

// PolicyResult is one policy evaluated over every CI it covers.
type PolicyResult struct {
	Policy      string          `json:"policy"`
	Description string          `json:"description,omitempty"`
	Severity    string          `json:"severity"`
	Type        string          `json:"type,omitempty"`
	Types       []string        `json:"types,omitempty"`
	Checked     int             `json:"checked"`
	Passed      int             `json:"passed"`
	Failed      int             `json:"failed"`
	Failures    []PolicyFailure `json:"failures"`
}

// CICompliance is one policy evaluated for one CI it covers.
type CICompliance struct {
	Policy      string              `json:"policy"`
	Description string              `json:"description,omitempty"`
	Severity    string              `json:"severity"`
	Compliant   bool                `json:"compliant"`
	Failed      []FailedRequirement `json:"failed"`
}

// compiledPolicy is a policy with its filters parsed.
type compiledPolicy struct {
	policy.Policy
	selector CIQuery
	require  []AttrFilter
	anyOf    [][]AttrFilter
}

func compilePolicy(p policy.Policy, now time.Time) (compiledPolicy, error) {
	cp := compiledPolicy{Policy: p, selector: CIQuery{Now: now}}
	for _, raw := range p.Selector {
		f, err := ParseAttrFilter(raw)
		if err != nil {
			return cp, fmt.Errorf("policy %s: selector: %w", p.Name, err)
		}
		cp.selector.Attrs = append(cp.selector.Attrs, f)
	}
	for _, raw := range p.Require {
		f, err := ParseAttrFilter(raw)
		if err != nil {
			return cp, fmt.Errorf("policy %s: require: %w", p.Name, err)
		}
		cp.require = append(cp.require, f)
	}
	for _, group := range p.RequireAny {
		var fs []AttrFilter
		for _, raw := range group {
			f, err := ParseAttrFilter(raw)
			if err != nil {
				return cp, fmt.Errorf("policy %s: require_any: %w", p.Name, err)
			}
			fs = append(fs, f)
		}
		cp.anyOf = append(cp.anyOf, fs)
	}
	return cp, nil
}

// checks returns every filter a covered CI is checked against.
func (cp *compiledPolicy) checks() []AttrFilter {
	return slices.Concat(cp.require, slices.Concat(cp.anyOf...))
}

// hasRel reports whether any of the policy's filters is on relationships.
func (cp *compiledPolicy) hasRel() bool {
	return HasRel(cp.selector.Attrs) || HasRel(cp.checks())
}

// hasPkg reports whether any of the policy's filters is on packages.
func (cp *compiledPolicy) hasPkg() bool {
	return HasPkg(cp.selector.Attrs) || HasPkg(cp.checks())
}

// hasSeen reports whether any of the policy's filters is on ingest sources.
func (cp *compiledPolicy) hasSeen() bool {
	return HasSeen(cp.selector.Attrs) || HasSeen(cp.checks())
}

// covers reports whether the policy applies to c.
func (cp *compiledPolicy) covers(c *CI) bool {
	return cp.CoversType(c.Type) && slices.Contains(cp.CoveredStatuses(), c.Status) && cp.selector.Match(c)
}

// failures lists the require filters c does not satisfy.
func (cp *compiledPolicy) failures(c *CI) []FailedRequirement {
	out := []FailedRequirement{}
	failed := func(raw string, f AttrFilter) FailedRequirement {
		value := json.RawMessage(`null`)
		if v, ok := filterValue(c, f); ok {
			value = mustJSON(v)
		}
		return FailedRequirement{Require: raw, Value: value}
	}
	for i, f := range cp.require {
		if !f.match(c, cp.selector.Now) {
			out = append(out, failed(cp.Require[i], f))
		}
	}
	for i, group := range cp.anyOf {
		if slices.ContainsFunc(group, func(f AttrFilter) bool { return f.match(c, cp.selector.Now) }) {
			continue
		}
		g := FailedRequirement{Require: strings.Join(cp.RequireAny[i], " or "), Value: json.RawMessage(`null`)}
		for j, f := range group {
			g.AnyOf = append(g.AnyOf, failed(cp.RequireAny[i][j], f))
		}
		out = append(out, g)
	}
	return out
}

// Compliance evaluates policies (every one, or the named ones) over the CIs
// they cover, read in one consistent snapshot. now resolves relative times
// in the filters (zero means time.Now()).
func (s *Store) Compliance(ctx context.Context, names []string, now time.Time) ([]PolicyResult, error) {
	if now.IsZero() {
		now = time.Now()
	}
	var out []PolicyResult
	read := func(tx *Store) error {
		all, err := tx.ListPolicies(ctx)
		if err != nil {
			return err
		}
		for _, n := range names {
			if !slices.ContainsFunc(all, func(p policy.Policy) bool { return p.Name == n }) {
				return fmt.Errorf("policy %q: %w", n, ErrNotFound)
			}
		}
		var ps []policy.Policy
		for _, p := range all {
			if len(names) == 0 || slices.Contains(names, p.Name) {
				ps = append(ps, p)
			}
		}
		out, err = tx.evaluatePolicies(ctx, ps, now)
		return err
	}
	return out, s.readSnapshot(ctx, read)
}

// PreviewPolicy checks def as PutPolicy would and evaluates it over the CIs
// it would cover, without storing it: what the policy would find if it were
// saved now. The name is optional ("preview" if empty).
func (s *Store) PreviewPolicy(ctx context.Context, def policy.Policy, now time.Time) (PolicyResult, error) {
	if def.Name == "" {
		def.Name = "preview"
	}
	if err := def.Check(); err != nil {
		return PolicyResult{}, err
	}
	if now.IsZero() {
		now = time.Now()
	}
	var out PolicyResult
	err := s.readSnapshot(ctx, func(tx *Store) error {
		if err := tx.checkPolicyFilters(ctx, def); err != nil {
			return err
		}
		res, err := tx.evaluatePolicies(ctx, []policy.Policy{def}, now)
		if err == nil {
			out = res[0]
		}
		return err
	})
	return out, err
}

// evaluatePolicies evaluates ps over the CIs they cover, one result per
// policy in the same order.
func (s *Store) evaluatePolicies(ctx context.Context, defs []policy.Policy, now time.Time) ([]PolicyResult, error) {
	var ps []compiledPolicy
	types, everyType := []string{}, false
	for _, p := range defs {
		cp, err := compilePolicy(p, now)
		if err != nil {
			return nil, err
		}
		ps = append(ps, cp)
		covered := p.CoveredTypes()
		if len(covered) == 0 {
			everyType = true
		}
		for _, t := range covered {
			if !slices.Contains(types, t) {
				types = append(types, t)
			}
		}
	}
	out := make([]PolicyResult, len(ps))
	for i, cp := range ps {
		out[i] = PolicyResult{Policy: cp.Name, Description: cp.Description, Severity: cp.Severity, Type: cp.Type, Types: cp.Types, Failures: []PolicyFailure{}}
	}
	if len(ps) == 0 {
		return out, nil
	}
	if everyType {
		types = nil
	}
	cis, err := s.complianceCIs(ctx, types)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(ps, func(cp compiledPolicy) bool { return cp.hasRel() }) {
		if err := s.LoadLinks(ctx, cis); err != nil {
			return nil, err
		}
	}
	if slices.ContainsFunc(ps, func(cp compiledPolicy) bool { return cp.hasPkg() }) {
		if err := s.LoadPackageVersions(ctx, cis); err != nil {
			return nil, err
		}
	}
	if slices.ContainsFunc(ps, func(cp compiledPolicy) bool { return cp.hasSeen() }) {
		if err := s.LoadSeen(ctx, cis); err != nil {
			return nil, err
		}
	}
	for i := range cis {
		c := &cis[i]
		for j := range ps {
			if !ps[j].covers(c) {
				continue
			}
			r := &out[j]
			r.Checked++
			if failed := ps[j].failures(c); len(failed) > 0 {
				r.Failed++
				r.Failures = append(r.Failures, PolicyFailure{
					CI: Link{ID: c.ID, Type: c.Type, Name: c.Name, Status: c.Status}, Failed: failed})
			} else {
				r.Passed++
			}
		}
	}
	return out, nil
}

// complianceCIs loads every CI a policy can cover (any status but retired)
// of the given types (nil: all), by type then name, with attributes.
func (s *Store) complianceCIs(ctx context.Context, types []string) ([]CI, error) {
	rows, err := s.db.Query(ctx,
		`SELECT `+ciCols+` FROM ci
		  WHERE status = ANY ($1) AND (cardinality($2::text[]) = 0 OR type = ANY ($2))
		  ORDER BY type, name, id`, policy.Statuses, nonNil(types))
	if err != nil {
		return nil, err
	}
	cis := []CI{}
	for rows.Next() {
		c, err := scanCIRow(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		cis = append(cis, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return cis, s.loadAttributes(ctx, cis)
}

// CICompliance evaluates every policy that covers one CI.
func (s *Store) CICompliance(ctx context.Context, ciID string, now time.Time) ([]CICompliance, error) {
	if now.IsZero() {
		now = time.Now()
	}
	c, err := s.GetCI(ctx, ciID)
	if err != nil {
		return nil, err
	}
	ps, err := s.ListPolicies(ctx)
	if err != nil {
		return nil, err
	}
	out := []CICompliance{}
	linked := false
	for _, p := range ps {
		cp, err := compilePolicy(p, now)
		if err != nil {
			return nil, err
		}
		if cp.hasRel() && !linked {
			cs := []CI{c}
			if err := s.LoadLinks(ctx, cs); err != nil {
				return nil, err
			}
			c, linked = cs[0], true
		}
		if cp.hasPkg() && c.Packages == nil {
			cs := []CI{c}
			if err := s.LoadPackageVersions(ctx, cs); err != nil {
				return nil, err
			}
			c = cs[0]
		}
		if cp.hasSeen() && c.Seen == nil {
			cs := []CI{c}
			if err := s.LoadSeen(ctx, cs); err != nil {
				return nil, err
			}
			c = cs[0]
		}
		if !cp.covers(&c) {
			continue
		}
		failed := cp.failures(&c)
		out = append(out, CICompliance{Policy: p.Name, Description: p.Description, Severity: p.Severity, Compliant: len(failed) == 0, Failed: failed})
	}
	// Most severe first; ListPolicies gave them by name within a severity.
	slices.SortStableFunc(out, func(a, b CICompliance) int {
		return policy.SeverityRank(a.Severity) - policy.SeverityRank(b.Severity)
	})
	return out, nil
}

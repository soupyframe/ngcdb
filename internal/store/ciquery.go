// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/soupyframe/ngcdb/internal/pkgver"
	"github.com/soupyframe/ngcdb/internal/schema"
)

// FilterOp is the comparison in an AttrFilter.
type FilterOp string

// Filter operators. Comparisons (eq … contains) never match a CI that has no
// value for the key.
const (
	OpEq       FilterOp = "eq"
	OpNe       FilterOp = "ne"
	OpLt       FilterOp = "lt"
	OpLe       FilterOp = "le"
	OpGt       FilterOp = "gt"
	OpGe       FilterOp = "ge"
	OpContains FilterOp = "contains" // array has an element equal to the value, or string has the substring
	OpExists   FilterOp = "exists"   // a value is present (the filter value is ignored)
	OpMissing  FilterOp = "missing"  // no value is present (the filter value is ignored)
)

var filterOps = []FilterOp{OpEq, OpNe, OpLt, OpLe, OpGt, OpGe, OpContains, OpExists, OpMissing}

// AttrFilter is one predicate on a CI attribute's effective value. It is
// generic: nothing here knows about any CI type. Values are compared by their
// JSON type: numbers numerically, strings that both parse as RFC 3339 times
// (or dates) chronologically, other strings lexically, booleans by equality.
// A string property the CI's type marks x-ngcdb-compare: version compares
// as a package version (internal/pkgver) instead, so
// "observed.firmware_version:ge:7.10" holds for 7.10 and 7.12, not 7.9.
type AttrFilter struct {
	Key string
	// Kind selects the intended or observed value. Empty means the best known
	// value: the observed one if present, else the intended one.
	Kind  schema.Kind
	Op    FilterOp
	Value string
	// Rel makes Key a relationship name instead of an attribute: a
	// relationship type for outgoing edges, its inverse name for incoming
	// ones ("rel.runs_on", "rel.fronted_by"). The value compared is the
	// number of linked CIs (retired ones left out); Kind, when set, counts
	// only links with an edge of that kind. exists means at least one,
	// missing none, contains a linked CI with that name (ignoring case),
	// and eq … ge compare the count with a whole number.
	Rel bool
	// Pkg makes Key a package name instead ("pkg.openssl"), matched ignoring
	// case against the CI's packages from every source. exists and missing
	// test for the package; eq means some installed version equals the
	// value, contains that some version contains it, ne that none equals
	// it; lt … ge must hold for every installed version (an old copy left
	// beside a new one fails ge). Versions compare as package versions
	// (internal/pkgver). Kind does not apply.
	Pkg bool
	// Seen makes Key an ingest source instead ("seen.agent"): the value
	// compared is when that source last reported the CI, in any scope
	// (ingest_presence.last_seen). exists means it ever has, missing never;
	// lt … ge compare that time with a time value ("seen.agent:ge:now-24h"
	// is seen by the agent in the last day). eq, ne and contains are not
	// allowed. Kind does not apply.
	Seen bool
}

// HasRel reports whether any of the filters is on relationships, so the
// CIs they are matched against need their links loaded.
func HasRel(fs []AttrFilter) bool {
	return slices.ContainsFunc(fs, func(f AttrFilter) bool { return f.Rel })
}

// HasPkg reports whether any of the filters is on packages, so the CIs
// they are matched against need their package versions loaded.
func HasPkg(fs []AttrFilter) bool {
	return slices.ContainsFunc(fs, func(f AttrFilter) bool { return f.Pkg })
}

// HasSeen reports whether any of the filters is on ingest sources, so
// the CIs they are matched against need their sightings loaded.
func HasSeen(fs []AttrFilter) bool {
	return slices.ContainsFunc(fs, func(f AttrFilter) bool { return f.Seen })
}

// SortKey orders query results by one attribute's effective value. CIs
// without a value sort last in either direction.
type SortKey struct {
	Key  string
	Kind schema.Kind // as in AttrFilter
	Desc bool
}

// CIQuery extends CIFilter with attribute predicates, a drift flag and a
// sort. Predicates combine with AND, or with OR when MatchAny is set; the
// CIFilter fields always apply (AND).
type CIQuery struct {
	CIFilter
	Attrs []AttrFilter
	// Drift, when set, keeps only CIs that have (true) or lack (false) drift.
	Drift    *bool
	MatchAny bool
	Sort     *SortKey
	// Now resolves relative times such as "now+30d" in filter values.
	// Zero means time.Now().
	Now time.Time
}

// attrRef matches "[intended.|observed.]key".
var attrRef = regexp.MustCompile(`^(?:(intended|observed)\.)?([a-z][a-z0-9_]{0,62})$`)

// relRef matches "[intended.|observed.]rel.name".
var relRef = regexp.MustCompile(`^(?:(intended|observed)\.)?rel\.([a-z][a-z0-9_]{0,62})$`)

// pkgRef matches "pkg.<package name>": any name without a colon, since
// package names have spaces, dots and capitals ("Example Order Server …").
var pkgRef = regexp.MustCompile(`^pkg\.([^:]+)$`)

// seenRef matches "seen.<source>", a source name as ingest takes it
// (schema.SourcePattern).
var seenRef = regexp.MustCompile(`^seen\.([a-z0-9][a-z0-9_.-]{0,62})$`)

func parseAttrRef(s string) (schema.Kind, string, error) {
	m := attrRef.FindStringSubmatch(s)
	if m == nil {
		return "", "", fmt.Errorf("%q is not an attribute reference ([intended.|observed.]key)", s)
	}
	return schema.Kind(m[1]), m[2], nil
}

// ParseAttrFilter parses "[kind.]key:op[:value]", for example
// "observed.last_seen:lt:now-1d" or "intended.role:eq:web", or
// "[kind.]rel.name:op[:value]" for a relationship ("rel.runs_on:exists",
// "rel.has_member:ge:2"). The value is everything after the second colon,
// so it may itself contain colons.
func ParseAttrFilter(s string) (AttrFilter, error) {
	parts := strings.SplitN(s, ":", 3)
	if len(parts) < 2 {
		return AttrFilter{}, fmt.Errorf("filter %q must look like [kind.]key:op[:value]", s)
	}
	var f AttrFilter
	if m := relRef.FindStringSubmatch(parts[0]); m != nil {
		f = AttrFilter{Key: m[2], Kind: schema.Kind(m[1]), Rel: true}
	} else if m := pkgRef.FindStringSubmatch(parts[0]); m != nil {
		f = AttrFilter{Key: strings.TrimSpace(m[1]), Pkg: true}
	} else if m := seenRef.FindStringSubmatch(parts[0]); m != nil {
		f = AttrFilter{Key: m[1], Seen: true}
	} else {
		kind, key, err := parseAttrRef(parts[0])
		if err != nil {
			return AttrFilter{}, fmt.Errorf("filter %q: %w (or [kind.]rel.relationship, pkg.package, or seen.source)", s, err)
		}
		f = AttrFilter{Key: key, Kind: kind}
	}
	f.Op = FilterOp(parts[1])
	if !slices.Contains(filterOps, f.Op) {
		return AttrFilter{}, fmt.Errorf("filter %q: op must be one of %v", s, filterOps)
	}
	if len(parts) == 3 {
		f.Value = parts[2]
	} else if f.Op != OpExists && f.Op != OpMissing {
		return AttrFilter{}, fmt.Errorf("filter %q: op %s needs a value", s, f.Op)
	}
	if f.Pkg && f.Op != OpExists && f.Op != OpMissing && strings.TrimSpace(f.Value) == "" {
		return AttrFilter{}, fmt.Errorf("filter %q: a package version comparison needs a version", s)
	}
	if f.Seen {
		switch f.Op {
		case OpEq, OpNe, OpContains:
			return AttrFilter{}, fmt.Errorf("filter %q: seen.source takes exists, missing, lt, le, gt or ge", s)
		case OpLt, OpLe, OpGt, OpGe:
			if _, ok := parseTimeArg(f.Value, time.Now()); !ok {
				return AttrFilter{}, fmt.Errorf("filter %q: %q is not a time (now-24h, 2026-11-01, an RFC 3339 time)", s, f.Value)
			}
		}
	}
	if f.Rel && f.Op != OpExists && f.Op != OpMissing && f.Op != OpContains {
		if n, err := strconv.Atoi(f.Value); err != nil || n < 0 {
			return AttrFilter{}, fmt.Errorf("filter %q: a relationship count compares with a whole number", s)
		}
	}
	return f, nil
}

// relLinks returns the CIs c is linked to by the relationship name, only
// those with an edge of kind if one is given. c's links must be loaded.
func relLinks(c *CI, kind schema.Kind, name string) []Link {
	var out []Link
	for _, l := range c.Relationships[name] {
		switch {
		case kind == schema.Intended && l.Intended == nil,
			kind == schema.Observed && l.Observed == nil:
			continue
		}
		out = append(out, l)
	}
	return out
}

func (f AttrFilter) matchRel(c *CI) bool {
	links := relLinks(c, f.Kind, f.Key)
	n := len(links)
	switch f.Op {
	case OpExists:
		return n > 0
	case OpMissing:
		return n == 0
	case OpContains:
		return slices.ContainsFunc(links, func(l Link) bool { return strings.EqualFold(l.Name, f.Value) })
	}
	want, _ := strconv.Atoi(f.Value)
	r := cmp.Compare(n, want)
	switch f.Op {
	case OpEq:
		return r == 0
	case OpNe:
		return r != 0
	case OpLt:
		return r < 0
	case OpLe:
		return r <= 0
	case OpGt:
		return r > 0
	case OpGe:
		return r >= 0
	}
	return false
}

// pkgVersions returns the versions of the named package c has (any
// source, ignoring case), sorted. c's packages must be loaded.
func pkgVersions(c *CI, name string) []string {
	return c.Packages[strings.ToLower(name)]
}

func (f AttrFilter) matchPkg(c *CI) bool {
	vs := pkgVersions(c, f.Key)
	switch f.Op {
	case OpExists:
		return len(vs) > 0
	case OpMissing:
		return len(vs) == 0
	}
	if len(vs) == 0 {
		return false
	}
	switch f.Op {
	case OpEq:
		return slices.ContainsFunc(vs, func(v string) bool { return pkgver.Compare(v, f.Value) == 0 })
	case OpNe:
		return !slices.ContainsFunc(vs, func(v string) bool { return pkgver.Compare(v, f.Value) == 0 })
	case OpContains:
		return slices.ContainsFunc(vs, func(v string) bool { return strings.Contains(v, f.Value) })
	}
	return !slices.ContainsFunc(vs, func(v string) bool {
		r := pkgver.Compare(v, f.Value)
		switch f.Op {
		case OpLt:
			return r >= 0
		case OpLe:
			return r > 0
		case OpGt:
			return r <= 0
		case OpGe:
			return r < 0
		}
		return true
	})
}

func (f AttrFilter) matchSeen(c *CI, now time.Time) bool {
	t, ok := c.Seen[f.Key]
	switch f.Op {
	case OpExists:
		return ok
	case OpMissing:
		return !ok
	}
	if !ok {
		return false
	}
	want, ok := parseTimeArg(f.Value, now)
	if !ok {
		return false
	}
	r := t.Compare(want)
	switch f.Op {
	case OpLt:
		return r < 0
	case OpLe:
		return r <= 0
	case OpGt:
		return r > 0
	case OpGe:
		return r >= 0
	}
	return false
}

// filterValue is the value a filter compared, for reports: the attribute's
// value, for a relationship the names of the linked CIs, for a package its
// installed versions, for a source when it last reported the CI.
func filterValue(c *CI, f AttrFilter) (any, bool) {
	if f.Seen {
		t, ok := c.Seen[f.Key]
		if !ok {
			return nil, false
		}
		return t.UTC().Format(time.RFC3339), true
	}
	if f.Pkg {
		return append([]string{}, pkgVersions(c, f.Key)...), true
	}
	if !f.Rel {
		return attrValue(c, f.Kind, f.Key)
	}
	names := []string{}
	for _, l := range relLinks(c, f.Kind, f.Key) {
		names = append(names, l.Name)
	}
	return names, true
}

// ParseSortKey parses "[-][kind.]key"; a leading "-" sorts descending.
func ParseSortKey(s string) (SortKey, error) {
	rest, desc := strings.CutPrefix(s, "-")
	kind, key, err := parseAttrRef(rest)
	if err != nil {
		return SortKey{}, fmt.Errorf("sort: %w", err)
	}
	return SortKey{Key: key, Kind: kind, Desc: desc}, nil
}

// attrValue returns the effective value of key: of the given kind, or, with
// no kind, the observed value if present, else the intended one.
func attrValue(c *CI, kind schema.Kind, key string) (any, bool) {
	st := c.Attributes[key]
	if st == nil {
		return nil, false
	}
	var av *AttributeValue
	switch kind {
	case schema.Intended:
		av = st.Intended
	case schema.Observed:
		av = st.Observed
	default:
		av = st.Observed
		if av == nil {
			av = st.Intended
		}
	}
	if av == nil {
		return nil, false
	}
	var v any
	if json.Unmarshal(av.Value, &v) != nil {
		return nil, false
	}
	return v, true
}

// Match reports whether c satisfies the query's predicates (not CIFilter,
// which ListCIs applies in SQL).
func (q *CIQuery) Match(c *CI) bool {
	now := q.Now
	if now.IsZero() {
		now = time.Now()
	}
	n := 0
	for _, f := range q.Attrs {
		ok := f.match(c, now)
		if ok && q.MatchAny {
			return true
		}
		if !ok && !q.MatchAny {
			return false
		}
		n++
	}
	if q.Drift != nil {
		ok := (len(c.Drift) > 0) == *q.Drift
		if ok && q.MatchAny {
			return true
		}
		if !ok && !q.MatchAny {
			return false
		}
		n++
	}
	// AND: every predicate held. OR: none held, so match only if there were none.
	return !q.MatchAny || n == 0
}

func (f AttrFilter) match(c *CI, now time.Time) bool {
	if f.Rel {
		return f.matchRel(c)
	}
	if f.Pkg {
		return f.matchPkg(c)
	}
	if f.Seen {
		return f.matchSeen(c, now)
	}
	v, ok := attrValue(c, f.Kind, f.Key)
	switch f.Op {
	case OpExists:
		return ok
	case OpMissing:
		return !ok
	}
	if !ok {
		return false
	}
	if f.Op == OpContains {
		switch x := v.(type) {
		case []any:
			return slices.ContainsFunc(x, func(e any) bool {
				r, ok := compareArg(e, f.Value, now)
				return ok && r == 0
			})
		case string:
			return strings.Contains(x, f.Value)
		}
		return false
	}
	var r int
	switch v.(type) {
	case []any, map[string]any:
		// Structured values only support (in)equality with a JSON literal.
		var want any
		if json.Unmarshal([]byte(f.Value), &want) != nil {
			return false
		}
		if schema.JSONEqual(mustJSON(v), mustJSON(want)) {
			r = 0
		} else {
			r = 1
		}
		if f.Op != OpEq && f.Op != OpNe {
			return false
		}
	case string:
		if c.isVersion(f.Key) {
			r = pkgver.Compare(v.(string), f.Value)
			break
		}
		if r, ok = compareArg(v, f.Value, now); !ok {
			return false
		}
	default:
		if r, ok = compareArg(v, f.Value, now); !ok {
			return false
		}
	}
	switch f.Op {
	case OpEq:
		return r == 0
	case OpNe:
		return r != 0
	case OpLt:
		return r < 0
	case OpLe:
		return r <= 0
	case OpGt:
		return r > 0
	case OpGe:
		return r >= 0
	}
	return false
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// compareArg compares a decoded JSON scalar with a filter value given as
// text. ok is false when the two can't be compared (for example a number
// against "abc").
func compareArg(v any, arg string, now time.Time) (int, bool) {
	switch x := v.(type) {
	case float64:
		a, err := strconv.ParseFloat(arg, 64)
		if err != nil {
			return 0, false
		}
		return cmp.Compare(x, a), true
	case bool:
		a, err := strconv.ParseBool(arg)
		if err != nil {
			return 0, false
		}
		if x == a {
			return 0, true
		}
		return 1, true
	case string:
		if tv, ok := parseTime(x); ok {
			if ta, ok := parseTimeArg(arg, now); ok {
				return tv.Compare(ta), true
			}
		}
		return strings.Compare(x, arg), true
	case nil:
		if arg == "null" {
			return 0, true
		}
		return 1, true
	}
	return 0, false
}

// compareValues orders two decoded JSON values for sorting: numbers, then
// times, then strings, then everything else by its JSON text. With version
// set, two strings compare as package versions.
func compareValues(a, b any, version bool) int {
	if sa, ok := a.(string); ok && version {
		if sb, ok := b.(string); ok {
			return pkgver.Compare(sa, sb)
		}
	}
	rank := func(v any) int {
		switch x := v.(type) {
		case float64:
			return 0
		case string:
			if _, ok := parseTime(x); ok {
				return 1
			}
			return 2
		case bool:
			return 3
		}
		return 4
	}
	ra, rb := rank(a), rank(b)
	if ra != rb {
		return cmp.Compare(ra, rb)
	}
	switch ra {
	case 0:
		return cmp.Compare(a.(float64), b.(float64))
	case 1:
		ta, _ := parseTime(a.(string))
		tb, _ := parseTime(b.(string))
		return ta.Compare(tb)
	case 2:
		return strings.Compare(a.(string), b.(string))
	}
	return strings.Compare(string(mustJSON(a)), string(mustJSON(b)))
}

func parseTime(s string) (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// parseTimeArg accepts an absolute time (RFC 3339 or YYYY-MM-DD) or "now",
// "now+DUR", "now-DUR", where DUR is a Go duration ("36h") or whole days
// ("30d").
func parseTimeArg(s string, now time.Time) (time.Time, bool) {
	rest, ok := strings.CutPrefix(s, "now")
	if !ok {
		return parseTime(s)
	}
	if rest == "" {
		return now, true
	}
	sign := time.Duration(1)
	switch rest[0] {
	case '+', ' ': // an unencoded "+" in a query string arrives as a space

	case '-':
		sign = -1
	default:
		return time.Time{}, false
	}
	d, ok := parseDuration(rest[1:])
	if !ok {
		return time.Time{}, false
	}
	return now.Add(sign * d), true
}

func parseDuration(s string) (time.Duration, bool) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 0 {
			return 0, false
		}
		return time.Duration(n) * 24 * time.Hour, true
	}
	d, err := time.ParseDuration(s)
	return d, err == nil && d >= 0
}

// sortCIs orders cis by k, missing values last, then by type and name.
func sortCIs(cis []CI, k SortKey) {
	slices.SortStableFunc(cis, func(a, b CI) int {
		va, okA := attrValue(&a, k.Kind, k.Key)
		vb, okB := attrValue(&b, k.Kind, k.Key)
		switch {
		case okA && !okB:
			return -1
		case !okA && okB:
			return 1
		case okA && okB:
			if r := compareValues(va, vb, a.isVersion(k.Key) && b.isVersion(k.Key)); r != 0 {
				if k.Desc {
					return -r
				}
				return r
			}
		}
		return 0 // keep ListCIs' type, name, id order
	})
}

// queryPage is how many CIs QueryCIs loads per round trip.
const queryPage = 1000

// QueryCIs returns the CIs matching q, with attributes and drift. The
// CIFilter part narrows the rows in SQL; attribute predicates and drift are
// evaluated on each CI's effective values (drift is computed from the type's
// schema, so it can't be expressed in SQL). Limit and Offset apply to the
// matches.
func (s *Store) QueryCIs(ctx context.Context, q CIQuery) ([]CI, error) {
	limit, offset := q.Limit, max(q.Offset, 0)
	if limit <= 0 || limit > 5000 {
		limit = 500
	}
	out := []CI{}
	skipped := 0
	err := s.eachMatch(ctx, q, func(c *CI) bool {
		if q.Sort != nil {
			out = append(out, *c)
			return true
		}
		if skipped < offset {
			skipped++
			return true
		}
		out = append(out, *c)
		return len(out) < limit
	})
	if err != nil {
		return nil, err
	}
	if q.Sort == nil {
		return out, nil
	}
	sortCIs(out, *q.Sort)
	if offset >= len(out) {
		return []CI{}, nil
	}
	return out[offset:min(len(out), offset+limit)], nil
}

// eachMatch calls fn with every CI the query's filters (not its limit,
// offset or sort) match, in list order, loading queryPage CIs at a time,
// until fn returns false.
func (s *Store) eachMatch(ctx context.Context, q CIQuery, fn func(*CI) bool) error {
	page := q.CIFilter
	page.Limit, page.Offset = queryPage, 0
	for {
		cis, err := s.ListCIs(ctx, page)
		if err != nil {
			return err
		}
		if HasRel(q.Attrs) {
			if err := s.LoadLinks(ctx, cis); err != nil {
				return err
			}
		}
		if HasPkg(q.Attrs) {
			if err := s.LoadPackageVersions(ctx, cis); err != nil {
				return err
			}
		}
		if HasSeen(q.Attrs) {
			if err := s.LoadSeen(ctx, cis); err != nil {
				return err
			}
		}
		for i := range cis {
			if q.Match(&cis[i]) && !fn(&cis[i]) {
				return nil
			}
		}
		if len(cis) < queryPage {
			return nil
		}
		page.Offset += len(cis)
	}
}

// CICounts is how many CIs a query matches, in all and by type and status.
type CICounts struct {
	Total    int            `json:"total"`
	ByType   map[string]int `json:"by_type"`
	ByStatus map[string]int `json:"by_status"`
}

// CountCIs counts the CIs a query matches; its limit, offset and sort are
// ignored. Without attribute or drift filters it is one SQL count, so
// counting needs no CI loaded; with them, every candidate is loaded and
// matched as QueryCIs does.
func (s *Store) CountCIs(ctx context.Context, q CIQuery) (CICounts, error) {
	out := CICounts{ByType: map[string]int{}, ByStatus: map[string]int{}}
	add := func(typ, status string, n int) {
		out.Total += n
		out.ByType[typ] += n
		out.ByStatus[status] += n
	}
	if len(q.Attrs) > 0 || q.Drift != nil {
		err := s.eachMatch(ctx, q, func(c *CI) bool {
			add(c.Type, c.Status, 1)
			return true
		})
		return out, err
	}
	f := q.CIFilter
	rows, err := s.db.Query(ctx,
		`SELECT type, status, count(*) FROM ci
		  WHERE ($1 = '' OR type = $1) AND ($2 = '' OR status = $2) AND ($3 = '' OR name = $3)
		    AND ($4 = '' OR $4 = ANY (tags))
		  GROUP BY type, status`,
		f.Type, f.Status, f.Name, f.Tag)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var typ, status string
		var n int
		if err := rows.Scan(&typ, &status, &n); err != nil {
			return out, err
		}
		add(typ, status, n)
	}
	return out, rows.Err()
}

// ParseTimeArg is parseTimeArg for the API: an absolute time (RFC 3339 or
// YYYY-MM-DD), "now", "now+DUR" or "now-DUR".
func ParseTimeArg(s string, now time.Time) (time.Time, bool) { return parseTimeArg(s, now) }

// ParseDuration is parseDuration for the API: a Go duration ("36h") or
// whole days ("30d").
func ParseDuration(s string) (time.Duration, bool) { return parseDuration(s) }

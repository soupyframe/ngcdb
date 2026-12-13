// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/schema"
)

func testCI(name string, intended, observed map[string]string, drift bool) CI {
	c := CI{Name: name, Attributes: map[string]*AttributeState{}}
	for kind, vals := range map[schema.Kind]map[string]string{schema.Intended: intended, schema.Observed: observed} {
		for k, v := range vals {
			st := c.Attributes[k]
			if st == nil {
				st = &AttributeState{}
				c.Attributes[k] = st
			}
			av := &AttributeValue{Value: json.RawMessage(v)}
			if kind == schema.Intended {
				st.Intended = av
			} else {
				st.Observed = av
			}
		}
	}
	if drift {
		c.Drift = []schema.Drift{{Key: "x"}}
	}
	return c
}

func TestParseAttrFilter(t *testing.T) {
	f, err := ParseAttrFilter("observed.not_after:lt:2026-12-01T00:00:00Z")
	require.NoError(t, err)
	assert.Equal(t, AttrFilter{Key: "not_after", Kind: schema.Observed, Op: OpLt, Value: "2026-12-01T00:00:00Z"}, f)

	f, err = ParseAttrFilter("role:missing")
	require.NoError(t, err)
	assert.Equal(t, AttrFilter{Key: "role", Op: OpMissing}, f)

	for _, bad := range []string{"role", "Role:eq:x", "desired.role:eq:x", "role:like:x", "role:eq"} {
		_, err := ParseAttrFilter(bad)
		assert.Error(t, err, bad)
	}

	k, err := ParseSortKey("-observed.not_after")
	require.NoError(t, err)
	assert.Equal(t, SortKey{Key: "not_after", Kind: schema.Observed, Desc: true}, k)
}

func TestMatch(t *testing.T) {
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	soon := testCI("soon", map[string]string{"domains": `["a.example.com"]`, "role": `"web"`},
		map[string]string{"not_after": `"2026-11-20T00:00:00Z"`, "sans": `["a.example.com","b.example.com"]`, "port": `443`}, true)
	later := testCI("later", nil,
		map[string]string{"not_after": `"2027-03-01T00:00:00+02:00"`, "enabled": `true`}, false)
	never := testCI("never", map[string]string{"role": `"db"`}, nil, false)

	cases := []struct {
		name    string
		q       CIQuery
		matches []string
	}{
		{"no predicates", CIQuery{}, []string{"soon", "later", "never"}},
		{"expires within 30 days", CIQuery{Attrs: []AttrFilter{{Key: "not_after", Kind: schema.Observed, Op: OpLt, Value: "now+30d"}}}, []string{"soon"}},
		{"unencoded plus", CIQuery{Attrs: []AttrFilter{{Key: "not_after", Op: OpLt, Value: "now 30d"}}}, []string{"soon"}},
		{"absolute date", CIQuery{Attrs: []AttrFilter{{Key: "not_after", Op: OpGe, Value: "2027-01-01"}}}, []string{"later"}},
		{"missing", CIQuery{Attrs: []AttrFilter{{Key: "not_after", Op: OpMissing}}}, []string{"never"}},
		{"exists", CIQuery{Attrs: []AttrFilter{{Key: "role", Kind: schema.Intended, Op: OpExists}}}, []string{"soon", "never"}},
		{"best known value falls back to intended", CIQuery{Attrs: []AttrFilter{{Key: "role", Op: OpEq, Value: "db"}}}, []string{"never"}},
		{"kind is respected", CIQuery{Attrs: []AttrFilter{{Key: "role", Kind: schema.Observed, Op: OpEq, Value: "db"}}}, nil},
		{"ne skips missing", CIQuery{Attrs: []AttrFilter{{Key: "role", Op: OpNe, Value: "db"}}}, []string{"soon"}},
		{"number", CIQuery{Attrs: []AttrFilter{{Key: "port", Op: OpGt, Value: "80"}}}, []string{"soon"}},
		{"number vs text never matches", CIQuery{Attrs: []AttrFilter{{Key: "port", Op: OpEq, Value: "https"}}}, nil},
		{"bool", CIQuery{Attrs: []AttrFilter{{Key: "enabled", Op: OpEq, Value: "true"}}}, []string{"later"}},
		{"array contains", CIQuery{Attrs: []AttrFilter{{Key: "sans", Op: OpContains, Value: "b.example.com"}}}, []string{"soon"}},
		{"array eq JSON, order-sensitive", CIQuery{Attrs: []AttrFilter{{Key: "domains", Op: OpEq, Value: `["a.example.com"]`}}}, []string{"soon"}},
		{"drift", CIQuery{Drift: new(true)}, []string{"soon"}},
		{"no drift", CIQuery{Drift: new(false)}, []string{"later", "never"}},
		{"any: expiring or never scanned", CIQuery{MatchAny: true, Attrs: []AttrFilter{
			{Key: "not_after", Op: OpLt, Value: "now+30d"}, {Key: "not_after", Op: OpMissing}}}, []string{"soon", "never"}},
		{"all: role and drift", CIQuery{Drift: new(false), Attrs: []AttrFilter{{Key: "role", Op: OpExists}}}, []string{"never"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.q.Now = now
			var got []string
			for _, c := range []CI{soon, later, never} {
				if tc.q.Match(&c) {
					got = append(got, c.Name)
				}
			}
			assert.Equal(t, tc.matches, got)
		})
	}
}

func TestSortCIs(t *testing.T) {
	cis := []CI{
		testCI("none", nil, nil, false),
		testCI("late", nil, map[string]string{"not_after": `"2027-03-01T00:00:00Z"`}, false),
		// Same instant family, different offset: compared as times, not text.
		testCI("early", nil, map[string]string{"not_after": `"2026-12-01T01:00:00+02:00"`}, false),
	}
	sortCIs(cis, SortKey{Key: "not_after"})
	assert.Equal(t, []string{"early", "late", "none"}, names(cis))
	sortCIs(cis, SortKey{Key: "not_after", Desc: true})
	assert.Equal(t, []string{"late", "early", "none"}, names(cis))
}

func TestVersionFilters(t *testing.T) {
	comp, err := schema.Compile("management_controller", json.RawMessage(`{"type":"object","properties":{
		"firmware_version":{"type":"string","x-ngcdb-compare":"version"},
		"model":{"type":"string"}}}`))
	require.NoError(t, err)
	ci := func(name, fw string) CI {
		c := testCI(name, nil, map[string]string{"firmware_version": `"` + fw + `"`, "model": `"` + fw + `"`}, false)
		c.compiled = comp
		return c
	}
	cis := []CI{ci("new", "7.10.30"), ci("old", "7.9.99"), ci("same", "7.10.30")}

	var got []string
	q := CIQuery{Attrs: []AttrFilter{{Key: "firmware_version", Kind: schema.Observed, Op: OpGe, Value: "7.10"}}}
	for i := range cis {
		if q.Match(&cis[i]) {
			got = append(got, cis[i].Name)
		}
	}
	assert.Equal(t, []string{"new", "same"}, got, "7.10 is newer than 7.9")

	// A key the type doesn't mark as a version still compares as text.
	got = nil
	q = CIQuery{Attrs: []AttrFilter{{Key: "model", Op: OpGe, Value: "7.10"}}}
	for i := range cis {
		if q.Match(&cis[i]) {
			got = append(got, cis[i].Name)
		}
	}
	assert.Equal(t, []string{"new", "old", "same"}, got, `"7.9.99" > "7.10" as text`)

	sortCIs(cis, SortKey{Key: "firmware_version"})
	assert.Equal(t, []string{"old", "new", "same"}, names(cis))
}

func names(cis []CI) []string {
	out := make([]string, len(cis))
	for i, c := range cis {
		out[i] = c.Name
	}
	return out
}

func TestRelFilters(t *testing.T) {
	f, err := ParseAttrFilter("intended.rel.fronted_by:ge:1")
	require.NoError(t, err)
	assert.Equal(t, AttrFilter{Key: "fronted_by", Kind: schema.Intended, Op: OpGe, Value: "1", Rel: true}, f)
	for _, bad := range []string{"rel.runs_on:gt:x", "rel.runs_on:eq:-1", "rel.Runs:exists", "rel.:exists"} {
		_, err := ParseAttrFilter(bad)
		assert.Error(t, err, bad)
	}

	vm := CI{Name: "app01", Relationships: map[string][]Link{
		"runs_on":    {{Name: "hv-01", Observed: json.RawMessage(`{}`)}},
		"fronted_by": {{Name: "vip-a", Intended: json.RawMessage(`{}`)}, {Name: "vip-b", Observed: json.RawMessage(`{}`)}},
	}}
	lone := CI{Name: "app02", Relationships: map[string][]Link{}}
	cases := []struct {
		filter  string
		matches []string
	}{
		{"rel.runs_on:exists", []string{"app01"}},
		{"rel.runs_on:missing", []string{"app02"}},
		{"intended.rel.runs_on:exists", nil},
		{"observed.rel.runs_on:exists", []string{"app01"}},
		{"rel.fronted_by:eq:2", []string{"app01"}},
		{"intended.rel.fronted_by:eq:1", []string{"app01"}},
		{"rel.fronted_by:lt:1", []string{"app02"}},
		{"rel.fronted_by:contains:VIP-B", []string{"app01"}},
		{"intended.rel.fronted_by:contains:vip-b", nil},
	}
	for _, tc := range cases {
		f, err := ParseAttrFilter(tc.filter)
		require.NoError(t, err, tc.filter)
		var got []string
		for _, c := range []CI{vm, lone} {
			if (&CIQuery{Attrs: []AttrFilter{f}}).Match(&c) {
				got = append(got, c.Name)
			}
		}
		assert.Equal(t, tc.matches, got, tc.filter)
	}
	v, _ := filterValue(&vm, AttrFilter{Key: "fronted_by", Rel: true})
	assert.Equal(t, []string{"vip-a", "vip-b"}, v)
}

func TestPkgFilters(t *testing.T) {
	f, err := ParseAttrFilter("pkg.Example Shop Management Server:ge:25.2.16119.1")
	require.NoError(t, err)
	assert.Equal(t, AttrFilter{Key: "Example Shop Management Server", Op: OpGe, Value: "25.2.16119.1", Pkg: true}, f)
	for _, bad := range []string{"pkg.openssl:ge", "pkg.openssl:ge: ", "pkg.:exists", "pkg.openssl:between:1"} {
		_, err := ParseAttrFilter(bad)
		assert.Error(t, err, bad)
	}

	// Packages are keyed by lower-cased name, versions sorted (as loaded).
	up := CI{Name: "ord01", Packages: map[string][]string{"example order server": {"25.2.16119.1"}}}
	old := CI{Name: "ord02", Packages: map[string][]string{"example order server": {"25.1.1.0"}}}
	both := CI{Name: "ord03", Packages: map[string][]string{"example order server": {"25.1.1.0", "25.2.16119.1"}}}
	none := CI{Name: "web01", Packages: map[string][]string{}}
	cases := []struct {
		filter  string
		matches []string
	}{
		{"pkg.Example Order Server:exists", []string{"ord01", "ord02", "ord03"}},
		{"pkg.example order server:missing", []string{"web01"}},
		{"pkg.Example Order Server:ge:25.2", []string{"ord01"}},              // every copy must hold
		{"pkg.Example Order Server:lt:25.2", []string{"ord02"}},              // ord03 has a new copy too
		{"pkg.Example Order Server:eq:25.1.1.0", []string{"ord02", "ord03"}}, // some copy
		{"pkg.Example Order Server:ne:25.1.1.0", []string{"ord01"}},
		{"pkg.Example Order Server:contains:16119", []string{"ord01", "ord03"}},
	}
	for _, tc := range cases {
		f, err := ParseAttrFilter(tc.filter)
		require.NoError(t, err, tc.filter)
		var got []string
		for _, c := range []CI{up, old, both, none} {
			if (&CIQuery{Attrs: []AttrFilter{f}}).Match(&c) {
				got = append(got, c.Name)
			}
		}
		assert.Equal(t, tc.matches, got, tc.filter)
	}
	v, _ := filterValue(&both, AttrFilter{Key: "EXAMPLE ORDER SERVER", Pkg: true})
	assert.Equal(t, []string{"25.1.1.0", "25.2.16119.1"}, v)
}

func TestSeenFilters(t *testing.T) {
	f, err := ParseAttrFilter("seen.collect-proxmox:ge:now-24h")
	require.NoError(t, err)
	assert.Equal(t, AttrFilter{Key: "collect-proxmox", Op: OpGe, Value: "now-24h", Seen: true}, f)
	for _, bad := range []string{
		"seen.agent:eq:now", "seen.agent:ne:now", "seen.agent:contains:x", // no equality on a time
		"seen.agent:ge:yesterday", "seen.agent:ge", "seen.:exists", "seen.Agent:exists",
		"intended.seen.agent:exists",
	} {
		_, err := ParseAttrFilter(bad)
		assert.Error(t, err, bad)
	}
	// The source part takes what ingest takes as a source name.
	assert.Equal(t, `^seen\.(`+schema.SourcePattern.String()[1:len(schema.SourcePattern.String())-1]+`)$`, seenRef.String())

	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	fresh := CI{Name: "app01", Seen: map[string]time.Time{"agent": now.Add(-time.Hour), "proxmox": now.Add(-time.Hour)}}
	old := CI{Name: "app02", Seen: map[string]time.Time{"agent": now.Add(-72 * time.Hour), "proxmox": now.Add(-time.Hour)}}
	never := CI{Name: "app03", Seen: map[string]time.Time{"proxmox": now.Add(-time.Hour)}}
	cases := []struct {
		filter  string
		matches []string
	}{
		{"seen.agent:exists", []string{"app01", "app02"}},
		{"seen.agent:missing", []string{"app03"}},
		{"seen.agent:ge:now-24h", []string{"app01"}}, // never seen fails a comparison
		{"seen.agent:lt:now-24h", []string{"app02"}},
		{"seen.agent:gt:2026-11-28", []string{"app01"}},
		{"seen.proxmox:ge:now-1d", []string{"app01", "app02", "app03"}},
	}
	for _, tc := range cases {
		f, err := ParseAttrFilter(tc.filter)
		require.NoError(t, err, tc.filter)
		var got []string
		for _, c := range []CI{fresh, old, never} {
			if (&CIQuery{Attrs: []AttrFilter{f}, Now: now}).Match(&c) {
				got = append(got, c.Name)
			}
		}
		assert.Equal(t, tc.matches, got, tc.filter)
	}
	v, ok := filterValue(&old, AttrFilter{Key: "agent", Seen: true})
	assert.True(t, ok)
	assert.Equal(t, "2026-11-27T12:00:00Z", v)
	_, ok = filterValue(&never, AttrFilter{Key: "agent", Seen: true})
	assert.False(t, ok)
}

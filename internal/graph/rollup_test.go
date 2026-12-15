// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A small estate like the infra pack's: services shop and billing; apps
// shop-web on app01 and billing-db on db01; app01 connects to db01:5432,
// which billing-db exposes. db01's agent also reports app01 consumes it.
var (
	ciTypes = map[string]string{
		"shop": "service", "billing": "service", "reports": "service",
		"shop-web": "application", "billing-db": "application", "report-app": "application",
		"app01": "vm", "db01": "server", "rep01": "vm",
		"db01:5432": "endpoint",
	}
	connectsOrConsumes = []Link{{Type: "connects_to", Name: "connects_to"}, {Type: "consumed_by", Inverse: true, Name: "consumes"}}
	depTarget          = Target{
		Name:      "depends_on",
		FromTypes: []string{"application", "service"},
		ToTypes:   []string{"application", "service", "database", "vip"},
		Rules: []Rule{
			{Name: "host", FromTypes: []string{"vm", "server"}, ToTypes: []string{"vm", "server"},
				Steps: [][]Link{connectsOrConsumes, {{Type: "listens_on", Name: "listens_on"}}}},
			{Name: "application", FromTypes: []string{"application"}, ToTypes: []string{"application"},
				Steps: [][]Link{{{Type: "deployed_on", Name: "deployed_on"}}, connectsOrConsumes, {{Type: "exposed_by", Name: "exposed_by"}}}},
			{Name: "service", FromTypes: []string{"service"}, ToTypes: []string{"service"},
				Steps: [][]Link{
					{{Type: "depends_on", Name: "depends_on"}},
					{{Type: "deployed_on", Name: "deployed_on"}},
					connectsOrConsumes,
					{{Type: "exposed_by", Name: "exposed_by"}},
					{{Type: "depends_on", Inverse: true, Name: "depended_on_by"}},
				}},
		},
	}
)

func te(typ, from, to, kind string) TypedEdge {
	return TypedEdge{Type: typ, From: from, To: to, FromType: ciTypes[from], ToType: ciTypes[to], Kind: kind}
}

func rollupEstate() []TypedEdge {
	return []TypedEdge{
		te("deployed_on", "shop-web", "app01", "intended"),
		te("deployed_on", "billing-db", "db01", "intended"),
		te("deployed_on", "report-app", "rep01", "intended"),
		te("depends_on", "shop", "shop-web", "intended"),
		te("depends_on", "billing", "billing-db", "intended"),
		te("depends_on", "reports", "report-app", "intended"),
		te("listens_on", "db01:5432", "db01", "observed"),
		te("exposed_by", "db01:5432", "billing-db", "observed"),
		te("connects_to", "app01", "db01:5432", "observed"),
		te("consumed_by", "db01:5432", "app01", "observed"),
	}
}

func rolledPairs(r RollupResult) map[[2]string]Rolled {
	out := map[[2]string]Rolled{}
	for _, x := range r.Rolled {
		out[[2]string{x.From, x.To}] = x
	}
	return out
}

func TestRollupLevels(t *testing.T) {
	res := Rollup(rollupEstate(), depTarget)
	got := rolledPairs(res)
	require.Len(t, got, 3, "%+v", res.Rolled)

	host := got[[2]string{"app01", "db01"}]
	assert.Equal(t, []string{"host"}, host.Rules)
	assert.False(t, host.Declarable, "depends_on is not declared between hosts")
	assert.Equal(t, []Hop{{"app01", "connects_to", "db01:5432"}, {"db01:5432", "listens_on", "db01"}}, host.Path,
		"the first alternative that reaches the endpoint is the evidence")

	app := got[[2]string{"shop-web", "billing-db"}]
	assert.Equal(t, []string{"application"}, app.Rules)
	assert.True(t, app.Declarable)
	assert.False(t, app.Declared)

	svc := got[[2]string{"shop", "billing"}]
	assert.Equal(t, []string{"service"}, svc.Rules)
	require.Len(t, svc.Path, 5)
	assert.Equal(t, Hop{"billing-db", "depended_on_by", "billing"}, svc.Path[4])

	assert.Empty(t, res.Unseen)
}

func TestRollupDrift(t *testing.T) {
	edges := append(rollupEstate(),
		te("depends_on", "shop-web", "billing-db", "intended"), // declared and seen
		te("depends_on", "shop", "reports", "intended"),        // declared, never seen
		te("depends_on", "shop-web", "report-app", "observed"), // reported directly by a collector
	)
	res := Rollup(edges, depTarget)
	got := rolledPairs(res)

	assert.True(t, got[[2]string{"shop-web", "billing-db"}].Declared)
	assert.False(t, got[[2]string{"shop", "billing"}].Declared, "shadow dependency between services")

	direct := got[[2]string{"shop-web", "report-app"}]
	assert.Equal(t, []string{RuleObserved}, direct.Rules)
	assert.True(t, direct.Declarable)

	require.Len(t, res.Unseen, 1)
	assert.Equal(t, "shop", res.Unseen[0].From)
	assert.Equal(t, "reports", res.Unseen[0].To)
}

func TestRollupDeclaredBySource(t *testing.T) {
	src := func(e TypedEdge, s string) TypedEdge { e.Source = s; return e }
	edges := append(rollupEstate(),
		src(te("depends_on", "shop-web", "report-app", "observed"), "azure"), // read from configuration
		src(te("depends_on", "shop-web", "report-app", "observed"), "agent"),
		src(te("depends_on", "report-app", "billing-db", "observed"), "agent"), // inferred from traffic
	)
	target := depTarget
	target.DeclaredBy = []string{"azure"}
	got := rolledPairs(Rollup(edges, target))

	cfg := got[[2]string{"shop-web", "report-app"}]
	assert.Equal(t, []string{"agent", "azure"}, cfg.Sources)
	assert.True(t, cfg.Declared, "an edge a declaring source reports needs no declaration")
	assert.Equal(t, []string{"azure"}, cfg.DeclaredBy)

	traffic := got[[2]string{"report-app", "billing-db"}]
	assert.Equal(t, []string{"agent"}, traffic.Sources)
	assert.False(t, traffic.Declared, "the agent's edges still wait for a person")
	assert.Empty(t, traffic.DeclaredBy)

	plain := rolledPairs(Rollup(edges, depTarget))[[2]string{"shop-web", "report-app"}]
	assert.False(t, plain.Declared, "without declared_by every observed edge is drift")
}

func TestRollupUnseenOnlyWhereARuleCovers(t *testing.T) {
	ciTypes["orders-db"] = "database"
	t.Cleanup(func() { delete(ciTypes, "orders-db") })
	edges := append(rollupEstate(), te("depends_on", "shop-web", "orders-db", "intended"))
	res := Rollup(edges, depTarget)
	assert.Empty(t, res.Unseen, "no rule ends at a database, so traffic can't confirm the declaration")
}

func TestRollupSkipsSelfAndKeepsBothAlternatives(t *testing.T) {
	ciTypes["app01:8080"] = "endpoint"
	t.Cleanup(func() { delete(ciTypes, "app01:8080") })
	edges := []TypedEdge{
		te("listens_on", "app01:8080", "app01", "observed"),
		te("connects_to", "app01", "app01:8080", "observed"),
		// Only the server side saw this one.
		te("listens_on", "db01:5432", "db01", "observed"),
		te("consumed_by", "db01:5432", "rep01", "observed"),
	}
	res := Rollup(edges, depTarget)
	got := rolledPairs(res)
	require.Len(t, got, 1, "a host talking to itself is no dependency: %+v", res.Rolled)
	r := got[[2]string{"rep01", "db01"}]
	assert.Equal(t, Hop{"rep01", "consumes", "db01:5432"}, r.Path[0])
}

// matchTarget is depTarget with the infra pack's match: the process an edge
// names picks the application on the host.
func matchTarget() Target {
	t := depTarget
	t.Rules = append([]Rule{}, depTarget.Rules...)
	t.Rules[1].Match = &Match{Step: 1, Attribute: "processes", Names: 0}
	t.Rules[2].Match = &Match{Step: 2, Attribute: "processes", Names: 1}
	t.Known = map[string][]string{"shop-web": {"shop-web", "shop-api"}, "report-app": {"report-app", "reportd"}, "billing-db": {"billing-db"}}
	return t
}

func by(e TypedEdge, processes ...string) TypedEdge {
	e.Values = map[string][]string{"processes": processes}
	return e
}

// sharedHost places report-app beside shop-web on app01; db01's side
// reports the connection too, naming no process.
func sharedHost(connects TypedEdge) []TypedEdge {
	return []TypedEdge{
		te("deployed_on", "report-app", "app01", "intended"),
		te("deployed_on", "shop-web", "app01", "intended"),
		te("deployed_on", "billing-db", "db01", "intended"),
		// One service with both applications: the match must still find
		// shop-web, whichever comes first.
		te("depends_on", "shop", "report-app", "intended"),
		te("depends_on", "shop", "shop-web", "intended"),
		te("depends_on", "reports", "report-app", "intended"),
		te("depends_on", "billing", "billing-db", "intended"),
		te("listens_on", "db01:5432", "db01", "observed"),
		te("exposed_by", "db01:5432", "billing-db", "observed"),
		te("consumed_by", "db01:5432", "app01", "observed"),
		connects,
	}
}

func TestRollupMatchesProcess(t *testing.T) {
	edges := append(sharedHost(by(te("connects_to", "app01", "db01:5432", "observed"), "Shop-API", "cron")),
		te("depends_on", "report-app", "billing-db", "intended"))
	res := Rollup(edges, matchTarget())
	got := rolledPairs(res)
	require.Len(t, got, 3, "%+v", res.Rolled)
	assert.Contains(t, got, [2]string{"app01", "db01"}, "the host rule has no match")

	app := got[[2]string{"shop-web", "billing-db"}]
	assert.Equal(t, []string{"Shop-API"}, app.Matched, "ignoring case, and only what names it")
	assert.False(t, app.Guessed)
	assert.Equal(t, "connects_to", app.Path[1].Relationship, "the edge that names the process")

	svc := got[[2]string{"shop", "billing"}]
	assert.Equal(t, []string{"Shop-API"}, svc.Matched)
	assert.Equal(t, "shop-web", svc.Path[0].To)

	require.Len(t, res.Unseen, 1, "another application's traffic doesn't confirm it")
	assert.Equal(t, "report-app", res.Unseen[0].From)
	assert.Empty(t, res.Unmatched, "an application claimed the edge")
}

func TestRollupGuessesWithoutProcess(t *testing.T) {
	res := Rollup(sharedHost(te("connects_to", "app01", "db01:5432", "observed")), matchTarget())
	got := rolledPairs(res)
	for _, p := range [][2]string{{"shop-web", "billing-db"}, {"report-app", "billing-db"}, {"shop", "billing"}, {"reports", "billing"}} {
		require.Contains(t, got, p)
		assert.True(t, got[p].Guessed, "%v", p)
		assert.Empty(t, got[p].Matched)
	}
	assert.False(t, got[[2]string{"app01", "db01"}].Guessed)
	assert.Empty(t, res.Unmatched)
}

// A named connection beats a guess through another host, whichever is
// walked first.
func TestRollupPrefersNamedOverGuess(t *testing.T) {
	ciTypes["app00"] = "vm"
	t.Cleanup(func() { delete(ciTypes, "app00") })
	edges := append(sharedHost(by(te("connects_to", "app01", "db01:5432", "observed"), "shop-api")),
		te("deployed_on", "shop-web", "app00", "intended"),
		te("connects_to", "app00", "db01:5432", "observed"))
	got := rolledPairs(Rollup(edges, matchTarget()))
	for _, p := range [][2]string{{"shop-web", "billing-db"}, {"shop", "billing"}} {
		assert.False(t, got[p].Guessed, "%v", p)
		assert.Equal(t, []string{"shop-api"}, got[p].Matched)
	}
}

func TestRollupUnmatched(t *testing.T) {
	ciTypes["db01:22"] = "endpoint"
	t.Cleanup(func() { delete(ciTypes, "db01:22") })
	edges := append(sharedHost(by(te("connects_to", "app01", "db01:5432", "observed"), "java")),
		// Leads to no application: nothing to attribute.
		te("listens_on", "db01:22", "db01", "observed"),
		by(te("connects_to", "app01", "db01:22", "observed"), "ssh"))
	res := Rollup(edges, matchTarget())
	require.Len(t, res.Rolled, 1, "only the hosts: %+v", res.Rolled)
	assert.Equal(t, []Unmatched{{From: "app01", To: "db01:5432", Attribute: "processes", Values: []string{"java"}}}, res.Unmatched)
}

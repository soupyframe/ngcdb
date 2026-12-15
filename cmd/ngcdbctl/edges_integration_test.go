// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEdgesCommands checks ngcdbctl edges rollups and drift: an observed
// connection between two applications' hosts is an undeclared dependency,
// and a declared one nothing confirms is unseen.
func TestEdgesCommands(t *testing.T) {
	srv, c, _ := newConfigServer(t)
	id := map[string]string{}
	for _, ci := range []struct{ typ, name string }{
		{"vm", "app01"}, {"server", "db01"}, {"vm", "rep01"}, {"endpoint", "db01:5432"},
		{"application", "shop-web"}, {"application", "billing-db"}, {"application", "report-app"},
	} {
		id[ci.name] = c.createCI(fmt.Sprintf(`{"type":%q,"name":%q}`, ci.typ, ci.name)).ID
	}
	rel := func(typ, from, to, kind string) {
		c.call(http.MethodPost, "/api/v1/relationships",
			fmt.Sprintf(`{"type":%q,"from_ci":%q,"to_ci":%q,"kind":%q,"source":"agent"}`, typ, id[from], id[to], kind),
			http.StatusCreated, nil)
	}
	rel("deployed_on", "shop-web", "app01", "intended")
	rel("deployed_on", "billing-db", "db01", "intended")
	rel("deployed_on", "report-app", "rep01", "intended")
	rel("depends_on", "shop-web", "report-app", "intended") // declared, never seen
	rel("listens_on", "db01:5432", "db01", "observed")
	rel("exposed_by", "db01:5432", "billing-db", "observed")
	rel("connects_to", "app01", "db01:5432", "observed")

	out := ctl(t, srv, "edges", "rollups", "-relationship", "depends_on")
	assert.Contains(t, out, "application/shop-web -> application/billing-db [application; undeclared]: shop-web ")
	assert.Contains(t, out, "vm/app01 -> server/db01 [host; not declarable]")

	var buf bytes.Buffer
	code, err := run([]string{"-url", srv.URL, "-token", testToken, "edges", "drift", "-exit-code"}, &buf)
	require.NoError(t, err)
	assert.Equal(t, 1, code)
	assert.Contains(t, buf.String(), "depends_on: 1 undeclared, 1 unseen")
	assert.Contains(t, buf.String(), "  undeclared application/shop-web -> application/billing-db [application]")
	assert.Contains(t, buf.String(), "(a guess: nothing names who connects)")
	assert.Contains(t, buf.String(), "  unseen     application/shop-web -> application/report-app")

	// Declaring it clears the undeclared one.
	rel("depends_on", "shop-web", "billing-db", "intended")
	out = ctl(t, srv, "edges", "drift", "-ci", id["billing-db"])
	assert.Contains(t, out, "depends_on: 0 undeclared, 0 unseen")

	// A process no application on the host claims.
	c.call(http.MethodPost, "/api/v1/relationships",
		fmt.Sprintf(`{"type":"connects_to","from_ci":%q,"to_ci":%q,"kind":"observed","source":"netflow","attributes":{"processes":["java"]}}`,
			id["app01"], id["db01:5432"]), http.StatusCreated, nil)
	out = ctl(t, srv, "edges", "drift")
	assert.Contains(t, out, "  unmatched  vm/app01 -> endpoint/db01:5432: processes java")

	_, err = run([]string{"-url", srv.URL, "-token", testToken, "edges", "nope"}, &buf)
	assert.Error(t, err)
}

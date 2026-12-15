// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// edgeCI is a CI at one end of a rolled-up or declared edge.
type edgeCI struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Name string `json:"name"`
}

func (e edgeCI) String() string { return e.Type + "/" + e.Name }

// edgeHop is one step of a roll-up's evidence chain.
type edgeHop struct {
	From         edgeCI `json:"from"`
	Relationship string `json:"relationship"`
	To           edgeCI `json:"to"`
}

// rolledEdge is a pair a roll-up rule connects (store.RolledDependency).
type rolledEdge struct {
	From       edgeCI    `json:"from"`
	To         edgeCI    `json:"to"`
	Rules      []string  `json:"rules"`
	Declared   bool      `json:"declared"`
	Declarable bool      `json:"declarable"`
	Matched    []string  `json:"matched"`
	Guessed    bool      `json:"guessed"`
	Path       []edgeHop `json:"path"`
}

// evidence renders the chain of edges behind a roll-up on one line, and
// what named the CI it is attributed to.
func (r rolledEdge) evidence() string {
	var b strings.Builder
	for i, h := range r.Path {
		if i == 0 {
			b.WriteString(h.From.Name)
		}
		fmt.Fprintf(&b, " %s %s", h.Relationship, h.To.Name)
	}
	switch {
	case r.Guessed:
		b.WriteString(" (a guess: nothing names who connects)")
	case len(r.Matched) > 0:
		b.WriteString(" (by " + strings.Join(r.Matched, ", ") + ")")
	}
	return b.String()
}

// runEdges handles "ngcdbctl edges rollups|drift": the roll-up rules'
// results and edge drift, read from the server.
func runEdges(c *client, args []string, out io.Writer) (int, error) {
	cmd, rest := args[0], args[1:]
	fs := flag.NewFlagSet("edges "+cmd, flag.ContinueOnError)
	rel := fs.String("relationship", "", "only this relationship type's rules")
	ci := fs.String("ci", "", "only pairs with this CI (UUID) at either end")
	var rule *string
	var exitCode *bool
	switch cmd {
	case "rollups":
		rule = fs.String("rule", "", "only this rule's pairs (or \"observed\")")
	case "drift":
		exitCode = fs.Bool("exit-code", false, "exit 1 if there is any edge drift")
	default:
		return 2, fmt.Errorf("unknown edges command %q (want rollups or drift)", cmd)
	}
	if err := fs.Parse(rest); err != nil {
		return 2, err
	}
	if fs.NArg() > 0 {
		return 2, errors.New("edges " + cmd + " takes no arguments")
	}
	q := url.Values{}
	if *rel != "" {
		q.Set("relationship", *rel)
	}
	if *ci != "" {
		q.Set("ci", *ci)
	}
	if rule != nil && *rule != "" {
		q.Set("rule", *rule)
	}
	suffix := ""
	if len(q) > 0 {
		suffix = "?" + q.Encode()
	}
	if cmd == "rollups" {
		return 0, printRollups(c, suffix, out)
	}
	drift, err := printEdgeDrift(c, suffix, out)
	if err != nil {
		return 1, err
	}
	if drift && *exitCode {
		return 1, nil
	}
	return 0, nil
}

func printWarnings(rel string, ws []string, out io.Writer) {
	for _, w := range ws {
		fmt.Fprintf(out, "  warning: %s: %s\n", rel, w)
	}
}

func printRollups(c *client, query string, out io.Writer) error {
	var res struct {
		Relationships []struct {
			Relationship string       `json:"relationship"`
			Rollups      []rolledEdge `json:"rollups"`
			Warnings     []string     `json:"warnings"`
		} `json:"relationships"`
	}
	if err := c.do(http.MethodGet, "/api/v1/rollups"+query, nil, &res); err != nil {
		return err
	}
	for _, set := range res.Relationships {
		fmt.Fprintf(out, "%s: %d pair(s)\n", set.Relationship, len(set.Rollups))
		for _, r := range set.Rollups {
			state := "undeclared"
			switch {
			case r.Declared:
				state = "declared"
			case !r.Declarable:
				state = "not declarable"
			}
			fmt.Fprintf(out, "  %s -> %s [%s; %s]: %s\n", r.From, r.To, strings.Join(r.Rules, ","), state, r.evidence())
		}
		printWarnings(set.Relationship, set.Warnings, out)
	}
	return nil
}

// printEdgeDrift prints undeclared and unseen edges per relationship type
// and reports whether there are any.
func printEdgeDrift(c *client, query string, out io.Writer) (bool, error) {
	var res struct {
		Relationships []struct {
			Relationship string       `json:"relationship"`
			Undeclared   []rolledEdge `json:"undeclared"`
			Dismissed    []rolledEdge `json:"dismissed"`
			Unseen       []struct {
				From edgeCI `json:"from"`
				To   edgeCI `json:"to"`
			} `json:"unseen"`
			Unmatched []struct {
				From      edgeCI   `json:"from"`
				To        edgeCI   `json:"to"`
				Attribute string   `json:"attribute"`
				Values    []string `json:"values"`
			} `json:"unmatched"`
			Warnings []string `json:"warnings"`
		} `json:"relationships"`
	}
	if err := c.do(http.MethodGet, "/api/v1/edge-drift"+query, nil, &res); err != nil {
		return false, err
	}
	drift := false
	for _, set := range res.Relationships {
		dismissed := ""
		if len(set.Dismissed) > 0 { // not drift: a person said so
			dismissed = fmt.Sprintf(" (%d more dismissed)", len(set.Dismissed))
		}
		fmt.Fprintf(out, "%s: %d undeclared%s, %d unseen\n", set.Relationship, len(set.Undeclared), dismissed, len(set.Unseen))
		for _, r := range set.Undeclared {
			drift = true
			fmt.Fprintf(out, "  undeclared %s -> %s [%s]: %s\n", r.From, r.To, strings.Join(r.Rules, ","), r.evidence())
		}
		for _, u := range set.Unseen {
			drift = true
			fmt.Fprintf(out, "  unseen     %s -> %s\n", u.From, u.To)
		}
		for _, u := range set.Unmatched { // not drift: nothing to declare until a CI claims it
			fmt.Fprintf(out, "  unmatched  %s -> %s: %s %s\n", u.From, u.To, u.Attribute, strings.Join(u.Values, ", "))
		}
		printWarnings(set.Relationship, set.Warnings, out)
	}
	return drift, nil
}

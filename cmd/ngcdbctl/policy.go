// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/soupyframe/ngcdb/internal/policy"
)

// The server is the source of truth for compliance policies:
// they are written in the web UI, where each keeps its history
// and a deleted one can be restored. YAML is for moving them: export prints
// them (a backup, or a copy for another server), apply loads them (an
// import, or a starter set such as examples/policies), diff compares a file
// with the server. apply -prune deletes every policy not in the files,
// including ones made in the UI, so it is for a server whose policies are
// kept only in files. report evaluates them on the server and prints the CIs
// that fail, so a scheduled job can alert on it (-exit-code).

// runPolicy dispatches "ngcdbctl policy <command> ...".
func runPolicy(c *client, args []string, out io.Writer) (int, error) {
	cmd, args := args[0], args[1:]
	switch cmd {
	case "apply":
		fs := flag.NewFlagSet("policy apply", flag.ContinueOnError)
		prune := fs.Bool("prune", false, "also delete every policy on the server that is not in the files, including ones made in the UI (they can be restored there)")
		if err := fs.Parse(args); err != nil {
			return 2, err
		}
		if fs.NArg() == 0 {
			return 2, errors.New("policy apply needs at least one PATH")
		}
		return applyPolicies(c, fs.Args(), *prune, out)
	case "diff":
		fs := flag.NewFlagSet("policy diff", flag.ContinueOnError)
		exitCode := fs.Bool("exit-code", false, "exit 1 if there are differences")
		if err := fs.Parse(args); err != nil {
			return 2, err
		}
		if fs.NArg() == 0 {
			return 2, errors.New("policy diff needs at least one PATH")
		}
		changed, err := diffPolicies(c, fs.Args(), out)
		if err != nil {
			return 1, err
		}
		if changed && *exitCode {
			return 1, nil
		}
		return 0, nil
	case "export":
		return exportPolicies(c, args, out)
	case "report":
		fs := flag.NewFlagSet("policy report", flag.ContinueOnError)
		exitCode := fs.Bool("exit-code", false, "exit 1 if any CI fails a policy reported (see -min-severity)")
		minSev := fs.String("min-severity", "low", "report only policies of this severity or above: "+strings.Join(policy.Severities, ", "))
		if err := fs.Parse(args); err != nil {
			return 2, err
		}
		if !slices.Contains(policy.Severities, *minSev) {
			return 2, fmt.Errorf("-min-severity %q: want one of %s", *minSev, strings.Join(policy.Severities, ", "))
		}
		failed, err := reportPolicies(c, fs.Args(), *minSev, out)
		if err != nil {
			return 1, err
		}
		if failed && *exitCode {
			return 1, nil
		}
		return 0, nil
	default:
		return 2, fmt.Errorf("unknown policy command %q (want apply, diff, export or report)", cmd)
	}
}

// applyPolicies PUTs every policy in the YAML files, with source "ngcdbctl"
// in change_log. With prune, policies on the server that are not in the
// files are deleted afterwards, unless an apply failed.
func applyPolicies(c *client, paths []string, prune bool, out io.Writer) (int, error) {
	ps, err := policy.LoadPaths(paths...)
	if err != nil {
		return 1, err
	}
	if prune && len(ps) == 0 {
		return 1, errors.New("refusing to prune: the files hold no policies")
	}
	failed := 0
	for _, p := range ps {
		body := struct {
			policy.Policy
			Source string `json:"source"`
		}{p, "ngcdbctl"}
		var res struct{ Result string }
		if err := c.do(http.MethodPut, "/api/v1/policies/"+url.PathEscape(p.Name), body, &res); err != nil {
			fmt.Fprintf(out, "policy %s: error: %v\n", p.Name, err)
			failed++
			continue
		}
		fmt.Fprintf(out, "policy %s: %s\n", p.Name, res.Result)
	}
	if prune {
		if failed > 0 {
			return 1, fmt.Errorf("%d policy(ies) failed; nothing pruned", failed)
		}
		server, err := serverPolicies(c)
		if err != nil {
			return 1, err
		}
		for _, sp := range server {
			if slices.ContainsFunc(ps, func(f policy.Policy) bool { return f.Name == sp.Name }) {
				continue
			}
			if err := c.do(http.MethodDelete, "/api/v1/policies/"+url.PathEscape(sp.Name)+"?source=ngcdbctl", nil, nil); err != nil {
				fmt.Fprintf(out, "policy %s: error: %v\n", sp.Name, err)
				failed++
				continue
			}
			fmt.Fprintf(out, "policy %s: deleted (it can be restored on the Compliance page)\n", sp.Name)
		}
	}
	if failed > 0 {
		return 1, fmt.Errorf("%d policy(ies) failed", failed)
	}
	return 0, nil
}

// diffPolicies prints, for every policy in the files and on the server,
// whether it is unchanged, changed (a line diff server → file), new or only
// on the server, and reports whether anything differs.
func diffPolicies(c *client, paths []string, out io.Writer) (bool, error) {
	files, err := policy.LoadPaths(paths...)
	if err != nil {
		return false, err
	}
	server, err := serverPolicies(c)
	if err != nil {
		return false, err
	}
	onServer := map[string]policy.Policy{}
	for _, sp := range server {
		onServer[sp.Name] = sp
	}
	changed := false
	for _, fp := range files {
		sp, ok := onServer[fp.Name]
		delete(onServer, fp.Name)
		switch {
		case !ok:
			changed = true
			fmt.Fprintf(out, "policy %s: new\n", fp.Name)
			printDiff(out, "", policyYAML(fp))
		case !policy.Same(sp, fp):
			changed = true
			fmt.Fprintf(out, "policy %s: changed\n", fp.Name)
			printDiff(out, policyYAML(sp), policyYAML(fp))
		default:
			fmt.Fprintf(out, "policy %s: unchanged\n", fp.Name)
		}
	}
	for _, sp := range server {
		if _, ok := onServer[sp.Name]; !ok {
			continue
		}
		changed = true
		fmt.Fprintf(out, "policy %s: only on server (not in these files)\n", sp.Name)
		printDiff(out, policyYAML(sp), "")
	}
	return changed, nil
}

// exportPolicies writes the server's policies (all, or the named ones) as
// YAML, ready to commit.
func exportPolicies(c *client, names []string, out io.Writer) (int, error) {
	server, err := serverPolicies(c)
	if err != nil {
		return 1, err
	}
	if len(names) > 0 {
		var picked []policy.Policy
		for _, n := range names {
			i := slices.IndexFunc(server, func(sp policy.Policy) bool { return sp.Name == n })
			if i < 0 {
				return 1, fmt.Errorf("no policy named %q on the server", n)
			}
			picked = append(picked, server[i])
		}
		server = picked
	}
	b, err := policy.MarshalYAML(server)
	if err != nil {
		return 1, err
	}
	if _, err := io.WriteString(out, "# Exported from ngcdb by ngcdbctl policy export.\n"); err != nil {
		return 1, err
	}
	_, err = out.Write(b)
	return 0, err
}

// complianceReport mirrors the body of GET /api/compliance.
type complianceReport struct {
	EvaluatedAt string         `json:"evaluated_at"`
	Policies    []policyReport `json:"policies"`
}

// policyReport is one policy's part of GET /api/compliance.
type policyReport struct {
	Policy   string `json:"policy"`
	Severity string `json:"severity"`
	Checked  int    `json:"checked"`
	Passed   int    `json:"passed"`
	Failed   int    `json:"failed"`
	Failures []struct {
		CI struct {
			Type, Name, Status string
		} `json:"ci"`
		Failed []failedRequirement `json:"failed"`
	} `json:"failures"`
}

// failedRequirement is a requirement a CI fails; a require_any group lists
// each alternative in AnyOf.
type failedRequirement struct {
	Require string              `json:"require"`
	Value   any                 `json:"value"`
	AnyOf   []failedRequirement `json:"any_of"`
}

// String is the requirement with the value compared, or for a group every
// alternative with its own ("none of: a (value: null), b (value: null)").
func (r failedRequirement) String() string {
	if len(r.AnyOf) == 0 {
		return fmt.Sprintf("%s (value: %s)", r.Require, compactJSON(r.Value))
	}
	alts := make([]string, len(r.AnyOf))
	for i, a := range r.AnyOf {
		alts[i] = a.String()
	}
	return "none of: " + strings.Join(alts, ", ")
}

// reportPolicies prints the counts and failing CIs of each policy of
// minSev or above, most severe first, and reports whether any CI fails one.
func reportPolicies(c *client, names []string, minSev string, out io.Writer) (bool, error) {
	path := "/api/v1/compliance"
	if len(names) > 0 {
		path += "?policy=" + url.QueryEscape(strings.Join(names, ","))
	}
	var rep complianceReport
	if err := c.do(http.MethodGet, path, nil, &rep); err != nil {
		return false, err
	}
	failed := false
	slices.SortStableFunc(rep.Policies, func(a, b policyReport) int {
		return policy.SeverityRank(a.Severity) - policy.SeverityRank(b.Severity)
	})
	for _, p := range rep.Policies {
		if policy.SeverityRank(p.Severity) > policy.SeverityRank(minSev) {
			continue
		}
		fmt.Fprintf(out, "policy %s (%s): %d checked, %d passed, %d failed\n", p.Policy, p.Severity, p.Checked, p.Passed, p.Failed)
		for _, f := range p.Failures {
			failed = true
			var why []string
			for _, r := range f.Failed {
				why = append(why, r.String())
			}
			fmt.Fprintf(out, "  %s/%s [%s]: %s\n", f.CI.Type, f.CI.Name, f.CI.Status, strings.Join(why, "; "))
		}
	}
	return failed, nil
}

// serverPolicies lists every policy on the server, by name.
func serverPolicies(c *client) ([]policy.Policy, error) {
	var ps []policy.Policy
	if err := c.do(http.MethodGet, "/api/v1/policies", nil, &ps); err != nil {
		return nil, err
	}
	return ps, nil
}

// policyYAML is one policy as YAML, for diffs.
func policyYAML(p policy.Policy) string {
	b, err := policy.MarshalYAML([]policy.Policy{p})
	if err != nil {
		return fmt.Sprintf("<%v>\n", err)
	}
	return string(b)
}

// compactJSON renders a decoded JSON value on one line.
func compactJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"

	"github.com/soupyframe/ngcdb/internal/config"
)

// Config contexts are kept as YAML in Git (the source of truth) and applied
// to the server. diff shows where the server has drifted from the files,
// export writes the server's contexts as YAML so edits made in the UI can be
// committed, and apply -prune removes contexts that are no longer in Git.
// An instance context may name its CI by type and name (scope_ci): apply and
// diff resolve it to the CI's id, export writes it back by name (ciref.go).

// runContext dispatches "ngcdbctl context <command> ...".
func runContext(c *client, args []string, out io.Writer) (int, error) {
	cmd, args := args[0], args[1:]
	switch cmd {
	case "apply":
		fs := flag.NewFlagSet("context apply", flag.ContinueOnError)
		prune := fs.Bool("prune", false, "delete contexts on the server that are not in the files")
		if err := fs.Parse(args); err != nil {
			return 2, err
		}
		if fs.NArg() == 0 {
			return 2, errors.New("context apply needs at least one PATH")
		}
		return applyContexts(c, fs.Args(), *prune, out)
	case "diff":
		fs := flag.NewFlagSet("context diff", flag.ContinueOnError)
		exitCode := fs.Bool("exit-code", false, "exit 1 if there are differences")
		if err := fs.Parse(args); err != nil {
			return 2, err
		}
		if fs.NArg() == 0 {
			return 2, errors.New("context diff needs at least one PATH")
		}
		changed, err := diffContexts(c, fs.Args(), out)
		if err != nil {
			return 1, err
		}
		if changed && *exitCode {
			return 1, nil
		}
		return 0, nil
	case "export":
		return exportContexts(c, args, out)
	default:
		return 2, fmt.Errorf("unknown context command %q (want apply, diff or export)", cmd)
	}
}

// applyContexts PUTs every config context in the YAML files, with source
// "ngcdbctl" in change_log. With prune, contexts on the server that are not
// in the files are deleted afterwards (their last definition stays in
// change_log); otherwise they are left alone.
func applyContexts(c *client, paths []string, prune bool, out io.Writer) (int, error) {
	cs, err := config.LoadPaths(paths...)
	if err != nil {
		return 1, err
	}
	if prune && len(cs) == 0 {
		return 1, errors.New("refusing to prune: the files hold no config contexts")
	}
	refs := newCIRefs(c)
	failed := 0
	for _, cc := range cs {
		cc, err := refs.resolve(cc)
		if err != nil {
			fmt.Fprintf(out, "config_context %s: error: %v\n", cc.Name, err)
			failed++
			continue
		}
		body := struct {
			config.Context
			Source string `json:"source"`
		}{cc, "ngcdbctl"}
		var res struct{ Result string }
		if err := c.do(http.MethodPut, "/api/v1/config-contexts/"+url.PathEscape(cc.Name), body, &res); err != nil {
			fmt.Fprintf(out, "config_context %s: error: %v\n", cc.Name, err)
			failed++
			continue
		}
		fmt.Fprintf(out, "config_context %s: %s\n", cc.Name, res.Result)
	}
	if prune {
		// Don't delete anything if an apply failed: the files may be half-applied.
		if failed > 0 {
			return 1, fmt.Errorf("%d config context(s) failed; nothing pruned", failed)
		}
		server, err := serverContexts(c)
		if err != nil {
			return 1, err
		}
		for _, sc := range server {
			if slices.ContainsFunc(cs, func(f config.Context) bool { return f.Name == sc.Name }) {
				continue
			}
			if err := c.do(http.MethodDelete, "/api/v1/config-contexts/"+url.PathEscape(sc.Name)+"?source=ngcdbctl", nil, nil); err != nil {
				fmt.Fprintf(out, "config_context %s: error: %v\n", sc.Name, err)
				failed++
				continue
			}
			fmt.Fprintf(out, "config_context %s: deleted\n", sc.Name)
		}
	}
	if failed > 0 {
		return 1, fmt.Errorf("%d config context(s) failed", failed)
	}
	return 0, nil
}

// diffContexts prints, for every context in the files and on the server,
// whether it is unchanged, changed (with a line diff server → file), new
// (only in the files) or only on the server. It reports whether anything
// differs.
func diffContexts(c *client, paths []string, out io.Writer) (bool, error) {
	files, err := config.LoadPaths(paths...)
	if err != nil {
		return false, err
	}
	server, err := serverContexts(c)
	if err != nil {
		return false, err
	}
	refs := newCIRefs(c)
	onServer := map[string]config.Context{}
	for _, sc := range server {
		onServer[sc.Name] = sc
	}
	changed, failed := false, 0
	for _, fc := range files {
		sc, ok := onServer[fc.Name]
		delete(onServer, fc.Name)
		resolved, err := refs.resolve(fc)
		if err != nil {
			fmt.Fprintf(out, "config_context %s: error: %v\n", fc.Name, err)
			failed++
			continue
		}
		switch {
		case !ok:
			changed = true
			fmt.Fprintf(out, "config_context %s: new\n", fc.Name)
			printDiff(out, "", contextYAML(fc))
		case !config.Same(sc, resolved):
			changed = true
			// Show the server side as the file names things, so a CI named
			// by type and name doesn't show up as a changed UUID.
			if fc.ScopeCI != nil {
				if sc, err = refs.named(sc); err != nil {
					return changed, err
				}
			}
			fmt.Fprintf(out, "config_context %s: changed\n", fc.Name)
			printDiff(out, contextYAML(sc), contextYAML(fc))
		default:
			fmt.Fprintf(out, "config_context %s: unchanged\n", fc.Name)
		}
	}
	// What is left exists only on the server, in merge order.
	for _, sc := range server {
		if _, ok := onServer[sc.Name]; !ok {
			continue
		}
		changed = true
		if sc, err = refs.named(sc); err != nil {
			return changed, err
		}
		fmt.Fprintf(out, "config_context %s: only on server (export it into Git, or apply -prune to delete it)\n", sc.Name)
		printDiff(out, contextYAML(sc), "")
	}
	if failed > 0 {
		return changed, fmt.Errorf("%d config context(s) could not be compared", failed)
	}
	return changed, nil
}

// exportContexts writes the server's contexts (all, or the named ones) as
// YAML to out, ready to commit. Instance contexts name their CI by type and
// name where that is unambiguous, and keep the UUID otherwise.
func exportContexts(c *client, names []string, out io.Writer) (int, error) {
	server, err := serverContexts(c)
	if err != nil {
		return 1, err
	}
	if len(names) > 0 {
		var picked []config.Context
		for _, n := range names {
			i := slices.IndexFunc(server, func(sc config.Context) bool { return sc.Name == n })
			if i < 0 {
				return 1, fmt.Errorf("no config context named %q on the server", n)
			}
			picked = append(picked, server[i])
		}
		server = picked
	}
	refs := newCIRefs(c)
	for i := range server {
		if server[i], err = refs.named(server[i]); err != nil {
			return 1, err
		}
	}
	b, err := config.MarshalYAML(server)
	if err != nil {
		return 1, err
	}
	if _, err := io.WriteString(out, "# Exported from ngcdb by ngcdbctl context export.\n"); err != nil {
		return 1, err
	}
	_, err = out.Write(b)
	return 0, err
}

// serverContexts lists every context on the server, in merge order.
func serverContexts(c *client) ([]config.Context, error) {
	var cs []config.Context
	if err := c.do(http.MethodGet, "/api/v1/config-contexts", nil, &cs); err != nil {
		return nil, err
	}
	return cs, nil
}

// contextYAML is one context as YAML, for diffs.
func contextYAML(cc config.Context) string {
	b, err := config.MarshalYAML([]config.Context{cc})
	if err != nil {
		return fmt.Sprintf("<%v>\n", err)
	}
	return string(b)
}

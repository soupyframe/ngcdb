// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/soupyframe/ngcdb/ingest"
)

// stdin is where "ngcdbctl ingest -" reads from (a variable for tests).
var stdin io.Reader = os.Stdin

// scopeFlag collects repeated -scope key=value flags.
type scopeFlag map[string]string

func (s scopeFlag) String() string { return fmt.Sprint(map[string]string(s)) }
func (s scopeFlag) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	if !ok || k == "" {
		return fmt.Errorf("want key=value, got %q", v)
	}
	s[k] = val
	return nil
}

// runIngest is "ngcdbctl ingest": send an ingest request from a file, so a
// playbook or script can act as a collector without writing Go.
//
//	ngcdbctl ingest -source ansible-facts [-mode snapshot] [-scope site=dc1] [-json] FILE|-
//
// FILE holds an ingest request (see ingest/README.md) as JSON or YAML; "-"
// reads standard input. -mode and -scope override the file's, so the file
// may hold only items. Exit status 1 if the request is rejected or any item
// or edge fails.
func runIngest(c *client, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("ingest", flag.ContinueOnError)
	source := fs.String("source", "", "ingest source name, recorded in change_log (required)")
	mode := fs.String("mode", "", "snapshot or delta (overrides the file)")
	scope := scopeFlag{}
	fs.Var(scope, "scope", "scope label key=value (repeatable; replaces the file's scope)")
	asJSON := fs.Bool("json", false, "print the server's response as JSON")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	if *source == "" {
		return 2, errors.New("ingest needs -source")
	}
	if fs.NArg() != 1 {
		return 2, errors.New("ingest needs one FILE (or - for standard input)")
	}
	req, err := readIngestRequest(fs.Arg(0))
	if err != nil {
		return 1, err
	}
	if *mode != "" {
		req.Mode = *mode
	}
	if len(scope) > 0 {
		req.Scope = scope
	}

	ic := &ingest.Client{BaseURL: c.base, Token: c.token, Source: *source, UserAgent: "ngcdbctl"}
	resp, err := ic.Send(context.Background(), req)
	if err != nil {
		return 1, err
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(resp); err != nil {
			return 1, err
		}
	} else {
		printIngest(out, req, resp)
	}
	if !resp.OK() {
		edges := 0
		for _, e := range resp.Errors {
			if e.Edge != nil {
				edges++
			}
		}
		return 1, fmt.Errorf("%d item(s) and %d relationship(s) failed", resp.Counts.Failed, edges)
	}
	return 0, nil
}

// readIngestRequest reads a request from path ("-" for stdin). Files named
// *.yaml / *.yml are YAML; anything else is JSON, or YAML if it doesn't
// start with "{". Unknown fields are an error, as on the server.
func readIngestRequest(path string) (ingest.Request, error) {
	var req ingest.Request
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(stdin)
		path = "standard input"
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return req, err
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".yaml" || ext == ".yml" || !bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		var doc any
		if err := yaml.Unmarshal(data, &doc); err != nil {
			return req, fmt.Errorf("%s: %w", path, err)
		}
		if data, err = json.Marshal(doc); err != nil {
			return req, fmt.Errorf("%s: %w", path, err)
		}
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&req); err != nil {
		return req, fmt.Errorf("%s: not an ingest request: %w", path, err)
	}
	return req, nil
}

// printIngest writes a one-line summary of the run, a line per error and a
// line per unresolved edge (an unknown dependency, not an error).
func printIngest(out io.Writer, req ingest.Request, resp ingest.Response) {
	k := resp.Counts
	fmt.Fprintf(out, "ingest %s (%s): run %s: received %d, created %d, updated %d, unchanged %d, failed %d, revived %d, stale %d; relationships created %d, updated %d, deleted %d, unresolved %d\n",
		resp.Source, resp.Mode, resp.RunID, k.Received, k.Created, k.Updated, k.Unchanged, k.Failed, k.Revived, k.Stale,
		k.RelationshipsCreated, k.RelationshipsUpdated, k.RelationshipsDeleted, k.RelationshipsUnresolved)
	if k.PackagesAdded+k.PackagesRemoved > 0 {
		fmt.Fprintf(out, "packages added %d, removed %d\n", k.PackagesAdded, k.PackagesRemoved)
	}
	if resp.StaleSkipped {
		fmt.Fprintln(out, "stale marking skipped: some items failed")
	}
	for _, e := range resp.Errors {
		what := fmt.Sprintf("item %d", e.Index)
		if e.Index >= 0 && e.Index < len(req.Items) {
			it := req.Items[e.Index]
			label := it.Name
			if label == "" {
				label = identityLabel(it.Identity)
			}
			what = fmt.Sprintf("item %d (%s %s)", e.Index, it.Type, label)
		}
		if e.Edge != nil {
			what += fmt.Sprintf(" relationship %d", *e.Edge)
		}
		msg := e.Error
		if len(e.Details) > 0 {
			msg += ": " + strings.Join(e.Details, "; ")
		}
		fmt.Fprintf(out, "%s: error: %s\n", what, msg)
	}
	for _, u := range resp.Unresolved {
		match := ""
		if len(u.Match) > 0 {
			b, _ := json.Marshal(u.Match)
			match = " " + string(b)
		}
		line := fmt.Sprintf("item %d relationship %d: unresolved: %s %s at %s%s: %s", u.Index, u.Edge, u.Relationship, u.Type, u.Address, match, u.Reason)
		if len(u.Candidates) > 0 {
			line += " (" + strings.Join(u.Candidates, ", ") + ")"
		}
		fmt.Fprintln(out, line)
	}
}

// identityLabel is a short label for an item without a name.
func identityLabel(id map[string]json.RawMessage) string {
	parts := make([]string, 0, len(id))
	for k, v := range id {
		parts = append(parts, k+"="+string(v))
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

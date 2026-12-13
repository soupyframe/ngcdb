// SPDX-License-Identifier: AGPL-3.0-only

// Command ngcdbctl is the ngcdb CLI. It talks only to the REST API.
//
//	ngcdbctl schema apply PATH...   create or update the types in YAML files/dirs
//	ngcdbctl schema diff  PATH...   show how the YAML differs from the server
//	ngcdbctl context apply [-prune] PATH...  create or update the config contexts in YAML files/dirs
//	ngcdbctl context diff  PATH...           show how the server differs from the YAML
//	ngcdbctl context export [NAME...]        print the server's contexts as YAML
//	ngcdbctl policy apply [-prune] PATH...   load compliance policies from YAML files/dirs (an import; the server is their source of truth)
//	ngcdbctl policy diff  PATH...            show how the server's policies differ from YAML files
//	ngcdbctl policy export [NAME...]         print the server's policies as YAML (a backup, or a copy for another server)
//	ngcdbctl policy report [NAME...]         print each policy's failing CIs
//	ngcdbctl ipam apply [-prune] PATH...     import VLANs and prefixes from YAML files/dirs (ngcdb holds them)
//	ngcdbctl ipam diff  PATH...              show how the server differs from the YAML
//	ngcdbctl ipam export                     print the server's VLANs and prefixes as YAML
//	ngcdbctl ingest -source NAME FILE|-      send an ingest request (JSON or YAML), like a collector
//	ngcdbctl enrol HOST                      with an enrolment token, issue HOST's ingest token and print it
//	ngcdbctl edges rollups                   print the pairs each roll-up rule connects, with evidence
//	ngcdbctl edges drift                     print undeclared and unseen edges (edge drift)
//
// The server and token come from -url / -token or NGCDB_URL / NGCDB_TOKEN.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/version"
)

func main() {
	code, err := run(os.Args[1:], os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ngcdbctl:", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

const usage = `usage:
  ngcdbctl [-url URL] [-token TOKEN] schema apply PATH...
  ngcdbctl [-url URL] [-token TOKEN] schema diff [-exit-code] PATH...
  ngcdbctl [-url URL] [-token TOKEN] context apply [-prune] PATH...
  ngcdbctl [-url URL] [-token TOKEN] context diff [-exit-code] PATH...
  ngcdbctl [-url URL] [-token TOKEN] context export [NAME...]
  ngcdbctl [-url URL] [-token TOKEN] policy apply [-prune] PATH...
  ngcdbctl [-url URL] [-token TOKEN] policy diff [-exit-code] PATH...
  ngcdbctl [-url URL] [-token TOKEN] policy export [NAME...]
  ngcdbctl [-url URL] [-token TOKEN] policy report [-exit-code] [-min-severity S] [NAME...]
  ngcdbctl [-url URL] [-token TOKEN] ipam apply [-prune] PATH...
  ngcdbctl [-url URL] [-token TOKEN] ipam diff [-exit-code] PATH...
  ngcdbctl [-url URL] [-token TOKEN] ipam export
  ngcdbctl [-url URL] [-token TOKEN] ingest -source NAME [-mode M] [-scope K=V]... [-json] FILE|-
  ngcdbctl [-url URL] [-token ENROLMENT_TOKEN] enrol [-json] HOST
  ngcdbctl [-url URL] [-token TOKEN] edges rollups [-relationship R] [-rule NAME] [-ci ID]
  ngcdbctl [-url URL] [-token TOKEN] edges drift [-exit-code] [-relationship R] [-ci ID]
  ngcdbctl [-url URL] [-token TOKEN] version     (this build, and the server's if a token is set)

PATH is a YAML file or a directory of *.yaml files (walked recursively).
FILE is an ingest request (ingest/README.md) as JSON or YAML; - reads stdin.
Defaults: NGCDB_URL (else http://localhost:8080) and NGCDB_TOKEN.`

func run(args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("ngcdbctl", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), usage) }
	baseURL := fs.String("url", envOr("NGCDB_URL", "http://localhost:8080"), "ngcdb server URL")
	token := fs.String("token", os.Getenv("NGCDB_TOKEN"), "API token")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	rest := fs.Args()
	if len(rest) == 1 && rest[0] == "version" {
		return runVersion(*baseURL, *token, out)
	}
	if len(rest) < 2 || !slices.Contains([]string{"schema", "context", "policy", "ipam", "ingest", "enrol", "edges"}, rest[0]) {
		fs.Usage()
		return 2, errors.New("unknown command")
	}
	c := &client{base: strings.TrimRight(*baseURL, "/"), token: *token, http: &http.Client{Timeout: 30 * time.Second}}
	if c.token == "" {
		return 2, errors.New("no token: set NGCDB_TOKEN or pass -token")
	}

	switch rest[0] {
	case "context":
		return runContext(c, rest[1:], out)
	case "policy":
		return runPolicy(c, rest[1:], out)
	case "ipam":
		return runIPAM(c, rest[1:], out)
	case "ingest":
		return runIngest(c, rest[1:], out)
	case "enrol":
		return runEnrol(c, rest[1:], out)
	case "edges":
		return runEdges(c, rest[1:], out)
	}

	switch rest[1] {
	case "apply":
		if len(rest) < 3 {
			return 2, errors.New("schema apply needs at least one PATH")
		}
		return apply(c, rest[2:], out)
	case "diff":
		dfs := flag.NewFlagSet("schema diff", flag.ContinueOnError)
		exitCode := dfs.Bool("exit-code", false, "exit 1 if there are differences")
		if err := dfs.Parse(rest[2:]); err != nil {
			return 2, err
		}
		if dfs.NArg() == 0 {
			return 2, errors.New("schema diff needs at least one PATH")
		}
		changed, err := diff(c, dfs.Args(), out)
		if err != nil {
			return 1, err
		}
		if changed && *exitCode {
			return 1, nil
		}
		return 0, nil
	default:
		return 2, fmt.Errorf("unknown schema command %q (want apply or diff)", rest[1])
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// apply PUTs CI types first, then relationship types (which reference them).
func apply(c *client, paths []string, out io.Writer) (int, error) {
	pack, err := schema.LoadPaths(paths...)
	if err != nil {
		return 1, err
	}
	failed := 0
	for _, t := range pack.CITypes {
		var res struct{ Result string }
		if err := c.do(http.MethodPut, "/api/v1/types/"+url.PathEscape(t.Name), t, &res); err != nil {
			fmt.Fprintf(out, "ci_type %s: error: %v\n", t.Name, err)
			failed++
			continue
		}
		fmt.Fprintf(out, "ci_type %s: %s\n", t.Name, res.Result)
	}
	for _, t := range pack.RelationshipTypes {
		var res struct{ Result string }
		if err := c.do(http.MethodPut, "/api/v1/relationship-types/"+url.PathEscape(t.Name), t, &res); err != nil {
			fmt.Fprintf(out, "relationship_type %s: error: %v\n", t.Name, err)
			failed++
			continue
		}
		fmt.Fprintf(out, "relationship_type %s: %s\n", t.Name, res.Result)
	}
	if failed > 0 {
		return 1, fmt.Errorf("%d definition(s) failed", failed)
	}
	return 0, nil
}

// diff prints a line diff (server → file) for every definition that differs.
func diff(c *client, paths []string, out io.Writer) (bool, error) {
	pack, err := schema.LoadPaths(paths...)
	if err != nil {
		return false, err
	}
	changed := false
	for _, t := range pack.CITypes {
		var cur schema.CIType
		err := c.do(http.MethodGet, "/api/v1/types/"+url.PathEscape(t.Name), nil, &cur)
		switch {
		case isNotFound(err):
			changed = true
			fmt.Fprintf(out, "ci_type %s: new\n", t.Name)
			printDiff(out, "", t.Definition())
		case err != nil:
			return changed, err
		case !schema.SameCIType(cur, t):
			changed = true
			fmt.Fprintf(out, "ci_type %s: changed (server version %d)\n", t.Name, cur.Version)
			printDiff(out, cur.Definition(), t.Definition())
		default:
			fmt.Fprintf(out, "ci_type %s: unchanged\n", t.Name)
		}
	}
	for _, t := range pack.RelationshipTypes {
		var cur schema.RelationshipType
		err := c.do(http.MethodGet, "/api/v1/relationship-types/"+url.PathEscape(t.Name), nil, &cur)
		switch {
		case isNotFound(err):
			changed = true
			fmt.Fprintf(out, "relationship_type %s: new\n", t.Name)
			printDiff(out, "", t.Definition())
		case err != nil:
			return changed, err
		case !schema.SameRelationshipType(cur, t):
			changed = true
			fmt.Fprintf(out, "relationship_type %s: changed (server version %d)\n", t.Name, cur.Version)
			printDiff(out, cur.Definition(), t.Definition())
		default:
			fmt.Fprintf(out, "relationship_type %s: unchanged\n", t.Name)
		}
	}
	return changed, nil
}

// printDiff writes a minimal line diff from a to b ("-" removed, "+" added).
func printDiff(out io.Writer, a, b string) {
	for _, l := range schema.LineDiff(a, b, false) {
		fmt.Fprintf(out, "  %s %s\n", l.Op, l.Text)
	}
}

type client struct {
	base  string
	token string
	http  *http.Client
	sleep func(time.Duration) // nil is time.Sleep; tests replace it
}

func (c *client) wait(d time.Duration) {
	if c.sleep != nil {
		c.sleep(d)
		return
	}
	time.Sleep(d)
}

// retryAfter reads a Retry-After header in seconds: 1 s if it is missing
// or unreadable, at most a minute.
func retryAfter(v string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 1 {
		n = 1
	}
	return time.Duration(min(n, 60)) * time.Second
}

type apiError struct {
	Status  int
	Message string   `json:"error"`
	Details []string `json:"details"`
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
	if len(e.Details) > 0 {
		msg += ": " + strings.Join(e.Details, "; ")
	}
	return msg
}

func isNotFound(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

// rateLimitTries is how often do sends a request the server answers 429
// (its per-token rate limit), waiting as Retry-After says in between.
const rateLimitTries = 5

func (c *client) do(method, path string, body, out any) error {
	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = b
	}
	var data []byte
	var resp *http.Response
	for try := 1; ; try++ {
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(payload)
		}
		req, err := http.NewRequest(method, c.base+path, rd)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err = c.http.Do(req)
		if err != nil {
			return err
		}
		data, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusTooManyRequests || try == rateLimitTries {
			break
		}
		c.wait(retryAfter(resp.Header.Get("Retry-After")))
	}
	if resp.StatusCode >= 300 {
		ae := &apiError{Status: resp.StatusCode}
		if json.Unmarshal(data, ae) != nil || ae.Message == "" {
			ae.Message = strings.TrimSpace(string(data))
		}
		return ae
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// runVersion prints this build's version and, given a token, the server's
// (GET /api/version), so a mismatch after an upgrade is easy to spot.
func runVersion(baseURL, token string, out io.Writer) (int, error) {
	fmt.Fprintln(out, "ngcdbctl", version.String())
	if token == "" {
		return 0, nil
	}
	c := &client{base: strings.TrimRight(baseURL, "/"), token: token, http: &http.Client{Timeout: 10 * time.Second}}
	var v version.Info
	if err := c.do(http.MethodGet, "/api/v1/version", nil, &v); err != nil {
		return 1, fmt.Errorf("server %s: %w", c.base, err)
	}
	s := v.Version
	if v.Commit != "" {
		s += " (" + v.Commit + ")"
	}
	fmt.Fprintln(out, "server  ", s, "at", c.base)
	return 0, nil
}

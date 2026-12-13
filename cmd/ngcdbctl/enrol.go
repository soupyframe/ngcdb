// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

// enrolResponse is the reply to POST /api/enrol.
type enrolResponse struct {
	Name  string `json:"name"`
	Token string `json:"token"`
	Grant struct {
		Source string            `json:"source"`
		Scope  map[string]string `json:"scope"`
		Types  []string          `json:"types"`
	} `json:"grant"`
}

// runEnrol is "ngcdbctl enrol": with an enrolment token as -token, issue
// HOST's ingest token and print its secret (shown this once) on stdout, so
// an install script can write it to the agent's config.
//
//	NGCDB_TOKEN=<enrolment token> ngcdbctl enrol [-json] HOST
func runEnrol(c *client, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("enrol", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's response as JSON")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	if fs.NArg() != 1 {
		return 2, errors.New("usage: ngcdbctl enrol [-json] HOST")
	}
	var resp enrolResponse
	if err := c.do("POST", "/api/v1/enrol", map[string]string{"host": fs.Arg(0)}, &resp); err != nil {
		return 1, err
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return 0, enc.Encode(resp)
	}
	scope, _ := json.Marshal(resp.Grant.Scope)
	fmt.Fprintf(os.Stderr, "enrolled %q: token %q may send source %q, scope %s, types %v; the secret below is not shown again\n",
		fs.Arg(0), resp.Name, resp.Grant.Source, scope, resp.Grant.Types)
	_, err := fmt.Fprintln(out, resp.Token)
	return 0, err
}

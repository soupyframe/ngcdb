// SPDX-License-Identifier: AGPL-3.0-only

// Command ngcdb-mcp is a Model Context Protocol server for ngcdb, so an
// assistant (Claude Code, Claude Desktop, any MCP client) can ask what a
// failure would reach, what changed near a CI, what a CI is and how it is
// linked, which hosts run a package, who uses an address, and which CIs fail
// a policy.
//
// Its read tools are GETs on the REST API, so a token with the read scope is
// all they need. A token with the write scope also gets three write tools
// (create_ci, update_ci, relate_cis), which write intended values with
// source "mcp". It talks to the server over HTTP only, like ngcdbctl. It speaks MCP over stdio; the client starts it (the server also
// serves the same tools at /mcp, for clients that connect over HTTP):
//
//	ngcdb-mcp [-url URL] [-token TOKEN]
//
// The server and token come from -url / -token or NGCDB_URL / NGCDB_TOKEN.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/soupyframe/ngcdb/internal/mcptools"
	"github.com/soupyframe/ngcdb/internal/version"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "ngcdb-mcp:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, logw io.Writer) error {
	fs := flag.NewFlagSet("ngcdb-mcp", flag.ContinueOnError)
	fs.SetOutput(logw)
	baseURL := fs.String("url", envOr("NGCDB_URL", "http://localhost:8080"), "ngcdb server URL")
	token := fs.String("token", os.Getenv("NGCDB_TOKEN"), "API token (read scope for the read tools; write scope adds the write tools)")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		fmt.Fprintln(logw, "ngcdb-mcp", version.String())
		return nil
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	if *token == "" {
		return errors.New("no token: set NGCDB_TOKEN or pass -token")
	}
	c := mcptools.NewClient(*baseURL, *token, &http.Client{Timeout: 60 * time.Second})
	opts, err := mcptools.CheckToken(ctx, c, logw)
	if err != nil {
		return err
	}
	return mcptools.NewServer(c, opts).Run(ctx, &mcp.StdioTransport{})
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

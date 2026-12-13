// SPDX-License-Identifier: AGPL-3.0-only

package mcptools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The write tools, served only to a token with the write scope. Each is
// one REST call, so the server checks the schema, the token and every
// rule as it does for the UI, and records the write in change_log with
// the token as the actor and writeSource as the source. They write
// intended values only: observed values are what collectors saw.

// writeSource is the change_log source of every write made over MCP.
const writeSource = "mcp"

// Hints for clients that ask before a call that changes something. None
// reaches outside ngcdb.
var (
	// creates adds what was not there: nothing is overwritten. (A hint
	// left out means destructive, so it is said.)
	creates = &mcp.ToolAnnotations{DestructiveHint: ptr(false), OpenWorldHint: new(bool)}
	// overwrites may replace values already set.
	overwrites = &mcp.ToolAnnotations{DestructiveHint: ptr(true), OpenWorldHint: new(bool)}
	// relates is creates, and saying the same edge twice changes nothing.
	relates = &mcp.ToolAnnotations{DestructiveHint: ptr(false), IdempotentHint: true, OpenWorldHint: new(bool)}
)

func ptr[T any](v T) *T { return &v }

func addWriteTools(s *mcp.Server, c *Client) {
	addTool(s, "create_ci", createCIDoc, creates, func(ctx context.Context, in createCIIn) (any, error) {
		if strings.TrimSpace(in.Type) == "" || strings.TrimSpace(in.Name) == "" {
			return nil, fmt.Errorf("type and name are required")
		}
		if !in.AllowDuplicate {
			if err := noSameName(ctx, c, in.Type, in.Name); err != nil {
				return nil, err
			}
		}
		status := in.Status
		if status == "" {
			status = "planned"
		}
		body := map[string]any{"type": in.Type, "name": in.Name, "status": status, "source": writeSource}
		if in.Owner != "" {
			body["owner"] = in.Owner
		}
		if len(in.Tags) > 0 {
			body["tags"] = in.Tags
		}
		if len(in.Intended) > 0 {
			body["intended"] = in.Intended
		}
		return c.send(ctx, http.MethodPost, "/api/v1/cis", body)
	})

	addTool(s, "update_ci", updateCIDoc, overwrites, func(ctx context.Context, in updateCIIn) (any, error) {
		if in.ID == "" {
			return nil, fmt.Errorf("id is required")
		}
		change := map[string]any{"id": in.ID}
		if in.Name != nil {
			change["name"] = *in.Name
		}
		if in.Status != nil {
			change["status"] = *in.Status
		}
		if in.Owner != nil {
			change["owner"] = *in.Owner
		}
		if in.Tags != nil {
			change["tags"] = *in.Tags
		}
		if len(in.Intended) > 0 {
			change["intended"] = in.Intended
		}
		if len(change) == 1 {
			return nil, fmt.Errorf("nothing to change: give name, status, owner, tags or intended")
		}
		// The bulk edit takes intended values and fields together, in one
		// transaction, which PATCH /api/cis/{id} does not.
		out, err := c.send(ctx, http.MethodPatch, "/api/v1/cis", map[string]any{
			"changes": []any{change}, "source": writeSource,
		})
		if err != nil {
			return nil, err
		}
		var res struct {
			CIs []json.RawMessage `json:"cis"`
		}
		if err := json.Unmarshal(out, &res); err != nil || len(res.CIs) != 1 {
			return out, nil
		}
		return []byte(res.CIs[0]), nil
	})

	addTool(s, "relate_cis", relateCIsDoc, relates, func(ctx context.Context, in relateIn) (any, error) {
		if in.Type == "" || in.From == "" || in.To == "" {
			return nil, fmt.Errorf("type, from and to are required")
		}
		body := map[string]any{"type": in.Type, "from_ci": in.From, "to_ci": in.To, "kind": "intended", "source": writeSource}
		if len(in.Attributes) > 0 {
			body["attributes"] = in.Attributes
		}
		out, err := c.send(ctx, http.MethodPost, "/api/v1/relationships", body)
		var ae *apiError
		if errors.As(err, &ae) && ae.Status == http.StatusConflict && strings.Contains(ae.Message, "already exists") {
			// The edge is declared already: nothing to do, which is what
			// was asked.
			return existingEdge(ctx, c, in)
		}
		return out, err
	})
}

// existingEdge answers the intended edge in describes, which exists.
func existingEdge(ctx context.Context, c *Client, in relateIn) (any, error) {
	body, err := c.get(ctx, "/api/v1/relationships", url.Values{
		"ci": {in.From}, "type": {in.Type}, "kind": {"intended"},
	})
	if err != nil {
		return nil, err
	}
	var rels []map[string]any
	if err := json.Unmarshal(body, &rels); err != nil {
		return nil, err
	}
	for _, r := range rels {
		if r["from_ci"] == in.From && r["to_ci"] == in.To {
			return map[string]any{"result": "unchanged", "note": "this relationship was declared already", "relationship": r}, nil
		}
	}
	return map[string]any{"result": "unchanged", "note": "this relationship was declared already"}, nil
}

// noSameName refuses a second CI of typ named name, so an assistant that
// retries, or didn't look first, doesn't make a duplicate. Retired CIs
// don't count.
func noSameName(ctx context.Context, c *Client, typ, name string) error {
	body, err := c.get(ctx, "/api/v1/cis", url.Values{
		"type": {typ}, "name": {name}, "limit": {"5"},
	})
	if err != nil {
		return err
	}
	var cis []struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &cis); err != nil {
		return err
	}
	var same []string
	for _, ci := range cis {
		if ci.Status != "retired" {
			same = append(same, fmt.Sprintf("%s (%s, %s)", ci.Name, ci.ID, ci.Status))
		}
	}
	if len(same) > 0 {
		return fmt.Errorf("a %s with this name already exists: %s; change it with update_ci, or pass allow_duplicate if the person confirms this is a different one",
			typ, strings.Join(same, ", "))
	}
	return nil
}

const createCIDoc = `Create a CI with intended values (what should be). Writes to ngcdb, recorded in the change log with source "mcp"; only when the person asks for it. type is a CI type from describe_types; intended keys and values must fit that type's schema (describe_types with type shows it). status defaults to planned: a collector that later reports the machine makes it active. Refused if a CI of the type already has this name, unless allow_duplicate. Answers the new CI with its id.`

const updateCIDoc = `Change a CI: its name, status (planned, active, stale, retired), owner, tags (the whole list) or intended values (only the keys given; others are left alone). Writes to ngcdb, recorded in the change log with source "mcp"; only when the person asks for it. Find the id with find_cis. Answers the CI as it is afterwards; a change that alters nothing writes nothing.`

const relateCIsDoc = `Declare an intended relationship (from -> to) between two CIs, e.g. a vm runs_on a server, an application deployed_on a vm, a service depends_on an application. type is a relationship type from describe_types, whose from_types and to_types must allow the two CIs' types. attributes are the edge's own (e.g. impact: full on depends_on). Writes to ngcdb, recorded in the change log with source "mcp"; only when the person asks for it. Declaring an edge that exists already changes nothing.`

type createCIIn struct {
	Type           string         `json:"type" jsonschema:"CI type name (see describe_types)"`
	Name           string         `json:"name" jsonschema:"the CI's name"`
	Status         string         `json:"status,omitempty" jsonschema:"planned (the default) or active"`
	Owner          string         `json:"owner,omitempty" jsonschema:"who owns it"`
	Tags           []string       `json:"tags,omitempty" jsonschema:"free-form tags"`
	Intended       map[string]any `json:"intended,omitempty" jsonschema:"intended attribute values by key, as the type's schema defines them"`
	AllowDuplicate bool           `json:"allow_duplicate,omitempty" jsonschema:"create it even though a CI of the type has this name (only when the person confirms it is a different one)"`
}

type updateCIIn struct {
	ID       string         `json:"id" jsonschema:"the CI's ID (a UUID)"`
	Name     *string        `json:"name,omitempty" jsonschema:"a new name"`
	Status   *string        `json:"status,omitempty" jsonschema:"planned, active, stale or retired"`
	Owner    *string        `json:"owner,omitempty" jsonschema:"a new owner"`
	Tags     *[]string      `json:"tags,omitempty" jsonschema:"the whole new list of tags"`
	Intended map[string]any `json:"intended,omitempty" jsonschema:"intended attribute values to set, by key; keys left out are unchanged"`
}

type relateIn struct {
	Type       string         `json:"type" jsonschema:"relationship type name (see describe_types)"`
	From       string         `json:"from" jsonschema:"the from CI's ID"`
	To         string         `json:"to" jsonschema:"the to CI's ID"`
	Attributes map[string]any `json:"attributes,omitempty" jsonschema:"the edge's attributes, if its type has any"`
}

// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/soupyframe/ngcdb/ingest"
)

// placedVia is the relationship that places an application on its host.
const placedVia = "deployed_on"

// placementEdges adds to the host item a deployed_on edge from the appType
// CI known by each service's name or process (an edge into the item, by
// name). The server writes one only for an application a person placed on
// this host (an intended deployed_on), so the agent keeps those observed:
// they go when the service does, and a new host of an application is
// proposed in the UI instead of joined by the agent. Nothing is sent when
// appType is "" or the services could not be read, which leaves the
// edges from the last snapshot alone.
func placementEdges(host *ingest.Item, f hostFacts, appType string) {
	if appType == "" || f.Services == nil || slices.Contains(f.Unreadable, "services") {
		return
	}
	host.Incoming = append(host.Incoming, placedVia)
	seen := map[string]bool{}
	for _, s := range f.Services {
		for _, n := range []string{s.Name, s.Process} {
			if n == "" || seen[strings.ToLower(n)] {
				continue
			}
			seen[strings.ToLower(n)] = true
			host.Relationships = append(host.Relationships, ingest.Edge{Type: placedVia, From: ingest.Ref{Type: appType, Name: n}})
		}
	}
	if host.Relationships == nil {
		host.Relationships = []ingest.Edge{}
	}
}

// withoutPlacement removes what placementEdges added, for a server that
// predates edges into an item (it rejects the request's unknown fields).
// It reports whether there was anything to remove.
func withoutPlacement(req *ingest.Request) bool {
	removed := false
	for i := range req.Items {
		it := &req.Items[i]
		if len(it.Incoming) == 0 {
			continue
		}
		it.Incoming = nil
		it.Relationships = slices.DeleteFunc(it.Relationships, func(e ingest.Edge) bool { return e.From.Type != "" })
		removed = true
	}
	return removed
}

// oldServer reports whether err is a server refusing the fields of edges
// into an item (from, incoming) as unknown.
func oldServer(err error) bool {
	var ae *ingest.APIError
	if !errors.As(err, &ae) || ae.StatusCode != http.StatusBadRequest {
		return false
	}
	return strings.Contains(ae.Message, `unknown field "incoming"`) || strings.Contains(ae.Message, `unknown field "from"`)
}

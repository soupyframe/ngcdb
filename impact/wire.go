// SPDX-License-Identifier: Apache-2.0

// Package impact holds the public wire types of ngcdb's impact answer:
// the body of a 200 response to GET /api/impact and
// GET /api/cis/{id}/impact. A monitoring system calls it
// when a problem opens and turns the answer, usually its Summary, into
// event tags. schema/response.schema.json is the same contract as JSON
// Schema; see README.md.
//
// The package imports the standard library only, so integrations in other
// repositories can use it. The contract changes only by adding fields.
package impact

import "time"

// Impact modes of an affected CI.
const (
	// Full: a chain of full-impact edges reaches the CI, or every member
	// of one of its redundant groups is affected. It can't work.
	Full = "full"
	// Degraded: reached, but some redundancy or a degraded edge remains.
	Degraded = "degraded"
)

// Response is the impact of a failure or change of the Start CIs.
type Response struct {
	// Start lists the CIs the question named (one when it was asked by
	// name or address: the CI that was found).
	Start []CI `json:"start"`
	// Members lists the failures of a CI only as it runs on another (an
	// application on one of its hosts): asked for with on, or what the
	// failure of a start CI counts as (a closed port is its application
	// down on that host). Their CI is not down by itself, so it is in
	// Impacted, fully affected only if that was its last member.
	Members []Member `json:"members,omitempty"`
	// Impacted lists every CI reached, nearest first, then by type and name.
	Impacted []Affected `json:"impacted"`
	Summary  Summary    `json:"summary"`
	// Assumed lists the failures an NMS reported earlier that changed this
	// answer: a member of a redundant group counted as down
	// because of them. Empty when the answer is the failure's alone.
	Assumed []Assumed `json:"assumed"`
}

// Member is a failure of CI as it runs on On: an application on one host.
type Member struct {
	CI CI `json:"ci"`
	On CI `json:"on"`
}

// Assumed is a reported failure an answer took into account.
type Assumed struct {
	CI         CI        `json:"ci"`
	On         *CI       `json:"on,omitempty"` // it is down only as it runs on this CI
	Source     string    `json:"source"`
	Ref        string    `json:"ref,omitempty"` // the NMS's own reference, such as a problem's event ID
	ReportedAt time.Time `json:"reported_at"`
}

// CI is a CI as impact answers show it.
type CI struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Owner  string `json:"owner,omitempty"`
}

// Affected is one CI the failure reaches.
type Affected struct {
	CI     CI     `json:"ci"`
	Impact string `json:"impact"` // Full or Degraded
	Depth  int    `json:"depth"`  // hops from the nearest start CI
	Via    Via    `json:"via"`
	// Groups are the CI's redundant groups the failure reached (members
	// and how many are down), so "degraded: 1 of 2 nodes left" can be shown.
	// Members already down because of reported failures count as down.
	Groups []Group `json:"groups,omitempty"`
	// AlreadyDown: reported failures (Assumed) had taken it down fully
	// before this one, so this failure adds nothing to it.
	AlreadyDown bool `json:"already_down,omitempty"`
}

// Via says how a CI was reached: across the named relationship (read from
// the reached CI) to the CI it was reached from. "vm-1 runs_on hv-07".
type Via struct {
	Relationship string `json:"relationship"`
	CI           string `json:"ci"`
}

// Group is one redundant group of a CI (its edges of a relationship type
// with mode redundant): Members CIs, of which Down are fully affected. The
// CI is fully affected through the group once Down equals Members.
type Group struct {
	Relationship string `json:"relationship"` // as read from the CI that groups them
	Members      int    `json:"members"`
	Down         int    `json:"down"`
}

// Summary is the answer in a form small enough for event tags.
type Summary struct {
	Total    int `json:"total"`
	Full     int `json:"full"`
	Degraded int `json:"degraded"`
	// AlreadyDown counts the impacted CIs that reported failures had
	// already taken down (counted in Full or Degraded too).
	AlreadyDown int            `json:"already_down"`
	ByType      map[string]int `json:"by_type"`
	// Owners are the distinct owners of the affected CIs, sorted.
	Owners []string `json:"owners"`
	// Named lists the affected CIs whose type sets
	// x-ngcdb-impact-summary: true (in the infra pack, services), by type
	// and name: what an alert should name.
	Named []Named `json:"named"`
}

// Named is an affected CI listed by name in the Summary.
type Named struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Name   string `json:"name"`
	Impact string `json:"impact"`
	// AlreadyDown: reported failures had already taken it down.
	AlreadyDown bool `json:"already_down,omitempty"`
}

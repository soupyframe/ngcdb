// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"fmt"
	"regexp"
	"slices"
)

// SourcePattern is the shape of a source name: the {source} of an ingest
// request, or the "source" of an API write.
var SourcePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

// KeywordSources ranks the sources of an attribute's values, most trusted
// first, for example [proxmox, ansible-facts]: the hypervisor API beats
// Ansible facts for vCPU count. At the top level of a type's
// schema it is the default for every property; on a property it replaces
// that default. When several sources hold a value of the same kind, the
// effective one comes from the first listed source that has one; sources
// not listed rank after every listed one, and among themselves the most
// recently updated wins (as for a key with no list at all).
const KeywordSources = "x-ngcdb-sources"

// readSources parses an x-ngcdb-sources value: a non-empty list of distinct
// source names.
func readSources(id, where string, v any) ([]string, []string) {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil, []string{fmt.Sprintf("%s: %s%s must be a non-empty array of source names", id, where, KeywordSources)}
	}
	var out, errs []string
	for _, e := range arr {
		s, _ := e.(string)
		switch {
		case !SourcePattern.MatchString(s):
			errs = append(errs, fmt.Sprintf("%s: %s%s: %v is not a source name (%s)", id, where, KeywordSources, e, SourcePattern))
		case slices.Contains(out, s):
			errs = append(errs, fmt.Sprintf("%s: %s%s: %q is listed twice", id, where, KeywordSources, s))
		default:
			out = append(out, s)
		}
	}
	return out, errs
}

// Sources returns the source ranking for key, most trusted first: the
// property's own x-ngcdb-sources, else the type's. Nil means no ranking
// (the most recently updated value wins).
func (c *Compiled) Sources(key string) []string {
	if p := c.props[key]; p != nil && p.Sources != nil {
		return p.Sources
	}
	return c.sources
}

// SourceRank orders a value's source for key: lower is more trusted.
// Listed sources rank by position; every unlisted source ranks after them,
// equally.
func (c *Compiled) SourceRank(key, source string) int {
	list := c.Sources(key)
	if i := slices.Index(list, source); i >= 0 {
		return i
	}
	return len(list)
}

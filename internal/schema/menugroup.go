// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// KeywordMenuGroup, set at the top level of a type's attribute schema to a
// label, puts the type in a folding group of that name in the UI's CIs
// menu ("Azure", "Details"); types without it are listed ungrouped, so a
// new type always shows up. The server only checks it.
const KeywordMenuGroup = "x-ngcdb-menu-group"

// maxMenuGroup is how long a group's label may be: it is a menu heading.
const maxMenuGroup = 40

// checkMenuGroup checks x-ngcdb-menu-group: a label of 1 to 40 characters,
// with no space at either end.
func checkMenuGroup(id string, v any) []string {
	s, ok := v.(string)
	if !ok || s == "" || utf8.RuneCountInString(s) > maxMenuGroup || strings.TrimSpace(s) != s {
		return []string{fmt.Sprintf("%s: %s must be a label of 1 to %d characters", id, KeywordMenuGroup, maxMenuGroup)}
	}
	return nil
}

// SPDX-License-Identifier: AGPL-3.0-only

package schema

import "strings"

// DiffLine is one line of a line diff: Op is "+" (added), "-" (removed) or
// " " (unchanged).
type DiffLine struct {
	Op   string `json:"op"`
	Text string `json:"text"`
}

// LineDiff returns a minimal line diff from a to b, using the longest common
// subsequence. Definitions are small, so O(n·m) is fine. With context false
// only the added and removed lines are returned.
func LineDiff(a, b string, context bool) []DiffLine {
	al, bl := splitLines(a), splitLines(b)
	lcs := make([][]int, len(al)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(bl)+1)
	}
	for i := len(al) - 1; i >= 0; i-- {
		for j := len(bl) - 1; j >= 0; j-- {
			if al[i] == bl[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out []DiffLine
	i, j := 0, 0
	for i < len(al) || j < len(bl) {
		switch {
		case i < len(al) && j < len(bl) && al[i] == bl[j]:
			if context {
				out = append(out, DiffLine{Op: " ", Text: al[i]})
			}
			i, j = i+1, j+1
		case i < len(al) && (j == len(bl) || lcs[i+1][j] >= lcs[i][j+1]):
			out = append(out, DiffLine{Op: "-", Text: al[i]}) // removals before additions, as diff -u does
			i++
		default:
			out = append(out, DiffLine{Op: "+", Text: bl[j]})
			j++
		}
	}
	return out
}

func splitLines(s string) []string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
